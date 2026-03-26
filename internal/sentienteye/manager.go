package sentienteye

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"
)

// Manager orchestrates all SentientEye components on top of mediamtx.
// It is started after mediamtx's Core has initialized and communicates
// with mediamtx exclusively through its REST API (no internal coupling).
type Manager struct {
	Config Config

	ctx        context.Context
	cancel     context.CancelFunc
	wg         sync.WaitGroup
	httpClient *http.Client

	registrar  *Registrar
	pathSync   *PathSync
	failover   *FailoverController
	apiServer  *APIServer
}

// New creates a Manager but does not start it.
func New(cfg Config) *Manager {
	ctx, cancel := context.WithCancel(context.Background())

	httpClient := buildHTTPClient(cfg)

	m := &Manager{
		Config:     cfg,
		ctx:        ctx,
		cancel:     cancel,
		httpClient: httpClient,
	}

	m.pathSync = &PathSync{
		mtxAPIAddr: cfg.MediaMTXAPIAddress,
		dataDir:    cfg.DataDir,
		client:     httpClient,
	}

	m.failover = &FailoverController{
		config:   cfg,
		client:   httpClient,
		pathSync: m.pathSync,
	}

	m.registrar = &Registrar{
		config:   cfg,
		client:   httpClient,
		pathSync: m.pathSync,
		failover: m.failover,
	}

	m.apiServer = &APIServer{
		port:     cfg.APIPort,
		failover: m.failover,
		pathSync: m.pathSync,
		config:   cfg,
	}

	return m
}

// Start launches all SentientEye background goroutines.
// Call this after mediamtx Core is fully initialized.
func (m *Manager) Start() {
	log.Printf("[sentienteye] starting manager (node=%s, role=%s, mgmt=%s)",
		m.Config.NodeID, m.Config.NodeRole, m.Config.ManagementURL)

	// Start the SentientEye REST API (failover endpoints, status, etc.)
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.apiServer.Run(m.ctx)
	}()

	// Start registration + heartbeat loop
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.registrar.Run(m.ctx)
	}()

	log.Printf("[sentienteye] manager started — API on :%d", m.Config.APIPort)
}

// Close signals all goroutines to stop and waits for them.
func (m *Manager) Close() {
	log.Println("[sentienteye] shutting down manager")
	m.cancel()

	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		log.Println("[sentienteye] shutdown timed out after 10s")
	}
	log.Println("[sentienteye] manager stopped")
}

// buildHTTPClient creates an HTTP client with optional TLS/mTLS for management server.
func buildHTTPClient(cfg Config) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = 10

	// TODO: implement TLS/mTLS based on cfg.ManagementSSLMode
	// For now, use plain HTTP (dev mode)
	if cfg.ManagementSSLMode != "none" {
		log.Printf("[sentienteye] WARNING: TLS mode '%s' not yet implemented, using plain HTTP", cfg.ManagementSSLMode)
	}

	return &http.Client{
		Transport: transport,
		Timeout:   30 * time.Second,
	}
}

func logPrefix(component string) string {
	return fmt.Sprintf("[sentienteye:%s]", component)
}
