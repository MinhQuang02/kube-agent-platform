package sidecar

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/proxy"
)

const bundleTemplate = `
version: %q
agent:
  metadata:
    name: summarizer
    namespace: team-a
  spec:
    mode: Task
    models:
      - provider: openai
    quarantine: %s
providers:
  - metadata:
      name: openai
    spec:
      type: OpenAI
      baseURL: %s
      credentialsRef:
        name: openai
        key: api-key
credentials:
  openai/api-key: sk-platform
`

type steps struct {
	mu  sync.Mutex
	all []event.Step
}

func (s *steps) Emit(st event.Step) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.all = append(s.all, st)
}

func (s *steps) kinds() []event.Kind {
	s.mu.Lock()
	defer s.mu.Unlock()
	var kinds []event.Kind
	for i := range s.all {
		kinds = append(kinds, s.all[i].Kind)
	}
	return kinds
}

func writeBundle(t *testing.T, path, version, quarantine, baseURL string) {
	t.Helper()
	// Write and rename so that the poller never reads a partial file.
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, fmt.Appendf(nil, bundleTemplate, version, quarantine, baseURL), 0o600); err != nil {
		t.Fatal(err)
	}
	// On Windows, replacing a file fails while the poller has it open.
	var err error
	for range 50 {
		if err = os.Rename(tmp, path); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal(err)
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func getStatus(t *testing.T, admin string) Status {
	t.Helper()
	resp, err := http.Get("http://" + admin + "/status")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var st Status
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestListenPerFamily(t *testing.T) {
	listeners, err := listenPerFamily(":0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, l := range listeners {
			_ = l.Close()
		}
	})
	port := listeners[0].Addr().(*net.TCPAddr).Port
	for i, l := range listeners {
		a := l.Addr().(*net.TCPAddr)
		if a.Port != port || (a.IP.To4() != nil) != (i == 0) {
			t.Errorf("listener %d = %v", i, a)
		}
	}
	hosts := []string{"127.0.0.1", "::1"}[:len(listeners)]
	for i, host := range hosts {
		conn, err := net.Dial("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.Close()
		accepted, err := listeners[i].Accept()
		if err != nil {
			t.Fatal(err)
		}
		_ = accepted.Close()
	}

	one, err := listenPerFamily("127.0.0.1:0")
	if err != nil || len(one) != 1 {
		t.Fatalf("listeners of an address = %v, %v", one, err)
	}
	_ = one[0].Close()
	if _, err := listenPerFamily("invalid"); err == nil {
		t.Error("an invalid address was accepted")
	}
}

func TestSidecar(t *testing.T) {
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-platform" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":4}}`)
	}))
	defer llm.Close()

	path := filepath.Join(t.TempDir(), "bundle.yaml")
	rec := &steps{}
	s, err := New(Options{
		Identity:     proxy.Identity{Namespace: "team-a", Pod: "summarizer-x", PodUID: "uid-1"},
		ProxyAddr:    "127.0.0.1:0",
		AdminAddr:    "127.0.0.1:0",
		OutboundAddr: "127.0.0.1:0",
		InboundAddr:  "127.0.0.1:0",
		Source:       &FileSource{Path: path, Interval: 20 * time.Millisecond},
		Sink:         rec,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Listen(); err != nil {
		t.Fatal(err)
	}
	admin, proxyAddr := s.Addr(ListenerAdmin).String(), s.Addr(ListenerProxy).String()
	if s.Addr(ListenerOutbound) == nil || s.Addr(ListenerInbound) == nil {
		t.Fatal("interception listeners are not open")
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	defer cancel()

	ready := func() bool {
		resp, err := http.Get("http://" + admin + "/healthz/ready")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}
	if ready() {
		t.Fatal("ready before any configuration was loaded")
	}

	writeBundle(t, path, "v1", "null", llm.URL)
	eventually(t, "readiness", ready)

	call := func() int {
		resp, err := http.Post("http://"+proxyAddr+"/llm/openai/chat/completions", "application/json",
			strings.NewReader(`{"model":"gpt-5-mini","messages":[]}`))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if code := call(); code != http.StatusOK {
		t.Fatalf("model call status = %d", code)
	}
	if st := getStatus(t, admin); !st.Ready || st.ConfigVersion != "v1" || st.Agent != "team-a/summarizer" || st.Mode != "Task" || st.ActiveRuns != 1 {
		t.Errorf("status = %+v", st)
	}

	// The agent names another run of its own.
	req, _ := http.NewRequest(http.MethodPost, "http://"+proxyAddr+"/llm/openai/chat/completions",
		strings.NewReader(`{"model":"gpt-5-mini","messages":[]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(proxy.HeaderRunID, "conversation-1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	// A configuration change takes effect without a restart.
	writeBundle(t, path, "v2", "{reason: incident}", llm.URL)
	eventually(t, "quarantine", func() bool { return call() == http.StatusForbidden })

	// An invalid configuration is rejected and the previous one stays in force.
	writeBundle(t, path, "v3", "null", "not a url")
	eventually(t, "rejection", func() bool { return getStatus(t, admin).LastError != "" })
	if st := getStatus(t, admin); st.ConfigVersion != "v2" {
		t.Errorf("configuration version = %s after a rejected update", st.ConfigVersion)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("sidecar did not stop")
	}
	ended := 0
	for _, kind := range rec.kinds() {
		if kind == event.KindRunEnded {
			ended++
		}
	}
	if ended != 2 {
		t.Errorf("%d runs ended on shutdown, want the pod's and the one the agent named: %v", ended, rec.kinds())
	}
}

func TestNewRequiresSource(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Error("New() without a source succeeded")
	}
}

func TestParseBundle(t *testing.T) {
	b, err := ParseBundle([]byte(`{"agent":{"metadata":{"name":"a"}},"futureField":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if b.Agent.Name != "a" || len(b.Version) != 16 {
		t.Errorf("bundle = %+v", b)
	}
	again, _ := ParseBundle([]byte(`{"agent":{"metadata":{"name":"a"}},"futureField":true}`))
	if again.Version != b.Version {
		t.Error("content version is not deterministic")
	}
	if _, err := ParseBundle([]byte(`agent: [`)); err == nil {
		t.Error("invalid bundle parsed")
	}
}

func TestListenFailureClosesListeners(t *testing.T) {
	s, err := New(Options{Source: &FileSource{Path: "unused"}, ProxyAddr: "127.0.0.1:0", AdminAddr: "invalid address"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Listen(); err == nil {
		t.Fatal("Listen() succeeded with an invalid address")
	}
	if s.Addr(ListenerProxy) != nil {
		t.Error("listeners are kept after a failure")
	}
}
