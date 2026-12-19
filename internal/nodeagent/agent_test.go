package nodeagent

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

type memorySender struct {
	mu      sync.Mutex
	batches [][]event.RuntimeEvent
	errs    []error
}

func (m *memorySender) Send(_ context.Context, events []event.RuntimeEvent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.errs) > 0 {
		err := m.errs[0]
		m.errs = m.errs[1:]
		if err != nil {
			return err
		}
	}
	m.batches = append(m.batches, append([]event.RuntimeEvent(nil), events...))
	return nil
}

func (m *memorySender) events() []event.RuntimeEvent {
	m.mu.Lock()
	defer m.mu.Unlock()
	var all []event.RuntimeEvent
	for _, b := range m.batches {
		all = append(all, b...)
	}
	return all
}

func runAgent(t *testing.T, o Options) (*Agent, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tetragon.log")
	appendTo(t, path, "")
	o.Follower = &Follower{Path: path, Poll: 5 * time.Millisecond}
	o.Parser = testParser()
	if o.FlushInterval == 0 {
		o.FlushInterval = 10 * time.Millisecond
	}
	o.Metrics = prometheus.NewRegistry()
	a := New(o)
	a.retryBase = 10 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	waitForOpen()
	return a, path
}

func eventually(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestAgentReportsEventsOfGovernedPods(t *testing.T) {
	sender := &memorySender{}
	a, path := runAgent(t, Options{Sender: sender, BatchSize: 2})
	ungoverned := strings.ReplaceAll(execLine("web", "app", "/bin/ls", ""), governed, `"app":"web"`)
	appendTo(t, path, strings.Join([]string{
		execLine("builder-x", "agent", "/usr/bin/curl", ""),
		ungoverned,
		`{"process_exec":{"kap.dev/agent"`,
		kprobeLine("kap-agent-runtime", FuncTCPConnect, connectArgs("203.0.113.7", 443)),
		execLine("builder-x", "agent", "/usr/bin/git", "clone"),
	}, "\n")+"\n")

	eventually(t, func() bool { return len(sender.events()) == 3 })
	got := sender.events()
	if got[0].Process.Binary != "/usr/bin/curl" || got[1].Kind != event.KindNetworkConnect || got[2].Process.Binary != "/usr/bin/git" {
		t.Errorf("events = %+v", got)
	}
	if n := testutil.ToFloat64(a.read); n != 3 {
		t.Errorf("read = %v", n)
	}
	eventually(t, func() bool { return testutil.ToFloat64(a.sent) == 3 })
	if n := testutil.ToFloat64(a.dropped.WithLabelValues(dropMalformed)); n != 1 {
		t.Errorf("malformed = %v", n)
	}
}

func TestAgentLimitsEventsPerPod(t *testing.T) {
	sender := &memorySender{}
	a, path := runAgent(t, Options{Sender: sender, EventsPerPod: 0.001, BurstPerPod: 2})
	var lines []string
	for range 5 {
		lines = append(lines, execLine("builder-x", "agent", "/bin/true", ""))
	}
	lines = append(lines, execLine("builder-y", "agent", "/bin/true", ""))
	appendTo(t, path, strings.Join(lines, "\n")+"\n")

	eventually(t, func() bool { return len(sender.events()) == 3 })
	if n := testutil.ToFloat64(a.dropped.WithLabelValues(dropRateLimited)); n != 3 {
		t.Errorf("rate limited = %v", n)
	}
}

func TestAgentRetriesUnavailableServers(t *testing.T) {
	sender := &memorySender{errs: []error{errors.New("connection refused"), errors.New("connection refused")}}
	a, path := runAgent(t, Options{Sender: sender})
	appendTo(t, path, execLine("builder-x", "agent", "/bin/true", "")+"\n")

	eventually(t, func() bool { return len(sender.events()) == 1 })
	if n := testutil.ToFloat64(a.failed); n != 2 {
		t.Errorf("failures = %v", n)
	}
}

func TestAgentDropsRejectedBatches(t *testing.T) {
	sender := &memorySender{errs: []error{&RejectedError{Status: 400, Message: "invalid event batch"}}}
	a, path := runAgent(t, Options{Sender: sender})
	appendTo(t, path, execLine("builder-x", "agent", "/bin/true", "")+"\n")
	eventually(t, func() bool { return testutil.ToFloat64(a.dropped.WithLabelValues(dropRejected)) == 1 })

	appendTo(t, path, execLine("builder-x", "agent", "/bin/false", "")+"\n")
	eventually(t, func() bool { return len(sender.events()) == 1 })
	if got := sender.events()[0].Process.Binary; got != "/bin/false" {
		t.Errorf("delivered %s", got)
	}
}

func TestAgentDropsEventsWhileTheQueueIsFull(t *testing.T) {
	block := make(chan struct{})
	sender := &blockingSender{release: block}
	a, path := runAgent(t, Options{Sender: sender, QueueSize: 2, BatchSize: 1})
	defer close(block)
	var lines []string
	for range 6 {
		lines = append(lines, execLine("builder-x", "agent", "/bin/true", ""))
	}
	appendTo(t, path, strings.Join(lines, "\n")+"\n")
	// Two events wait in the queue, one more may be being sent, and the rest
	// are dropped.
	eventually(t, func() bool { return testutil.ToFloat64(a.dropped.WithLabelValues(dropQueueFull)) >= 3 })
	if n := testutil.ToFloat64(a.dropped.WithLabelValues(dropQueueFull)); n > 4 {
		t.Errorf("dropped %v events", n)
	}
}

type blockingSender struct{ release chan struct{} }

func (b *blockingSender) Send(ctx context.Context, _ []event.RuntimeEvent) error {
	select {
	case <-b.release:
	case <-ctx.Done():
	}
	return nil
}
