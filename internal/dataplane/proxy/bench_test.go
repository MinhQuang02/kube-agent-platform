package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/config"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

// BenchmarkModelCall measures a unary chat completion relayed through the
// model proxy over HTTP, with a model server that answers immediately.
func BenchmarkModelCall(b *testing.B) {
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"c1","model":"gpt-5-mini","choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":1000,"completion_tokens":500}}`)
	}))
	defer llm.Close()
	compiler, err := policy.NewCompiler()
	if err != nil {
		b.Fatal(err)
	}
	snapshot, err := config.Build(compiler, testBundle(llm.URL, "http://mcp.invalid"))
	if err != nil {
		b.Fatal(err)
	}
	p := New(Options{Identity: Identity{Namespace: "team-a", Pod: "triage-0", PodUID: "pod-uid"},
		Sink: event.SinkFunc(func(event.Step) {})})
	p.Update(snapshot)
	srv := httptest.NewServer(p.Handler())
	defer srv.Close()
	client := srv.Client()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/llm/openai/chat/completions", strings.NewReader(chatBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(HeaderRunID, "run-1")
		resp, err := client.Do(req)
		if err != nil {
			b.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			b.Fatalf("status %d", resp.StatusCode)
		}
	}
}
