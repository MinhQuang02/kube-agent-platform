package sidecar

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/task"
)

// taskWait is the long-polling duration requested from the server.
const taskWait = 30 * time.Second

// TaskClient obtains the task of the pod from the platform server.
type TaskClient struct {
	url       string
	tokenFile string
	client    *http.Client
	log       *slog.Logger
}

// NewTaskClient creates a client for the server at serverURL.
func NewTaskClient(serverURL, tokenFile string, ca []byte, log *slog.Logger) (*TaskClient, error) {
	c, err := newServerClient(serverURL, ca, taskWait+30*time.Second)
	if err != nil {
		return nil, err
	}
	return &TaskClient{url: strings.TrimSuffix(serverURL, "/") + task.ServerPath + "?wait=" + taskWait.String(),
		tokenFile: tokenFile, client: c, log: log}, nil
}

// Task implements proxy.Tasks. It keeps trying while the server is unreachable.
func (c *TaskClient) Task(ctx context.Context) (*task.Assignment, error) {
	backoff := minBackoff
	for {
		assigned, err := c.fetch(ctx)
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case err == nil && assigned != nil:
			return assigned, nil
		case err == nil:
			backoff = minBackoff
			continue
		}
		c.log.Error("fetching the task of the pod failed", "error", err)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(backoff/2 + rand.N(backoff/2+1)):
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

// fetch waits for the task once. It returns nil without an error if the pod has
// none yet.
func (c *TaskClient) fetch(ctx context.Context) (*task.Assignment, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url, nil)
	if err != nil {
		return nil, err
	}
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
		return nil, fmt.Errorf("reading the task: %w", err)
	}
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNoContent:
		return nil, nil
	default:
		return nil, fmt.Errorf("server responded %s: %s", resp.Status, strings.TrimSpace(string(data)))
	}
	out := &task.Assignment{}
	if err := json.Unmarshal(data, out); err != nil || out.Name == "" {
		return nil, fmt.Errorf("invalid task response: %.200s", data)
	}
	return out, nil
}
