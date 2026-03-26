package sentienteye

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Registrar handles registration with the SentientEye management server
// and runs a periodic heartbeat loop that also syncs camera assignments.
type Registrar struct {
	config   Config
	client   *http.Client
	pathSync *PathSync
	failover *FailoverController

	nodeAPIKey string
	startTime  time.Time
}

// Run starts the registration + heartbeat loop. Blocks until ctx is cancelled.
func (r *Registrar) Run(ctx context.Context) {
	r.startTime = time.Now()

	// Resolve node ID
	if r.config.NodeID == "" {
		hostname, _ := os.Hostname()
		r.config.NodeID = hostname
	}

	// Resolve endpoint
	if r.config.NodeEndpoint == "" {
		r.config.NodeEndpoint = fmt.Sprintf("http://%s:%d", detectAdvertiseHost(), r.config.APIPort)
	}
	r.config.NodeEndpoint = strings.TrimSuffix(r.config.NodeEndpoint, "/")

	// Load persisted API key
	if key, err := r.loadAPIKey(); err == nil && key != "" {
		r.nodeAPIKey = key
		log.Printf("%s loaded persisted API key from %s", logPrefix("reg"), r.config.NodeAPIKeyFile)
	}

	// Retry registration until management server is reachable
	for attempt := 1; attempt <= 12; attempt++ {
		select {
		case <-ctx.Done():
			return
		default:
		}

		err := r.register()
		if err == nil {
			break
		}
		log.Printf("%s registration attempt %d/12 failed: %v", logPrefix("reg"), attempt, err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}

	// Heartbeat loop
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.heartbeat()
			r.syncCameras()
		}
	}
}

func (r *Registrar) register() error {
	absDataDir, _ := filepath.Abs(r.config.DataDir)
	body, _ := json.Marshal(map[string]interface{}{
		"nodeId":   r.config.NodeID,
		"role":     r.config.NodeRole,
		"endpoint": r.config.NodeEndpoint,
		"version":  "2.0.0-mediamtx",
		"dataDir":  absDataDir,
	})

	req, err := http.NewRequest(http.MethodPost, r.config.ManagementURL+"/api/v1/ops/register", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	if r.nodeAPIKey != "" {
		req.Header.Set("Authorization", "Bearer "+r.nodeAPIKey)
	} else if r.config.RegistrationToken != "" {
		req.Header.Set("X-Registration-Token", r.config.RegistrationToken)
	}

	resp, err := r.client.Do(req)
	if err != nil {
		return fmt.Errorf("register call: %w", err)
	}
	defer resp.Body.Close()

	// Handle rejected API key — clear and retry
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		log.Printf("%s stored API key rejected (%d) — clearing and retrying", logPrefix("reg"), resp.StatusCode)
		r.nodeAPIKey = ""
		r.saveAPIKey("")

		body2, _ := json.Marshal(map[string]interface{}{
			"nodeId":   r.config.NodeID,
			"role":     r.config.NodeRole,
			"endpoint": r.config.NodeEndpoint,
			"version":  "2.0.0-mediamtx",
		})
		req2, _ := http.NewRequest(http.MethodPost, r.config.ManagementURL+"/api/v1/ops/register", bytes.NewReader(body2))
		req2.Header.Set("Content-Type", "application/json")
		resp2, err := r.client.Do(req2)
		if err != nil {
			return fmt.Errorf("retry register: %w", err)
		}
		defer resp2.Body.Close()
		resp = resp2
	}

	if resp.StatusCode >= 300 {
		return fmt.Errorf("registration returned %d", resp.StatusCode)
	}

	var result map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}

	if apiKey, ok := result["nodeApiKey"].(string); ok && apiKey != "" {
		r.nodeAPIKey = apiKey
		r.saveAPIKey(apiKey)
		log.Printf("%s received and persisted node API key", logPrefix("reg"))
	}

	log.Printf("%s registered with management server as %s", logPrefix("reg"), r.config.NodeID)
	r.syncCameras()
	return nil
}

func (r *Registrar) heartbeat() {
	metrics := CollectSystemMetrics()
	uptime := time.Since(r.startTime).Seconds()

	body, _ := json.Marshal(map[string]interface{}{
		"nodeId":       r.config.NodeID,
		"serviceRole":  r.config.NodeRole,
		"role":         r.config.NodeRole,
		"uptime":       uptime,
		"activeStreams": r.pathSync.ActivePathCount(),
		"metrics":      metrics,
	})

	req, err := http.NewRequest(http.MethodPost, r.config.ManagementURL+"/api/v1/ops/heartbeat", bytes.NewReader(body))
	if err != nil {
		log.Printf("%s failed to build heartbeat request: %v", logPrefix("reg"), err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if r.nodeAPIKey != "" {
		req.Header.Set("Authorization", "Bearer "+r.nodeAPIKey)
	}

	resp, err := r.client.Do(req)
	if err != nil {
		log.Printf("%s heartbeat failed: %v", logPrefix("reg"), err)
		return
	}
	resp.Body.Close()

	log.Printf("%s heartbeat OK — uptime=%ds streams=%d", logPrefix("reg"), int(uptime), r.pathSync.ActivePathCount())
}

func (r *Registrar) syncCameras() {
	req, err := http.NewRequest(http.MethodGet,
		fmt.Sprintf("%s/api/v1/ops/assigned-cameras?node_id=%s", r.config.ManagementURL, r.config.NodeID), nil)
	if err != nil {
		log.Printf("%s failed to build camera sync request: %v", logPrefix("reg"), err)
		return
	}
	if r.nodeAPIKey != "" {
		req.Header.Set("Authorization", "Bearer "+r.nodeAPIKey)
	}

	resp, err := r.client.Do(req)
	if err != nil {
		log.Printf("%s camera sync failed: %v", logPrefix("reg"), err)
		return
	}
	defer resp.Body.Close()

	var cameras []CameraAssignment
	if err := json.NewDecoder(resp.Body).Decode(&cameras); err != nil {
		log.Printf("%s camera sync decode failed: %v", logPrefix("reg"), err)
		return
	}

	r.pathSync.SyncCameras(cameras, r.protectedStreamIDs())
}

func (r *Registrar) protectedStreamIDs() map[string]bool {
	if r.failover != nil {
		return r.failover.ProtectedStreamIDs()
	}
	return nil
}

func (r *Registrar) loadAPIKey() (string, error) {
	if r.config.NodeAPIKeyFile == "" {
		return "", nil
	}
	data, err := os.ReadFile(r.config.NodeAPIKeyFile)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

func (r *Registrar) saveAPIKey(key string) {
	if r.config.NodeAPIKeyFile == "" {
		return
	}
	dir := filepath.Dir(r.config.NodeAPIKeyFile)
	os.MkdirAll(dir, 0700)
	if err := os.WriteFile(r.config.NodeAPIKeyFile, []byte(key), 0600); err != nil {
		log.Printf("%s failed to save API key: %v", logPrefix("reg"), err)
	}
}

func detectAdvertiseHost() string {
	ifaces, err := net.Interfaces()
	if err == nil {
		for _, iface := range ifaces {
			if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
				continue
			}
			addrs, _ := iface.Addrs()
			for _, addr := range addrs {
				var ip net.IP
				switch v := addr.(type) {
				case *net.IPNet:
					ip = v.IP
				case *net.IPAddr:
					ip = v.IP
				}
				if ip != nil && ip.To4() != nil && !ip.IsLoopback() {
					return ip.String()
				}
			}
		}
	}
	return "127.0.0.1"
}
