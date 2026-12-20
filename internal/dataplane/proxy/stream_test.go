package proxy

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// blockingStream is an upstream that sends one event of a stream, then waits
// for release before ending the stream.
func blockingStream(t *testing.T, first string) (url string, release func()) {
	t.Helper()
	ch := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "data: %s\n\n", first)
		w.(http.Flusher).Flush()
		select {
		case <-ch:
		case <-r.Context().Done():
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	var once bool
	release = func() {
		if !once {
			once = true
			close(ch)
		}
	}
	t.Cleanup(func() {
		release()
		srv.Close()
	})
	return srv.URL, release
}

// firstEvent reads the first event of a streamed response, and fails if it
// does not arrive while the upstream holds the rest of the stream back.
func firstEvent(t *testing.T, resp *http.Response) string {
	t.Helper()
	line := make(chan string, 1)
	go func() {
		s, _ := bufio.NewReader(resp.Body).ReadString('\n')
		line <- s
	}()
	select {
	case s := <-line:
		return strings.TrimSpace(s)
	case <-time.After(5 * time.Second):
		t.Fatal("the first event was not relayed before the stream ended")
		return ""
	}
}

func TestStreamedModelResponsesAreRelayedAsTheyArrive(t *testing.T) {
	upstream, release := blockingStream(t, `{"choices":[{"delta":{"content":"Hel"}}]}`)
	p, _ := newTestProxy(t, testBundle(upstream, "http://mcp.invalid"))
	srv := httptest.NewServer(p.Handler())
	defer srv.Close()

	resp, err := srv.Client().Post(srv.URL+"/llm/openai/chat/completions", "application/json",
		strings.NewReader(`{"model":"gpt-5-mini","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if got := firstEvent(t, resp); !strings.Contains(got, `"Hel"`) {
		t.Errorf("first event = %q", got)
	}
	release()
}

func TestStreamedToolResponsesAreRelayedAsTheyArrive(t *testing.T) {
	upstream, release := blockingStream(t, `{"jsonrpc":"2.0","method":"notifications/progress","params":{}}`)
	b := testBundle("http://llm.invalid", upstream)
	b.ToolServers[0].Spec.URL = upstream
	p, _ := newTestProxy(t, b)
	srv := httptest.NewServer(p.Handler())
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/mcp/tickets", strings.NewReader(toolCall(1, "search_tickets", `{}`)))
	req.Header = mcpHeaders("run-1", false)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if got := firstEvent(t, resp); !strings.Contains(got, "notifications/progress") {
		t.Errorf("first event = %q", got)
	}
	release()
}
