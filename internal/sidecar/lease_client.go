package sidecar

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/budget"
)

// LeasesPath is the path of the server's budget lease endpoint.
const LeasesPath = "/v1/sidecar/leases"

// LeaseClient obtains budget leases from the platform server.
type LeaseClient struct {
	server *Server
	client *http.Client
}

// NewLeaseClient creates a client of the server.
func NewLeaseClient(server *Server) *LeaseClient {
	return &LeaseClient{server: server, client: server.client(10 * time.Second)}
}

// Lease implements budget.Client.
func (c *LeaseClient) Lease(ctx context.Context, claims []budget.Claim) ([]budget.Grant, error) {
	body, err := json.Marshal(struct {
		Claims []budget.Claim `json:"claims"`
	}{claims})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.server.url+LeasesPath, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if err := c.server.authorize(req); err != nil {
		return nil, err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		err := &statusError{resp.StatusCode, resp.Status, strings.TrimSpace(string(data))}
		if err.refused() {
			return nil, fmt.Errorf("%w: %w", budget.ErrRefused, err)
		}
		return nil, err
	}
	var out struct {
		Grants []budget.Grant `json:"grants"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("invalid lease response: %w", err)
	}
	return out.Grants, nil
}
