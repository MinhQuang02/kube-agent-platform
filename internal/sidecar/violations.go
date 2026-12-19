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
	url       string
	tokenFile string
	client    *http.Client
	log       *slog.Logger
	// backoff bounds the delay between attempts.
	backoff time.Duration
}

// NewViolationReporter creates a reporter for the server at serverURL.
func NewViolationReporter(serverURL string, ca []byte, tokenFile string, log *slog.Logger) (*ViolationReporter, error) {
	client, err := newServerClient(serverURL, ca, 30*time.Second)
	if err != nil {
		return nil, err
	}
	if log == nil {
		log = slog.Default()
	}
	return &ViolationReporter{url: strings.TrimSuffix(serverURL, "/") + ViolationsPath, tokenFile: tokenFile,
		client: client, log: log, backoff: 30 * time.Second}, nil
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
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if err := authorize(req, r.tokenFile); err != nil {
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
