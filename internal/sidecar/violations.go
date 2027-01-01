package sidecar

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// ViolationsPath is the path of the server's violation endpoint.
const ViolationsPath = "/v1/sidecar/violations"

// ViolationBypass is the kind of a violation in which a container of the pod
// reached the network around the sidecar.
const ViolationBypass = "Bypass"

// Violation is a breach of the pod's isolation that the sidecar detected.
type Violation struct {
	Kind    string   `json:"kind"`
	Message string   `json:"message"`
	Sockets []Socket `json:"sockets,omitempty"`
}

// ViolationReporter reports violations to the platform server, which
// quarantines the agent. A report is retried until the server accepts it or
// the context ends.
type ViolationReporter struct {
	server *Server
	client *http.Client
	log    *slog.Logger
	// backoff bounds the delay between attempts.
	backoff time.Duration
}

// NewViolationReporter creates a reporter to the server.
func NewViolationReporter(server *Server, log *slog.Logger) *ViolationReporter {
	if log == nil {
		log = slog.Default()
	}
	return &ViolationReporter{server: server, client: server.client(30 * time.Second), log: log, backoff: 30 * time.Second}
}

// Report sends a violation, retrying with exponential backoff.
func (r *ViolationReporter) Report(ctx context.Context, v Violation) {
	body, err := json.Marshal(v)
	if err != nil {
		r.log.Error("encoding a violation failed", "error", err)
		return
	}
	delay := 250 * time.Millisecond
	for {
		err := r.send(ctx, body)
		if err == nil {
			return
		}
		r.log.Error("reporting a violation to the server failed", "error", err, "retryIn", delay)
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(delay*2, r.backoff)
	}
}

func (r *ViolationReporter) send(ctx context.Context, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.server.url+ViolationsPath, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if err := r.server.authorize(req); err != nil {
		return err
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("server responded %s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	return nil
}
