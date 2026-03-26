package sentienteye

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"
)

// APIServer exposes SentientEye-specific REST endpoints on a separate port
// from mediamtx's own API. This keeps our endpoints isolated and lets the
// management server talk to us at the same port as the old recording server.
type APIServer struct {
	port     int
	failover *FailoverController
	pathSync *PathSync
	config   Config
}

// Run starts the HTTP server and blocks until ctx is cancelled.
func (a *APIServer) Run(ctx context.Context) {
	mux := http.NewServeMux()

	// Health & status
	mux.HandleFunc("/health", a.handleHealth)
	mux.HandleFunc("/api/v1/status", a.handleStatus)

	// Stream control (used by management server for direct commands)
	mux.HandleFunc("/api/v1/streams", a.handleListStreams)
	mux.HandleFunc("/api/v1/streams/start", a.handleStartStream)
	mux.HandleFunc("/api/v1/streams/stop", a.handleStopStream)

	// Playback proxy — translates old recording-server API to mediamtx playback
	mux.HandleFunc("/api/v1/playback/list", a.withCORS(a.handlePlaybackList))
	mux.HandleFunc("/api/v1/playback/get", a.withCORS(a.handlePlaybackGet))

	// WHEP proxy — forwards /whep/{streamId}/whep to mediamtx WebRTC /{streamId}/whep
	mux.HandleFunc("/whep/", a.handleWHEPProxy)

	// OpenAPI spec
	mux.HandleFunc("/api/v1/openapi.json", a.withCORS(a.handleOpenAPI))
	mux.HandleFunc("/api/v1/docs", a.withCORS(a.handleSwaggerUI))

	// Failover
	mux.HandleFunc("/api/v1/failover/takeover", a.withCORS(a.failover.HandleTakeover))
	mux.HandleFunc("/api/v1/failover/relinquish", a.withCORS(a.failover.HandleRelinquish))
	mux.HandleFunc("/api/v1/failover/status", a.withCORS(a.failover.HandleStatus))
	mux.HandleFunc("/api/v1/failover/recordings/export", a.withCORS(a.failover.HandleRecordingsExport))
	mux.HandleFunc("/api/v1/recordings/import", a.withCORS(a.failover.HandleRecordingsImport))

	server := &http.Server{
		Addr:         fmt.Sprintf(":%d", a.port),
		Handler:      mux,
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 5 * time.Minute, // long for tar export
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		server.Shutdown(shutdownCtx)
	}()

	log.Printf("%s API server listening on :%d", logPrefix("api"), a.port)
	if err := server.ListenAndServe(); err != http.ErrServerClosed {
		log.Printf("%s API server error: %v", logPrefix("api"), err)
	}
}

func (a *APIServer) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"status": "ok",
		"node":   a.config.NodeID,
		"role":   a.config.NodeRole,
	})
}

func (a *APIServer) handleStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"status":        "running",
		"nodeId":        a.config.NodeID,
		"role":          a.config.NodeRole,
		"activeStreams":  a.pathSync.ActivePathCount(),
		"failoverActive": a.failover.IsActive(),
	})
}

func (a *APIServer) handleListStreams(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	paths := a.pathSync.ListActivePaths()
	type streamInfo struct {
		StreamID string `json:"streamId"`
		RTSPURL  string `json:"rtspUrl"`
	}
	streams := make([]streamInfo, 0, len(paths))
	for id, url := range paths {
		streams = append(streams, streamInfo{StreamID: id, RTSPURL: url})
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(streams)
}

func (a *APIServer) handleStartStream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var req struct {
		CameraID string `json:"cameraId"`
		StreamID string `json:"streamId"`
		RTSPURL  string `json:"rtspUrl"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	if req.RTSPURL == "" || req.StreamID == "" {
		http.Error(w, "streamId and rtspUrl required", 400)
		return
	}
	if err := a.pathSync.AddPath(req.StreamID, req.RTSPURL); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	w.WriteHeader(200)
	json.NewEncoder(w).Encode(map[string]string{"status": "started", "streamId": req.StreamID})
}

func (a *APIServer) handleStopStream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var req struct {
		StreamID string `json:"streamId"`
		CameraID string `json:"cameraId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	if req.StreamID == "" {
		http.Error(w, "streamId required", 400)
		return
	}
	if err := a.pathSync.RemovePath(req.StreamID); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	w.WriteHeader(200)
	json.NewEncoder(w).Encode(map[string]string{"status": "stopped", "streamId": req.StreamID})
}

// ─── WHEP Proxy ─────────────────────────────────────────
// Forwards /whep/{streamId}/whep → mediamtx WebRTC /{streamId}/whep
// This maintains backward-compatibility with the old recording server URL format.
func (a *APIServer) handleWHEPProxy(w http.ResponseWriter, r *http.Request) {
	// URL format: /whep/{streamId}/whep or /whep/{streamId}/whep/{sessionId}
	// mediamtx expects: /{streamId}/whep or /{streamId}/whep/{sessionId}
	path := r.URL.Path
	if !strings.HasPrefix(path, "/whep/") {
		http.Error(w, "invalid whep path", 400)
		return
	}
	// Strip leading /whep → /{streamId}/whep...
	targetPath := strings.TrimPrefix(path, "/whep")

	target, _ := url.Parse(a.config.MediaMTXWebRTCAddress)
	proxy := &httputil.ReverseProxy{
		Director: func(req *http.Request) {
			req.URL.Scheme = target.Scheme
			req.URL.Host = target.Host
			req.URL.Path = targetPath
			req.URL.RawQuery = r.URL.RawQuery
			req.Host = target.Host
		},
	}
	proxy.ServeHTTP(w, r)
}

// ─── Playback Proxy ─────────────────────────────────────
// Translates /api/v1/playback/list?streamId=X&date=Y to mediamtx's
// /list?path=X&start=Y&end=Y+1day format, and proxies /api/v1/playback/get.
func (a *APIServer) handlePlaybackList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}

	streamID := r.URL.Query().Get("streamId")
	date := r.URL.Query().Get("date")

	if streamID == "" {
		http.Error(w, "streamId required", 400)
		return
	}

	// Build mediamtx playback /list query
	target, _ := url.Parse(a.config.MediaMTXPlaybackAddress)
	q := url.Values{}
	q.Set("path", streamID)
	if date != "" {
		// Parse date and create start/end range for the full day
		t, err := time.Parse("2006-01-02", date)
		if err == nil {
			q.Set("start", t.UTC().Format(time.RFC3339))
			q.Set("end", t.AddDate(0, 0, 1).UTC().Format(time.RFC3339))
		}
	}

	listURL := fmt.Sprintf("%s://%s/list?%s", target.Scheme, target.Host, q.Encode())
	resp, err := http.Get(listURL)
	if err != nil {
		log.Printf("%s playback list error: %v", logPrefix("api"), err)
		http.Error(w, "playback server unavailable", 502)
		return
	}
	defer resp.Body.Close()

	// If mediamtx returns 404 (no segments), return empty array
	if resp.StatusCode == 404 {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("[]"))
		return
	}

	// Decode mediamtx response and transform to old format
	var mtxEntries []struct {
		Start    time.Time `json:"start"`
		Duration float64   `json:"duration"`
		URL      string    `json:"url"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&mtxEntries); err != nil {
		// Pass through raw response if we can't parse
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.StatusCode)
		return
	}

	// Transform to the format the frontend expects, rewriting URLs
	// to go through our proxy at /api/v1/playback/get
	type segment struct {
		Start    string  `json:"start"`
		Duration float64 `json:"duration"`
		URL      string  `json:"url"`
	}
	result := make([]segment, 0, len(mtxEntries))
	for _, e := range mtxEntries {
		// Rewrite the mediamtx URL to go through our proxy
		mtxURL, err := url.Parse(e.URL)
		if err != nil {
			continue
		}
		proxyURL := fmt.Sprintf("/api/v1/playback/get?%s", mtxURL.RawQuery)
		result = append(result, segment{
			Start:    e.Start.Format(time.RFC3339),
			Duration: e.Duration,
			URL:      proxyURL,
		})
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

// handlePlaybackGet proxies to mediamtx's /get endpoint for serving video data.
func (a *APIServer) handlePlaybackGet(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}

	target, _ := url.Parse(a.config.MediaMTXPlaybackAddress)
	getURL := fmt.Sprintf("%s://%s/get?%s", target.Scheme, target.Host, r.URL.RawQuery)

	resp, err := http.Get(getURL)
	if err != nil {
		http.Error(w, "playback server unavailable", 502)
		return
	}
	defer resp.Body.Close()

	// Copy headers and body
	for k, v := range resp.Header {
		for _, vv := range v {
			w.Header().Add(k, vv)
		}
	}
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, resp.Body)
}

// ─── OpenAPI / Swagger ──────────────────────────────────

func (a *APIServer) handleOpenAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Write([]byte(openAPISpec(a.config)))
}

func (a *APIServer) handleSwaggerUI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html")
	w.Write([]byte(swaggerHTML(a.config)))
}

func (a *APIServer) withCORS(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
		if r.Method == http.MethodOptions {
			w.WriteHeader(204)
			return
		}
		handler(w, r)
	}
}
