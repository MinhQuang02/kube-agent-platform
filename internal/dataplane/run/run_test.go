package run

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/money"
)

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time          { return c.t }
func (c *fakeClock) advance(d time.Duration) { c.t = c.t.Add(d) }

func newTracker(l Limits) (*Tracker, *fakeClock) {
	clock := &fakeClock{t: time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)}
	tr := NewTracker(l)
	tr.now = clock.now
	return tr, clock
}

func wantLimit(t *testing.T, err error, limit Limit) {
	t.Helper()
	var le *LimitError
	if !errors.As(err, &le) || le.Limit != limit {
		t.Fatalf("error = %v, want limit %s", err, limit)
	}
	if !IsRejection(err) {
		t.Fatal("limit error is not a rejection")
	}
}

func TestLimitsFrom(t *testing.T) {
	l, err := LimitsFrom(&kapv1alpha1.RunLimits{
		MaxSteps:      ptr.To[int32](10),
		MaxToolCalls:  ptr.To[int32](5),
		MaxTokens:     ptr.To[int64](1000),
		MaxCost:       ptr.To(kapv1alpha1.Money("1.50")),
		MaxDuration:   &metav1.Duration{Duration: time.Minute},
		LoopDetection: &kapv1alpha1.LoopDetection{MaxIdenticalToolCalls: 3},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := Limits{MaxSteps: 10, MaxToolCalls: 5, MaxTokens: 1000, MaxCost: money.MustParse("1.50"), MaxDuration: time.Minute, MaxIdenticalToolCalls: 3, MaxDelegationDepth: 8}
	if l != want {
		t.Errorf("LimitsFrom() = %+v, want %+v", l, want)
	}
	if l, err := LimitsFrom(nil); err != nil || l != (Limits{MaxDelegationDepth: 8}) {
		t.Errorf("LimitsFrom(nil) = %+v, %v", l, err)
	}
	if _, err := LimitsFrom(&kapv1alpha1.RunLimits{MaxCost: ptr.To(kapv1alpha1.Money("x"))}); err == nil {
		t.Error("invalid cost accepted")
	}
}

func TestStepLimit(t *testing.T) {
	tr, _ := newTracker(Limits{MaxSteps: 3})
	r := tr.Run("r1")
	for i := range 2 {
		if err := tr.AdmitModelCall(r); err != nil {
			t.Fatalf("model call %d: %v", i, err)
		}
	}
	if err := tr.AdmitToolCall(r, "jira", "search", nil); err != nil {
		t.Fatal(err)
	}
	wantLimit(t, tr.AdmitModelCall(r), LimitSteps)
	if u := tr.Usage(r); u.Steps != 3 || u.ToolCalls != 1 {
		t.Errorf("usage = %+v", u)
	}
	// Other runs are not affected.
	if err := tr.AdmitModelCall(tr.Run("r2")); err != nil {
		t.Errorf("other run rejected: %v", err)
	}
}

func TestToolCallLimit(t *testing.T) {
	tr, _ := newTracker(Limits{MaxToolCalls: 2})
	r := tr.Run("r")
	for i := range 2 {
		if err := tr.AdmitToolCall(r, "s", "t", map[string]any{"i": i}); err != nil {
			t.Fatal(err)
		}
	}
	wantLimit(t, tr.AdmitToolCall(r, "s", "t", map[string]any{"i": 3}), LimitToolCalls)
	if err := tr.AdmitModelCall(r); err != nil {
		t.Errorf("model call rejected by tool call limit: %v", err)
	}
}

func TestTokenAndCostLimits(t *testing.T) {
	tr, _ := newTracker(Limits{MaxTokens: 100})
	r := tr.Run("r")
	if err := tr.AdmitModelCall(r); err != nil {
		t.Fatal(err)
	}
	tr.RecordUsage(r, 150, 0)
	wantLimit(t, tr.AdmitModelCall(r), LimitTokens)

	tr, _ = newTracker(Limits{MaxCost: money.MustParse("0.10")})
	r = tr.Run("r")
	tr.RecordUsage(r, 10, money.MustParse("0.06"))
	if err := tr.AdmitModelCall(r); err != nil {
		t.Fatalf("rejected below cost limit: %v", err)
	}
	tr.RecordUsage(r, 10, money.MustParse("0.05"))
	wantLimit(t, tr.AdmitModelCall(r), LimitCost)
	if snap := tr.Snapshot(r); snap.Cost != money.MustParse("0.11") || snap.Tokens != 20 || snap.Steps != 1 {
		t.Errorf("snapshot = %+v", snap)
	}
}

func TestDurationLimit(t *testing.T) {
	tr, clock := newTracker(Limits{MaxDuration: time.Minute})
	r := tr.Run("r")
	clock.advance(59 * time.Second)
	if err := tr.AdmitModelCall(r); err != nil {
		t.Fatal(err)
	}
	if snap := tr.Snapshot(r); snap.Elapsed != 59*time.Second {
		t.Errorf("elapsed = %s", snap.Elapsed)
	}
	clock.advance(time.Second)
	wantLimit(t, tr.AdmitModelCall(r), LimitDuration)
}

func TestLoopDetection(t *testing.T) {
	tr, _ := newTracker(Limits{MaxIdenticalToolCalls: 2})
	r := tr.Run("r")
	args := map[string]any{"query": "status", "page": 1}
	for range 2 {
		if err := tr.AdmitToolCall(r, "tickets", "search", args); err != nil {
			t.Fatal(err)
		}
	}
	// Same arguments in a different map instance and key order.
	wantLimit(t, tr.AdmitToolCall(r, "tickets", "search", map[string]any{"page": 1, "query": "status"}), LimitIdenticalToolCalls)
	if err := tr.AdmitToolCall(r, "tickets", "search", map[string]any{"query": "status", "page": 2}); err != nil {
		t.Errorf("different arguments rejected: %v", err)
	}
	if err := tr.AdmitToolCall(r, "tickets", "get", args); err != nil {
		t.Errorf("different tool rejected: %v", err)
	}
}

func TestStop(t *testing.T) {
	tr, _ := newTracker(Limits{})
	r := tr.Run("r")
	if !tr.Stop("r", "runaway loop") {
		t.Fatal("Stop() = false for an active run")
	}
	if tr.Stop("r", "again") {
		t.Error("Stop() = true for a stopped run")
	}
	err := tr.AdmitModelCall(r)
	var se *StoppedError
	if !errors.As(err, &se) || se.Reason != "runaway loop" || !IsRejection(err) {
		t.Fatalf("error = %v", err)
	}
	// Stopping an unknown run rejects its future requests.
	tr.Stop("future", "")
	if err := tr.AdmitToolCall(tr.Run("future"), "s", "t", nil); !errors.As(err, &se) || se.Reason != "stopped by request" {
		t.Errorf("error = %v", err)
	}
}

func TestEndAndExpire(t *testing.T) {
	tr, clock := newTracker(Limits{})
	r := tr.Run("done")
	_ = tr.AdmitModelCall(r)
	tr.RecordUsage(r, 42, 7)
	if u, ok := tr.End("done"); !ok || u.Tokens != 42 || u.Steps != 1 || u.Cost != 7 {
		t.Errorf("End() = %+v, %v", u, ok)
	}
	if _, ok := tr.End("done"); ok {
		t.Error("End() succeeded twice")
	}

	tr.Run("idle")
	clock.advance(10 * time.Minute)
	active := tr.Run("active")
	_ = tr.AdmitModelCall(active)
	expired := tr.Expire(5 * time.Minute)
	if _, ok := expired["idle"]; len(expired) != 1 || !ok || tr.Len() != 1 {
		t.Errorf("Expire() = %v, %d runs left", expired, tr.Len())
	}

	tr.Run("other")
	ended := tr.EndAll()
	if len(ended) != 2 || ended["active"].Steps != 1 || tr.Len() != 0 {
		t.Errorf("EndAll() = %v, %d runs left", ended, tr.Len())
	}
}

func TestStopReason(t *testing.T) {
	tr, _ := newTracker(Limits{})
	r := tr.Run("r")
	if got := tr.StopReason(r); got != "" {
		t.Errorf("StopReason() = %q before stop", got)
	}
	tr.Stop("r", "operator request")
	if got := tr.StopReason(r); got != "operator request" {
		t.Errorf("StopReason() = %q", got)
	}
}

func TestSetLimits(t *testing.T) {
	tr, _ := newTracker(Limits{})
	r := tr.Run("r")
	_ = tr.AdmitModelCall(r)
	tr.SetLimits(Limits{MaxSteps: 1})
	wantLimit(t, tr.AdmitModelCall(r), LimitSteps)
}

func TestConcurrentAdmission(t *testing.T) {
	tr := NewTracker(Limits{MaxSteps: 50})
	r := tr.Run("r")
	var wg sync.WaitGroup
	var mu sync.Mutex
	admitted := 0
	for range 200 {
		wg.Go(func() {
			if tr.AdmitModelCall(r) == nil {
				mu.Lock()
				admitted++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if admitted != 50 {
		t.Errorf("admitted %d concurrent steps, want exactly 50", admitted)
	}
}

func TestObserveCountsRequests(t *testing.T) {
	tr := NewTracker(Limits{})
	tr.Observe("r1")
	tr.Observe("r1")
	u, ok := tr.End("r1")
	if !ok || u.Requests != 2 || u.Steps != 0 {
		t.Errorf("usage = %+v, %v", u, ok)
	}
}

func TestAdmitAgentCall(t *testing.T) {
	tr := NewTracker(Limits{MaxSteps: 4, MaxIdenticalToolCalls: 2, MaxDelegationDepth: 3})
	r := tr.Run("r")
	message := func(text string) map[string]any { return map[string]any{"parts": []any{map[string]any{"text": text}}} }
	for range 2 {
		if err := tr.AdmitAgentCall(r, "team-b/researcher", message("hi"), 3); err != nil {
			t.Fatal(err)
		}
	}
	wantLimit(t, tr.AdmitAgentCall(r, "team-b/researcher", message("hi"), 3), LimitIdenticalToolCalls)
	wantLimit(t, tr.AdmitAgentCall(r, "team-b/researcher", message("ho"), 4), LimitDelegationDepth)
	if err := tr.AdmitAgentCall(r, "team-b/writer", message("hi"), 1); err != nil {
		t.Fatal(err)
	}
	if err := tr.AdmitAgentCall(r, "team-b/researcher", message("ho"), 1); err != nil {
		t.Fatal(err)
	}
	wantLimit(t, tr.AdmitAgentCall(r, "team-b/researcher", message("again"), 1), LimitSteps)
	if u := tr.Usage(r); u.Steps != 4 || u.ToolCalls != 0 || u.Kept {
		t.Errorf("usage = %+v", u)
	}
	tr.Keep("r")
	if u, ok := tr.End("r"); !ok || !u.Kept {
		t.Errorf("usage of a kept run = %+v", u)
	}
}

func TestRunsWithRequestsInProgressDoNotExpire(t *testing.T) {
	tr, clock := newTracker(Limits{MaxSteps: 1})
	r, done := tr.Begin("held")
	if err := tr.AdmitModelCall(r); err != nil {
		t.Fatal(err)
	}
	clock.advance(time.Hour)
	if expired := tr.Expire(15 * time.Minute); len(expired) != 0 {
		t.Fatalf("a run with a request in progress expired: %v", expired)
	}
	wantLimit(t, tr.AdmitModelCall(tr.Run("held")), LimitSteps)

	// The idle period starts when the request completes.
	done()
	done()
	clock.advance(10 * time.Minute)
	if expired := tr.Expire(15 * time.Minute); len(expired) != 0 {
		t.Fatalf("the run expired %v after its last request", 10*time.Minute)
	}
	clock.advance(10 * time.Minute)
	if expired := tr.Expire(15 * time.Minute); len(expired) != 1 {
		t.Fatalf("Expire() = %v, want the idle run", expired)
	}
}

func TestRootRunBoundsAllRuns(t *testing.T) {
	args := map[string]any{"q": "x"}
	tr, clock := newTracker(Limits{MaxToolCalls: 3, MaxCost: money.MustParse("1"), MaxIdenticalToolCalls: 2, MaxDuration: time.Hour})
	tr.SetRoot("pod")
	for i, id := range []string{"a", "b"} {
		if err := tr.AdmitToolCall(tr.Run(id), "s", "t", args); err != nil {
			t.Fatalf("call %d: %v", i+1, err)
		}
	}
	wantLimit(t, tr.AdmitToolCall(tr.Run("c"), "s", "t", args), LimitIdenticalToolCalls)
	if err := tr.AdmitToolCall(tr.Run("c"), "s", "other", nil); err != nil {
		t.Fatal(err)
	}
	wantLimit(t, tr.AdmitToolCall(tr.Run("d"), "s", "t", nil), LimitToolCalls)
	if s := tr.Snapshot(tr.Run("d")); s.ID != "d" || s.ToolCalls != 3 || s.Steps != 3 {
		t.Errorf("Snapshot() = %+v, want the totals of the root run", s)
	}
	if u := tr.Usage(tr.Run("a")); u.ToolCalls != 1 || u.Steps != 1 {
		t.Errorf("usage of one run = %+v", u)
	}

	tr.RecordUsage(tr.Run("e"), 10, money.MustParse("1"))
	wantLimit(t, tr.AdmitModelCall(tr.Run("f")), LimitCost)

	// The totals outlive an idle period, and the runs that made them.
	clock.advance(30 * time.Minute)
	if expired := tr.Expire(15 * time.Minute); len(expired) != 6 || tr.Len() != 1 {
		t.Errorf("Expire() = %v, %d runs left; want only the root run left", expired, tr.Len())
	}
	wantLimit(t, tr.AdmitModelCall(tr.Run("g")), LimitCost)
	clock.advance(30 * time.Minute)
	wantLimit(t, tr.AdmitModelCall(tr.Run("h")), LimitDuration)

	// Stopping the root run stops the runs that are part of it.
	tr.Stop("pod", "incident")
	if reason := tr.StopReason(tr.Run("i")); reason != "incident" {
		t.Errorf("StopReason() = %q", reason)
	}
	var se *StoppedError
	if err := tr.AdmitModelCall(tr.Run("i")); !errors.As(err, &se) || se.RunID != "pod" {
		t.Errorf("error = %v", err)
	}

	// Without a root run, runs have limits of their own.
	tr.SetRoot("")
	if err := tr.AdmitModelCall(tr.Run("j")); err != nil {
		t.Error(err)
	}
}

func TestServedRunBoundsAllRuns(t *testing.T) {
	serving := ""
	tr, _ := newTracker(Limits{MaxSteps: 2, MaxTokens: 100})
	tr.SetServing(func() string { return serving })
	for _, id := range []string{"a", "b", "c"} {
		if err := tr.AdmitModelCall(tr.Run(id)); err != nil {
			t.Fatalf("a run outside of requests: %v", err)
		}
	}

	serving = "served"
	late := tr.Run("late")
	if err := tr.AdmitModelCall(late); err != nil {
		t.Fatal(err)
	}
	if err := tr.AdmitModelCall(tr.Run("served")); err != nil {
		t.Fatal(err)
	}
	wantLimit(t, tr.AdmitModelCall(tr.Run("d")), LimitSteps)
	if s := tr.Snapshot(tr.Run("d")); s.Steps != 2 {
		t.Errorf("Snapshot() = %+v, want the totals of the served run", s)
	}

	// Usage counts toward the run during which the call was admitted.
	served := tr.Run("served")
	serving = "next"
	tr.RecordUsage(late, 100, 0)
	if u := tr.Usage(served); u.Tokens != 100 {
		t.Errorf("usage of the served run = %+v", u)
	}
	if u := tr.Usage(tr.Run("next")); u.Tokens != 0 || u.Steps != 0 {
		t.Errorf("usage of the next run = %+v", u)
	}

	tr.Stop("next", "test")
	if tr.StopReason(tr.Run("e")) == "" {
		t.Error("requests continue after the served run was stopped")
	}
	// The pod's own run takes precedence.
	tr.SetRoot("pod")
	if err := tr.AdmitModelCall(tr.Run("e")); err != nil {
		t.Error(err)
	}
}

// TestServedRunChangesDuringAdmission admits requests of two runs while each
// becomes the run that the other is part of.
func TestServedRunChangesDuringAdmission(t *testing.T) {
	var turn atomic.Int64
	tr, _ := newTracker(Limits{})
	tr.SetServing(func() string { return []string{"a", "b"}[turn.Add(1)%2] })
	var wg sync.WaitGroup
	for _, id := range []string{"a", "b", "a", "b"} {
		wg.Go(func() {
			for range 2000 {
				if err := tr.AdmitModelCall(tr.Run(id)); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
}

func TestRestartRoot(t *testing.T) {
	tr, clock := newTracker(Limits{MaxDuration: time.Minute})
	tr.RestartRoot() // There is no root run.
	tr.SetRoot("pod")
	tr.RestartRoot() // It made no request yet.
	r := tr.Run("pod")
	if err := tr.AdmitToolCall(r, "server", "list", nil); err != nil {
		t.Fatal(err)
	}
	clock.advance(time.Hour)
	if err := tr.AdmitToolCall(r, "server", "get", nil); err == nil {
		t.Fatal("the run outlived its maximum duration")
	}
	tr.RestartRoot()
	if err := tr.AdmitToolCall(r, "server", "get", nil); err != nil {
		t.Errorf("after the restart: %v", err)
	}
	if u := tr.Usage(r); u.ToolCalls != 2 || !u.Started.Equal(clock.now()) {
		t.Errorf("usage = %+v", u)
	}
	clock.advance(time.Minute)
	if err := tr.AdmitToolCall(r, "server", "search", nil); err == nil {
		t.Error("the restarted run has no maximum duration")
	}
}
