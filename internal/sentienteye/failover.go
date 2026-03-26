package sentienteye

import (
	"archive/tar"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type failoverCamera struct {
	CameraID string `json:"cameraId"`
	StreamID string `json:"streamId"`
}

type failoverState struct {
	Active        bool
	PrimaryNodeID string
	Cameras       []failoverCamera
}

// FailoverController manages active-passive failover for the recording server.
type FailoverController struct {
	config   Config
	client   *http.Client
	pathSync *PathSync

	mu    sync.Mutex
	state *failoverState
}

// IsActive returns true if failover is currently active.
func (fc *FailoverController) IsActive() bool {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return fc.state != nil && fc.state.Active
}

// ProtectedStreamIDs returns stream IDs that must not be evicted during camera sync.
func (fc *FailoverController) ProtectedStreamIDs() map[string]bool {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	if fc.state == nil || !fc.state.Active {
		return nil
	}
	ids := make(map[string]bool, len(fc.state.Cameras))
	for _, cam := range fc.state.Cameras {
		ids[cam.StreamID] = true
	}
	return ids
}

// HandleTakeover processes a failover takeover request.
func (fc *FailoverController) HandleTakeover(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}

	var req struct {
		PrimaryNodeID string           `json:"primaryNodeId"`
		Cameras       []failoverCamera `json:"cameras"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}

	for _, cam := range req.Cameras {
		rtspURL := fc.fetchRTSPURL(cam.CameraID)
		if rtspURL == "" {
			log.Printf("%s no RTSP URL for camera %s — skipping", logPrefix("failover"), cam.CameraID)
			continue
		}
		if err := fc.pathSync.AddPath(cam.StreamID, rtspURL); err != nil {
			log.Printf("%s failed to start stream %s: %v", logPrefix("failover"), cam.StreamID, err)
		} else {
			log.Printf("%s takeover: started stream %s for camera %s", logPrefix("failover"), cam.StreamID, cam.CameraID)
		}
	}

	fc.mu.Lock()
	fc.state = &failoverState{
		Active:        true,
		PrimaryNodeID: req.PrimaryNodeID,
		Cameras:       req.Cameras,
	}
	fc.mu.Unlock()

	w.WriteHeader(200)
	json.NewEncoder(w).Encode(map[string]interface{}{
		"status":        "takeover_accepted",
		"primaryNodeId": req.PrimaryNodeID,
		"cameraCount":   len(req.Cameras),
	})
}

// HandleRelinquish stops all taken-over streams and cleans up.
func (fc *FailoverController) HandleRelinquish(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}

	fc.mu.Lock()
	if fc.state == nil || !fc.state.Active {
		fc.mu.Unlock()
		w.WriteHeader(200)
		json.NewEncoder(w).Encode(map[string]interface{}{"status": "not_active"})
		return
	}
	cameras := fc.state.Cameras
	fc.mu.Unlock()

	stopped := 0
	deleted := 0
	for _, cam := range cameras {
		if err := fc.pathSync.RemovePath(cam.StreamID); err != nil {
			log.Printf("%s relinquish: failed to stop stream %s: %v", logPrefix("failover"), cam.StreamID, err)
		} else {
			stopped++
		}

		// Delete local recordings for the taken-over stream
		streamDir := filepath.Join(fc.config.DataDir, cam.StreamID)
		if _, err := os.Stat(streamDir); err == nil {
			if err := os.RemoveAll(streamDir); err != nil {
				log.Printf("%s relinquish: failed to delete %s: %v", logPrefix("failover"), streamDir, err)
			} else {
				deleted++
			}
		}
	}

	fc.mu.Lock()
	fc.state.Active = false
	fc.state.Cameras = nil
	fc.mu.Unlock()

	w.WriteHeader(200)
	json.NewEncoder(w).Encode(map[string]interface{}{
		"status":            "relinquished",
		"streamsStopped":    stopped,
		"recordingsDeleted": deleted,
	})
}

// HandleRecordingsExport streams failover recordings as a tar archive.
func (fc *FailoverController) HandleRecordingsExport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}

	fc.mu.Lock()
	if fc.state == nil || !fc.state.Active {
		fc.mu.Unlock()
		http.Error(w, "no active failover", 409)
		return
	}
	cameras := fc.state.Cameras
	fc.mu.Unlock()

	w.Header().Set("Content-Type", "application/x-tar")
	w.Header().Set("Content-Disposition", "attachment; filename=failover-recordings.tar")

	tw := tar.NewWriter(w)
	defer tw.Close()

	totalFiles := 0
	for _, cam := range cameras {
		streamDir := filepath.Join(fc.config.DataDir, cam.StreamID)
		if _, err := os.Stat(streamDir); os.IsNotExist(err) {
			continue
		}
		err := filepath.Walk(streamDir, func(path string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() {
				return err
			}
			rel, _ := filepath.Rel(fc.config.DataDir, path)
			hdr := &tar.Header{
				Name:    rel,
				Size:    info.Size(),
				Mode:    int64(info.Mode()),
				ModTime: info.ModTime(),
			}
			if err := tw.WriteHeader(hdr); err != nil {
				return err
			}
			f, err := os.Open(path)
			if err != nil {
				return err
			}
			defer f.Close()
			_, err = io.Copy(tw, f)
			totalFiles++
			return err
		})
		if err != nil {
			log.Printf("%s export: error walking %s: %v", logPrefix("failover"), streamDir, err)
		}
	}
	log.Printf("%s export: streamed %d recording files", logPrefix("failover"), totalFiles)
}

// HandleRecordingsImport pulls a tar archive from the failover server.
func (fc *FailoverController) HandleRecordingsImport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}

	var req struct {
		ExportURL string `json:"exportUrl"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ExportURL == "" {
		http.Error(w, "exportUrl required", 400)
		return
	}

	exportURL, err := fc.validateExportURL(req.ExportURL)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()

	upstreamReq, err := http.NewRequestWithContext(ctx, http.MethodGet, exportURL.String(), nil)
	if err != nil {
		http.Error(w, "failed to build upstream request", 500)
		return
	}

	resp, err := fc.client.Do(upstreamReq)
	if err != nil {
		http.Error(w, fmt.Sprintf("failed to reach export endpoint: %v", err), 502)
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode == 409 {
		w.WriteHeader(200)
		json.NewEncoder(w).Encode(map[string]interface{}{"status": "nothing_to_import"})
		return
	}
	if resp.StatusCode != 200 {
		http.Error(w, fmt.Sprintf("export returned %d", resp.StatusCode), 502)
		return
	}

	extracted := 0
	tr := tar.NewReader(resp.Body)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			log.Printf("%s import: tar read error: %v", logPrefix("failover"), err)
			break
		}

		clean := filepath.Clean(hdr.Name)
		if strings.HasPrefix(clean, "..") {
			continue
		}

		dest := filepath.Join(fc.config.DataDir, clean)
		if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
			continue
		}

		// Skip if file already exists with same size
		if fi, err := os.Stat(dest); err == nil && fi.Size() == hdr.Size {
			io.Copy(io.Discard, tr)
			continue
		}

		f, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode))
		if err != nil {
			continue
		}
		io.Copy(f, tr)
		f.Close()
		extracted++
	}

	log.Printf("%s import: extracted %d files", logPrefix("failover"), extracted)
	w.WriteHeader(200)
	json.NewEncoder(w).Encode(map[string]interface{}{
		"status": "imported",
		"files":  extracted,
	})
}

// HandleStatus returns failover status.
func (fc *FailoverController) HandleStatus(w http.ResponseWriter, r *http.Request) {
	fc.mu.Lock()
	active := false
	primaryNodeID := ""
	cameraCount := 0
	if fc.state != nil {
		active = fc.state.Active
		primaryNodeID = fc.state.PrimaryNodeID
		cameraCount = len(fc.state.Cameras)
	}
	fc.mu.Unlock()

	json.NewEncoder(w).Encode(map[string]interface{}{
		"active":        active,
		"primaryNodeId": primaryNodeID,
		"cameraCount":   cameraCount,
	})
}

func (fc *FailoverController) fetchRTSPURL(deviceID string) string {
	baseURL := strings.TrimSuffix(fc.config.ManagementURL, "/")
	if baseURL == "" {
		return ""
	}
	req, err := http.NewRequest(http.MethodGet, baseURL+"/api/v1/devices/"+deviceID+"/stream-url", nil)
	if err != nil {
		return ""
	}
	resp, err := fc.client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return ""
	}
	var result struct {
		Data struct {
			RTSPURL string `json:"rtspUrl"`
		} `json:"data"`
	}
	json.NewDecoder(resp.Body).Decode(&result)
	return result.Data.RTSPURL
}

func (fc *FailoverController) validateExportURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid exportUrl")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("exportUrl must use http or https")
	}
	if u.Host == "" {
		return nil, fmt.Errorf("exportUrl host is required")
	}
	if u.User != nil {
		return nil, fmt.Errorf("exportUrl must not contain credentials")
	}
	if strings.TrimSuffix(u.Path, "/") != "/api/v1/failover/recordings/export" {
		return nil, fmt.Errorf("exportUrl path is not allowed")
	}
	// Check allowlist
	if len(fc.config.FailoverImportAllowHosts) > 0 {
		allowed := false
		for _, h := range fc.config.FailoverImportAllowHosts {
			if h == u.Host || h == u.Hostname() {
				allowed = true
				break
			}
		}
		if !allowed {
			return nil, fmt.Errorf("exportUrl host %q is not in allowlist", u.Host)
		}
	}
	return u, nil
}
