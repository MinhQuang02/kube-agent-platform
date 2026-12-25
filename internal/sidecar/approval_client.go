package sidecar

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/approval"
)

// ApprovalClient requests and tracks the approval of held tool calls with the
// platform server.
type ApprovalClient struct {
	url       string
	tokenFile string
	client    *http.Client
}

// approvalClientTimeout bounds every request to the server; it exceeds the
// longest wait of a read.
const approvalClientTimeout = time.Minute

// NewApprovalClient creates a client for the server at serverURL.
func NewApprovalClient(serverURL, tokenFile string, ca []byte) (*ApprovalClient, error) {
	c, err := newServerClient(serverURL, ca, approvalClientTimeout)
	if err != nil {
		return nil, err
	}
	return &ApprovalClient{url: strings.TrimSuffix(serverURL, "/") + approval.Path, tokenFile: tokenFile, client: c}, nil
}

// Request implements proxy.Approvals.
func (c *ApprovalClient) Request(ctx context.Context, req approval.Request) (approval.Status, error) {
	st, _, err := c.do(ctx, http.MethodPost, c.url, req)
	return st, err
}

// Wait implements proxy.Approvals.
func (c *ApprovalClient) Wait(ctx context.Context, id string, wait time.Duration) (approval.Status, error) {
	st, _, err := c.do(ctx, http.MethodGet, c.url+"/"+url.PathEscape(id)+"?wait="+wait.String(), nil)
	return st, err
}

// Use implements proxy.Approvals. If the approval cannot be used, it returns
// the approval's state with the error.
func (c *ApprovalClient) Use(ctx context.Context, id string) (approval.Status, error) {
	st, code, err := c.do(ctx, http.MethodPost, c.url+"/"+url.PathEscape(id)+"/use", nil)
	if err == nil {
		return st, nil
	}
	if code == http.StatusConflict {
		return st, fmt.Errorf("approval %s cannot be used: it is %s", id, st.State)
	}
	return approval.Status{}, err
}

// Cancel implements proxy.Approvals.
func (c *ApprovalClient) Cancel(ctx context.Context, id, reason string) error {
	_, _, err := c.do(ctx, http.MethodPost, c.url+"/"+url.PathEscape(id)+"/cancel", approval.CancelRequest{Reason: reason})
	return err
}

// do sends a request and decodes the approval in a 200 response. A 409
// response carries the approval's state, which is returned with an error.
func (c *ApprovalClient) do(ctx context.Context, method, target string, body any) (approval.Status, int, error) {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return approval.Status{}, 0, err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return approval.Status{}, 0, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if err := authorize(req, c.tokenFile); err != nil {
		return approval.Status{}, 0, err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return approval.Status{}, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return approval.Status{}, resp.StatusCode, err
	}
	var st approval.Status
	decoded := strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") && json.Unmarshal(data, &st) == nil && st.ID != ""
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusConflict && decoded {
			return st, resp.StatusCode, fmt.Errorf("approval %s is %s", st.ID, st.State)
		}
		return approval.Status{}, resp.StatusCode, fmt.Errorf("server responded %s: %s", resp.Status, strings.TrimSpace(string(data)))
	}
	if !decoded {
		return approval.Status{}, resp.StatusCode, fmt.Errorf("invalid approval response: %s", strings.TrimSpace(string(data)))
	}
	return st, resp.StatusCode, nil
}
