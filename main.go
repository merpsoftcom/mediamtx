// main executable.
package main

import (
	"os"

	"github.com/bluenviron/mediamtx/internal/core"
	"github.com/bluenviron/mediamtx/internal/sentienteye"
)

func main() {
	s, ok := core.New(os.Args[1:])
	if !ok {
		os.Exit(1)
	}

	// Start SentientEye integration layer (management server registration,
	// camera path sync, failover controller, archive mover).
	cfg := sentienteye.LoadConfig()
	if cfg.Enabled() {
		mgr := sentienteye.New(cfg)
		mgr.Start()
		defer mgr.Close()
	}

	s.Wait()
}
