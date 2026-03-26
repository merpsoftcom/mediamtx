package sentienteye

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ArchiveMover periodically moves old recording segments to secondary storage.
// It scans the primary recording directory for segments older than the archive
// threshold and moves them to the configured secondary storage path.
type ArchiveMover struct {
	PrimaryDir   string        // mediamtx recording directory
	SecondaryDir string        // secondary/cold storage path
	ArchiveAfter time.Duration // move segments older than this (default: 24h)
	ScanInterval time.Duration // how often to scan (default: 1h)
}

// Run starts the archive mover loop. Blocks until ctx is cancelled.
func (am *ArchiveMover) Run(ctx context.Context) {
	if am.SecondaryDir == "" {
		log.Printf("%s secondary storage not configured — archive mover disabled", logPrefix("archive"))
		return
	}
	if am.ArchiveAfter == 0 {
		am.ArchiveAfter = 24 * time.Hour
	}
	if am.ScanInterval == 0 {
		am.ScanInterval = 1 * time.Hour
	}

	log.Printf("%s starting — primary=%s secondary=%s archiveAfter=%s",
		logPrefix("archive"), am.PrimaryDir, am.SecondaryDir, am.ArchiveAfter)

	// Ensure secondary directory exists
	os.MkdirAll(am.SecondaryDir, 0755)

	ticker := time.NewTicker(am.ScanInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			am.scan()
		}
	}
}

func (am *ArchiveMover) scan() {
	cutoff := time.Now().Add(-am.ArchiveAfter)
	moved := 0
	errors := 0

	err := filepath.Walk(am.PrimaryDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		// Only move completed recording files (not .tmp)
		if strings.HasSuffix(info.Name(), ".tmp") {
			return nil
		}
		if !strings.HasSuffix(info.Name(), ".mp4") && !strings.HasSuffix(info.Name(), ".fmp4") {
			return nil
		}

		if info.ModTime().Before(cutoff) {
			rel, _ := filepath.Rel(am.PrimaryDir, path)
			dest := filepath.Join(am.SecondaryDir, rel)

			if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
				log.Printf("%s failed to create dir for %s: %v", logPrefix("archive"), rel, err)
				errors++
				return nil
			}

			if err := os.Rename(path, dest); err != nil {
				// Cross-device: fall back to copy + delete
				if err := copyFile(path, dest); err != nil {
					log.Printf("%s failed to move %s: %v", logPrefix("archive"), rel, err)
					errors++
					return nil
				}
				os.Remove(path)
			}
			moved++
		}
		return nil
	})

	if err != nil {
		log.Printf("%s scan error: %v", logPrefix("archive"), err)
	}
	if moved > 0 || errors > 0 {
		log.Printf("%s scan complete — moved=%d errors=%d", logPrefix("archive"), moved, errors)
	}

	// Clean up empty directories in primary
	am.cleanEmptyDirs()
}

func (am *ArchiveMover) cleanEmptyDirs() {
	filepath.Walk(am.PrimaryDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || !info.IsDir() || path == am.PrimaryDir {
			return err
		}
		entries, err := os.ReadDir(path)
		if err == nil && len(entries) == 0 {
			os.Remove(path)
		}
		return nil
	})
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()

	buf := make([]byte, 32*1024)
	for {
		n, readErr := in.Read(buf)
		if n > 0 {
			if _, err := out.Write(buf[:n]); err != nil {
				return err
			}
		}
		if readErr != nil {
			break
		}
	}
	return out.Sync()
}
