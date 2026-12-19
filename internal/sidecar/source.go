package sidecar

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"os"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/config"
)

// FileSource reads the configuration bundle from a JSON or YAML file and
// applies it again whenever the file content changes. It suits bundles mounted
// from a Secret, which the kubelet updates in place.
type FileSource struct {
	Path string
	// Interval is the polling interval. Defaults to two seconds.
	Interval time.Duration
	Logger   *slog.Logger
}

// Run implements Source.
func (f *FileSource) Run(ctx context.Context, apply func(*config.Bundle) error) {
	interval := f.Interval
	if interval <= 0 {
		interval = 2 * time.Second
	}
	log := f.Logger
	if log == nil {
		log = slog.Default()
	}
	t := time.NewTicker(interval)
	defer t.Stop()

	var applied [sha256.Size]byte
	readErr := ""
	for {
		data, err := os.ReadFile(f.Path)
		switch {
		case err != nil:
			if err.Error() != readErr {
				log.Error("reading configuration file failed", "path", f.Path, "error", err)
				readErr = err.Error()
			}
		case sha256.Sum256(data) != applied:
			readErr = ""
			applied = sha256.Sum256(data)
			b, err := ParseBundle(data)
			if err != nil {
				log.Error("parsing configuration file failed", "path", f.Path, "error", err)
				break
			}
			// A bundle that fails to apply is not retried until the file
			// changes; the error is reported by apply and the status endpoint.
			_ = apply(b)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// ParseBundle decodes a JSON or YAML bundle. Unknown fields are ignored, so
// that bundles produced by newer control planes remain readable. A bundle
// without a version is versioned by its content.
func ParseBundle(data []byte) (*config.Bundle, error) {
	var b config.Bundle
	if err := yaml.Unmarshal(data, &b); err != nil {
		return nil, fmt.Errorf("decoding bundle: %w", err)
	}
	if b.Version == "" {
		sum := sha256.Sum256(data)
		b.Version = hex.EncodeToString(sum[:8])
	}
	return &b, nil
}
