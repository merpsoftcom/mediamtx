package sentienteye

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"sync"
)

// PathSync manages mediamtx path configurations via the mediamtx REST API.
// It adds/removes RTSP source paths so mediamtx handles all protocol work.
type PathSync struct {
	mtxAPIAddr string
	dataDir    string
	client     *http.Client

	mu         sync.Mutex
	activePaths map[string]string // streamID → rtspURL
}

// CameraAssignment represents a camera assigned to this recording node.
type CameraAssignment struct {
	DeviceID string `json:"deviceId"`
	StreamID string `json:"streamId"`
	RTSPURL  string `json:"rtspUrl"`
}

// SyncCameras reconciles the set of mediamtx paths with the assigned cameras.
// It adds new paths, updates changed RTSP URLs, and removes unassigned ones.
// protectedIDs are stream IDs that must not be removed (failover streams).
func (ps *PathSync) SyncCameras(cameras []CameraAssignment, protectedIDs map[string]bool) {
	ps.mu.Lock()
	defer ps.mu.Unlock()

	if ps.activePaths == nil {
		ps.activePaths = make(map[string]string)
	}

	assigned := make(map[string]bool, len(cameras))

	// Add or update paths
	for _, cam := range cameras {
		if cam.RTSPURL == "" {
			continue
		}
		assigned[cam.StreamID] = true

		prevURL, exists := ps.activePaths[cam.StreamID]
		if exists && prevURL == cam.RTSPURL {
			continue // no change
		}

		if exists {
			log.Printf("%s RTSP URL changed for %s — updating path", logPrefix("pathsync"), cam.StreamID)
			ps.removePath(cam.StreamID)
		}

		if err := ps.addPath(cam.StreamID, cam.RTSPURL); err != nil {
			log.Printf("%s failed to add path %s: %v", logPrefix("pathsync"), cam.StreamID, err)
			continue
		}
		ps.activePaths[cam.StreamID] = cam.RTSPURL
	}

	// Remove paths no longer assigned (skip protected failover streams)
	for streamID := range ps.activePaths {
		if assigned[streamID] || protectedIDs[streamID] {
			continue
		}
		log.Printf("%s stream %s not assigned — removing path", logPrefix("pathsync"), streamID)
		ps.removePath(streamID)
		delete(ps.activePaths, streamID)
	}

	log.Printf("%s sync complete — %d active paths", logPrefix("pathsync"), len(ps.activePaths))
}

// AddPath adds a single RTSP source path to mediamtx.
func (ps *PathSync) AddPath(streamID, rtspURL string) error {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if ps.activePaths == nil {
		ps.activePaths = make(map[string]string)
	}
	if err := ps.addPath(streamID, rtspURL); err != nil {
		return err
	}
	ps.activePaths[streamID] = rtspURL
	return nil
}

// RemovePath removes a single path from mediamtx.
func (ps *PathSync) RemovePath(streamID string) error {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	ps.removePath(streamID)
	delete(ps.activePaths, streamID)
	return nil
}

// ListActivePaths returns a copy of the current active path map.
func (ps *PathSync) ListActivePaths() map[string]string {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	result := make(map[string]string, len(ps.activePaths))
	for k, v := range ps.activePaths {
		result[k] = v
	}
	return result
}

// ActivePathCount returns the number of active paths.
func (ps *PathSync) ActivePathCount() int {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return len(ps.activePaths)
}

// addPath calls mediamtx API to create a path with an RTSP source.
func (ps *PathSync) addPath(streamID, rtspURL string) error {
	// mediamtx path config: source is the RTSP URL.
	// Recording settings (record, recordPath, format, retention) are inherited
	// from pathDefaults in the mediamtx.yml config file.
	pathConf := map[string]interface{}{
		"source":         rtspURL,
		"sourceOnDemand": false, // always pull from camera
		"rtspTransport":  "tcp", // TCP interleaved for reliability
	}

	body, err := json.Marshal(pathConf)
	if err != nil {
		return fmt.Errorf("marshal path config: %w", err)
	}

	url := fmt.Sprintf("%s/v3/config/paths/add/%s", ps.mtxAPIAddr, streamID)
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := ps.client.Do(req)
	if err != nil {
		return fmt.Errorf("mediamtx API call: %w", err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)

	if resp.StatusCode >= 300 {
		return fmt.Errorf("mediamtx API returned %d for path add %s", resp.StatusCode, streamID)
	}

	log.Printf("%s added path %s → %s (record=true)", logPrefix("pathsync"), streamID, rtspURL)
	return nil
}

// removePath calls mediamtx API to delete a path.
func (ps *PathSync) removePath(streamID string) {
	url := fmt.Sprintf("%s/v3/config/paths/delete/%s", ps.mtxAPIAddr, streamID)
	req, err := http.NewRequest(http.MethodDelete, url, nil)
	if err != nil {
		log.Printf("%s failed to build delete request for %s: %v", logPrefix("pathsync"), streamID, err)
		return
	}

	resp, err := ps.client.Do(req)
	if err != nil {
		log.Printf("%s failed to delete path %s: %v", logPrefix("pathsync"), streamID, err)
		return
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)

	if resp.StatusCode >= 300 && resp.StatusCode != 404 {
		log.Printf("%s mediamtx API returned %d for path delete %s", logPrefix("pathsync"), resp.StatusCode, streamID)
	}
}
