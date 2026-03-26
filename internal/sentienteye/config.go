// Package sentienteye integrates mediamtx with the SentientEye VMS management plane.
// All SentientEye-specific code lives in this package to keep upstream merges clean.
package sentienteye

import (
	"os"
	"strconv"
	"strings"
)

// Config holds SentientEye-specific configuration loaded from environment variables.
type Config struct {
	// Management server
	ManagementURL        string
	RegistrationToken    string
	ManagementSSLMode    string // none | tls | mtls
	ManagementCACert     string
	ManagementClientCert string
	ManagementClientKey  string

	// Node identity
	NodeID       string
	NodeEndpoint string
	NodeRole     string // recording-server | failover-server
	StandbyMode  string // cold | hot

	// API key persistence
	NodeAPIKeyFile string

	// SentientEye REST API (separate from mediamtx API)
	APIPort int

	// mediamtx internal addresses (to control paths + proxy)
	MediaMTXAPIAddress      string
	MediaMTXWebRTCAddress   string
	MediaMTXPlaybackAddress string

	// Recording data directory (used for failover export/import)
	DataDir string

	// Failover
	FailoverImportAllowHosts []string
}

// LoadConfig reads SentientEye configuration from environment variables.
func LoadConfig() Config {
	return Config{
		ManagementURL:            envStr("MANAGEMENT_SERVER_URL", "http://localhost:7100"),
		RegistrationToken:        envStr("REGISTRATION_TOKEN", ""),
		ManagementSSLMode:        envStr("MANAGEMENT_SSL_MODE", "none"),
		ManagementCACert:         envStr("MANAGEMENT_CA_CERT", ""),
		ManagementClientCert:     envStr("MANAGEMENT_CLIENT_CERT", ""),
		ManagementClientKey:      envStr("MANAGEMENT_CLIENT_KEY", ""),
		NodeID:                   envStr("NODE_ID", ""),
		NodeEndpoint:             envStr("NODE_ENDPOINT", ""),
		NodeRole:                 envStr("NODE_ROLE", "recording-server"),
		StandbyMode:              envStr("STANDBY_MODE", "cold"),
		NodeAPIKeyFile:           envStr("NODE_API_KEY_FILE", "./data/node_api.key"),
		APIPort:                  envInt("SENTIENTEYE_API_PORT", 7001),
		MediaMTXAPIAddress:       envStr("MTX_API_ADDRESS", "http://127.0.0.1:9997"),
		MediaMTXWebRTCAddress:    envStr("MTX_WEBRTC_ADDRESS", "http://127.0.0.1:8889"),
		MediaMTXPlaybackAddress:  envStr("MTX_PLAYBACK_ADDRESS", "http://127.0.0.1:9996"),
		DataDir:                  envStr("RECORDING_DATA_DIR", "./recordings"),
		FailoverImportAllowHosts: parseCSV(envStr("FAILOVER_IMPORT_ALLOW_HOSTS", "")),
	}
}

// Enabled returns true if the SentientEye integration is configured (management URL is set).
func (c Config) Enabled() bool {
	return c.ManagementURL != ""
}

func envStr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return fallback
}

func parseCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		v := strings.TrimSpace(p)
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}
