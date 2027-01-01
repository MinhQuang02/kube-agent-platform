package proxy

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/oidc"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

// outcome is the result of a request that may wait for the agent.
type outcome struct {
	id     string
	err    error
	waited time.Duration
	done   bool
}

// beginAsync starts a request in the background and returns a function that
// returns its outcome so far, once every goroutine of the test is blocked.
func beginAsync(ctx context.Context, f *inboundRuns, req inboundRequest) func() outcome {
	var mu sync.Mutex
	var out outcome
	go func() {
		start := time.Now()
		id, err := f.begin(ctx, req)
		mu.Lock()
		defer mu.Unlock()
		out = outcome{id: id, err: err, waited: time.Since(start), done: true}
	}()
	synctest.Wait()
	return func() outcome {
		synctest.Wait()
		mu.Lock()
		defer mu.Unlock()
		return out
	}
}

func newRun(id string) inboundRequest { return inboundRequest{run: id, minted: true} }

func TestRequestsWaitForThePod(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var f inboundRuns
		ctx := t.Context()
		f.setLimit(2, 10*time.Second)
		for _, id := range []string{"a", "b"} {
			if r := beginAsync(ctx, &f, newRun(id))(); !r.done || r.err != nil {
				t.Fatalf("run %s does not start: %+v", id, r)
			}
		}
		c, d := beginAsync(ctx, &f, newRun("c")), beginAsync(ctx, &f, newRun("d"))
		canceled, cancel := context.WithCancel(ctx)
		gone := beginAsync(canceled, &f, newRun("gone"))
		if c().done || d().done || gone().done {
			t.Fatal("requests over the limit do not wait")
		}
		// Requests of a run in progress do not wait for themselves.
		if r := beginAsync(ctx, &f, inboundRequest{run: "a"})(); !r.done || r.id != "a" {
			t.Errorf("a request of a run in progress waits: %+v", r)
		}
		f.done("a", false, time.Now())
		if c().done {
			t.Error("a run started although another request of run a is in progress")
		}
		cancel()
		if !gone().done || !errors.Is(gone().err, context.Canceled) {
			t.Errorf("request of a client that left = %+v", gone())
		}

		time.Sleep(3 * time.Second)
		f.done("a", false, time.Now())
		if !c().done || c().id != "c" || c().err != nil || c().waited != 3*time.Second || d().done {
			t.Errorf("after the end of a run: first request = %+v, second = %+v", c(), d())
		}
		time.Sleep(7 * time.Second)
		if !errors.Is(d().err, errBusy) || d().waited != 10*time.Second {
			t.Errorf("request after the maximum wait = %+v", d())
		}
		want := InboundStats{Runs: 2, MaxRuns: 2, Admitted: 4, Waited: 3 * time.Second, TimedOut: 1}
		if got := f.stats(); got != want {
			t.Errorf("stats() = %+v, want %+v", got, want)
		}
	})
}

func TestChangedLimitAdmitsWaitingRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var f inboundRuns
		f.setLimit(1, time.Minute)
		beginAsync(t.Context(), &f, newRun("a"))
		b, c, d := beginAsync(t.Context(), &f, newRun("b")), beginAsync(t.Context(), &f, newRun("c")), beginAsync(t.Context(), &f, newRun("d"))
		f.setLimit(2, time.Minute)
		if !b().done || c().done || d().done {
			t.Errorf("after raising the limit: %+v, %+v, %+v", b(), c(), d())
		}
		f.setLimit(0, 0)
		if !c().done || !d().done || c().err != nil || d().err != nil {
			t.Errorf("after removing the limit: %+v, %+v", c(), d())
		}
	})
}

func TestWaitingRequestsAreBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var f inboundRuns
		f.setLimit(1, 0)
		beginAsync(t.Context(), &f, newRun("a"))
		if r := beginAsync(t.Context(), &f, newRun("b"))(); !errors.Is(r.err, errBusy) || r.waited != 0 {
			t.Errorf("request that must not wait = %+v", r)
		}
		f.setLimit(1, time.Minute)
		for i := range maxWaitingRequests {
			if r := beginAsync(t.Context(), &f, newRun(strconv.Itoa(i)))(); r.done {
				t.Fatalf("request %d = %+v", i, r)
			}
		}
		if r := beginAsync(t.Context(), &f, newRun("last"))(); !errors.Is(r.err, errBusy) {
			t.Errorf("request over the bound = %+v", r)
		}
		if got := f.stats(); got.Waiting != maxWaitingRequests || got.Refused != 2 || got.TimedOut != 0 {
			t.Errorf("stats() = %+v", got)
		}
		f.setLimit(0, 0)
		synctest.Wait()
	})
}

func TestTasksKeepTheirPlace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var f inboundRuns
		now := time.Now()
		f.setLimit(1, time.Hour)
		beginAsync(t.Context(), &f, newRun("a"))
		f.openTask("a", "t1", true, now)
		f.done("a", false, now)
		b := beginAsync(t.Context(), &f, newRun("b"))
		if b().done {
			t.Fatal("a run started while the agent works on a task")
		}
		// Clients follow the task without waiting for it, also those that did not
		// start it.
		for _, req := range []inboundRequest{
			{run: "r", minted: true, task: "t1", reads: true},
			{run: "other", minted: true, task: "t1", origin: originFrom("r1", 1), reads: true},
		} {
			if r := beginAsync(t.Context(), &f, req)(); !r.done || r.err != nil {
				t.Errorf("reading the task = %+v", r)
			}
		}
		f.done("a", true, now)
		if !f.done("other", true, now) {
			t.Error("the run of a request that read a task did not end")
		}

		// The task waits for the client, so the agent is free. Continuing the task
		// takes a place again, in the run of the task.
		f.updateTask("t1", false)
		if !b().done || b().id != "b" {
			t.Fatalf("request after the task was interrupted = %+v", b())
		}
		next := beginAsync(t.Context(), &f, inboundRequest{run: "new", minted: true, task: "t1"})
		if next().done {
			t.Error("the task continues while the agent works on another run")
		}
		f.done("b", false, now)
		if !next().done || next().id != "a" {
			t.Errorf("continuing the task = %+v, want run a", next())
		}
		c := beginAsync(t.Context(), &f, newRun("c"))
		f.done("a", false, now)
		f.closeTask("t1", now)
		if !c().done {
			t.Error("the finished task keeps its place")
		}

		f.openTask("c", "t2", true, now)
		f.done("c", false, now)
		d := beginAsync(t.Context(), &f, newRun("d"))
		f.expire([]string{"c"}, now, now)
		if !d().done {
			t.Error("the abandoned task keeps its place")
		}
	})
}

func TestRequestsThatReadDoNotHideTheRun(t *testing.T) {
	var f inboundRuns
	reads := func(id string, origin *event.Origin) {
		t.Helper()
		if _, err := f.begin(t.Context(), inboundRequest{run: id, minted: true, origin: origin, reads: true}); err != nil {
			t.Fatal(err)
		}
	}
	reads("r1", nil)
	if f.single() != "r1" {
		t.Errorf("single() during one request that reads = %q", f.single())
	}
	reads("r2", nil)
	if f.single() != "" {
		t.Errorf("single() during two requests that read = %q", f.single())
	}
	begin(&f, "a", nil, nil, true)
	if f.single() != "a" {
		t.Errorf("single() = %q, want the run that the agent works on", f.single())
	}
	// The agent must not act for a client with the identity of another.
	reads("r3", originFrom("x", 1))
	if f.single() != "" {
		t.Errorf("single() during a request of another client = %q", f.single())
	}
	if f.serving() != "" {
		t.Errorf("serving() without a limit = %q", f.serving())
	}
	f.setLimit(1, 0)
	if f.serving() != "a" {
		t.Errorf("serving() = %q", f.serving())
	}
	f.done("a", false, time.Now())
	if f.serving() != "" {
		t.Errorf("serving() after the run = %q", f.serving())
	}
}

// TestLimitsCoverRunsNamedByAgent verifies that an agent whose pods work on one
// run at a time cannot extend the limits of a run by naming others.
func TestLimitsCoverRunsNamedByAgent(t *testing.T) {
	llm := fakeLLM(t)
	b := testBundle(llm.URL, "http://mcp.invalid")
	b.Agent.Spec.Limits = &kapv1alpha1.RunLimits{MaxSteps: ptr.To[int32](2)}
	b.Agent.Spec.Concurrency = &kapv1alpha1.ConcurrencySpec{MaxRunsPerPod: 1}
	p, rec := newTestProxy(t, b)
	call := func(run string) int {
		h := http.Header{"Content-Type": {"application/json"}}
		if run != "" {
			h.Set(HeaderRunID, run)
		}
		return serve(p.Handler(), http.MethodPost, "/llm/openai/chat/completions", chatBody, h).Code
	}
	var codes []int
	agent := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		for _, run := range []string{"x", "", "y"} {
			codes = append(codes, call(run))
		}
	}))
	t.Cleanup(agent.Close)
	target, _ := url.Parse(agent.URL)
	w := serve(p.Inbound(target), http.MethodGet, "/", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	if len(codes) != 3 || codes[0] != http.StatusOK || codes[1] != http.StatusOK || codes[2] == http.StatusOK {
		t.Errorf("status of the calls = %v, want the last one denied", codes)
	}
	for _, s := range rec.all() {
		if s.Kind != event.KindRunEnded {
			continue
		}
		if s.RunID != w.Header().Get(HeaderRunID) || s.RunUsage.Steps != 2 {
			t.Errorf("ended run = %s with %+v", s.RunID, s.RunUsage)
		}
	}
	// Work outside of requests is not limited by the run that ended.
	if code := call("background"); code != http.StatusOK {
		t.Errorf("status of a call after the run = %d", code)
	}

	p.Tracker().Stop("z", "test")
	if d := p.AuthorizeEgress(http.Header{HeaderRunID: {"z"}}, "pypi.org", 443); d.Source != policy.SourceLimit {
		t.Errorf("decision for a stopped run = %+v", d)
	}
}

func TestBusyPodRejectsRequests(t *testing.T) {
	b := testBundle("http://llm.invalid", "http://mcp.invalid")
	b.Agent.Spec.Concurrency = &kapv1alpha1.ConcurrencySpec{MaxRunsPerPod: 1, MaxWait: &metav1.Duration{}}
	b.Agent.Spec.A2A = &kapv1alpha1.A2ASpec{URL: "http://agent.invalid"}
	p, _ := newTestProxy(t, b)
	entered, release := make(chan struct{}), make(chan struct{})
	agent := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			close(entered)
			<-release
		}
	}))
	t.Cleanup(agent.Close)
	target, _ := url.Parse(agent.URL)
	h := p.Inbound(target)
	first := make(chan int)
	go func() { first <- serve(h, http.MethodGet, "/slow", "", nil).Code }()
	<-entered

	w := serve(h, http.MethodGet, "/", "", nil)
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("X-Kap-Error") != codeBusy ||
		w.Header().Get("Retry-After") == "" || w.Header().Get("Connection") != "close" {
		t.Errorf("response of a busy pod = %d %v %s", w.Code, w.Header(), w.Body)
	}
	if w := serve(h, http.MethodGet, "/.well-known/agent-card.json", "", nil); w.Code != http.StatusOK {
		t.Errorf("status of the agent card = %d", w.Code)
	}
	close(release)
	if code := <-first; code != http.StatusOK {
		t.Errorf("status of the first request = %d", code)
	}
	if w := serve(h, http.MethodGet, "/", "", nil); w.Code != http.StatusOK {
		t.Errorf("status after the run = %d", w.Code)
	}
}

func TestAgentActsOnlyForUsersItWorksFor(t *testing.T) {
	var f inboundRuns
	now := time.Now()
	alice := &oidc.Token{User: oidc.User{Issuer: "https://idp.invalid", Subject: "alice"}, Raw: "a", Expires: now.Add(time.Hour)}
	begin(&f, "a", nil, alice, true)
	f.openTask("a", "t1", true, now)
	f.done("a", false, now)
	if f.userToken("a") != alice {
		t.Error("the user of a task in progress is not known")
	}
	f.updateTask("t1", false)
	if f.userToken("a") != nil {
		t.Error("the agent can act for a user whose task waits for input")
	}
	if _, err := f.begin(t.Context(), inboundRequest{run: "b", minted: true, user: alice, reads: true}); err != nil {
		t.Fatal(err)
	}
	if f.userToken("b") != nil {
		t.Error("the agent can act for a user who only reads")
	}
	if u := f.user("a"); u == nil || u.Subject != "alice" {
		t.Errorf("user of the run = %+v", u)
	}
}
