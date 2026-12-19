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
	url       string
	tokenFile string
	client    *http.Client
}

// NewLeaseClient creates a client for the server at serverURL.
func NewLeaseClient(serverURL, tokenFile string, ca []byte) (*LeaseClient, error) {
	c, err := newServerClient(serverURL, ca, 10*time.Second)
	if err != nil {
		return nil, err
	}
	return &LeaseClient{url: strings.TrimSuffix(serverURL, "/") + LeasesPath, tokenFile: tokenFile, client: c}, nil
}

// Lease implements budget.Client.
func (c *LeaseClient) Lease(ctx context.Context, claims []budget.Claim) ([]budget.Grant, error) {
	body, err := json.Marshal(struct {
		Claims []budget.Claim `json:"claims"`
	}{claims})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if err := authorize(req, c.tokenFile); err != nil {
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
		return nil, fmt.Errorf("server responded %s: %s", resp.Status, strings.TrimSpace(string(data)))
	}
	var out struct {
		Grants []budget.Grant `json:"grants"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("invalid lease response: %w", err)
	}
	return out.Grants, nil
}
