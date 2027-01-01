package proxy

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/oidc"
)

const (
	// maxEndedRuns bounds the runs whose origin and user are remembered after
	// their end.
	maxEndedRuns = 10000
	// maxWaitingRequests bounds the requests that wait for the pod.
	maxWaitingRequests = 100
)

var (
	// errOtherUser reports that a request names a run of another user.
	errOtherUser = errors.New("the request names a run that belongs to another user")
	// errBusy reports that the pod works on as many runs as it may.
	errBusy = errors.New("the agent works on as many requests as it accepts at a time")
)

// inboundRuns tracks the runs that inbound requests started and that are in
// progress. A run is in progress while requests of it are served and while the
// agent has an unfinished A2A task that a request of the run created.
//
// The runs that the agent works on may be limited. Requests that would start
// another one wait, in the order of their arrival.
type inboundRuns struct {
	mu   sync.Mutex
	runs map[string]*inboundRun
	// limit is the number of runs that the agent may work on at a time, or 0 if
	// it is not limited.
	limit int
	// maxWait is how long requests wait for the agent.
	maxWait time.Duration
	waiting []*waitingRequest
	// admitted, waited, timedOut and refused count requests; see InboundStats.
	admitted, timedOut, refused int64
	waited                      time.Duration
	// tasks maps the IDs of unfinished tasks to their runs.
	tasks map[string]string
	// ended holds the origins and users of runs that ended, because an agent may
	// still make requests for them, and clients may name them again.
	ended map[string]endedRun
}

// inboundRequest is a request that starts a run or is part of one.
type inboundRequest struct {
	// run is the run that the request names, or the name of a new one if minted
	// is set.
	run    string
	minted bool
	// task is the A2A task that the request refers to. The request is part of
	// the run of the task if it names none.
	task   string
	origin *event.Origin
	user   *oidc.Token
	// reads reports that the request only reads what the agent did or can do, and
	// does not make it work on the run.
	reads bool
}

// waitingRequest is a request that waits for the agent.
type waitingRequest struct {
	inboundRequest
	since time.Time
	// settled is closed when run and err are set.
	settled chan struct{}
	run     string
	err     error
}

type inboundRun struct {
	origin *event.Origin
	// user is the token of the run's user, or nil. A run has one user.
	user *oidc.Token
	// minted reports whether the sidecar named the run, and hence knows when
	// it ends.
	minted bool
	// requests counts the requests of the run that are served, and reads those
	// that only read.
	requests, reads int
	// tasks holds the unfinished tasks of the run. They are false while they
	// wait for the client.
	tasks map[string]bool
}

type endedRun struct {
	origin *event.Origin
	user   *oidc.User
	at     time.Time
}

// identityOf returns the user of a token, or nil without one.
func identityOf(t *oidc.Token) *oidc.User {
	if t == nil {
		return nil
	}
	return &t.User
}

func (r *inboundRun) active() bool {
	if r.requests > 0 {
		return true
	}
	for _, working := range r.tasks {
		if working {
			return true
		}
	}
	return false
}

// InboundStats describes how the pod of a service agent is used.
type InboundStats struct {
	// Runs is the number of runs that the agent works on, and MaxRuns the number
	// that it may work on at a time, or 0 if that is not limited.
	Runs, MaxRuns int
	// Waiting is the number of requests that wait for the agent.
	Waiting int
	// Admitted counts the requests that the agent was given to work on, and Waited
	// is the time that they waited in total.
	Admitted int64
	Waited   time.Duration
	// TimedOut counts the requests that waited in vain, and Refused those that were
	// rejected without waiting.
	TimedOut, Refused int64
}

func (f *inboundRuns) stats() InboundStats {
	f.mu.Lock()
	defer f.mu.Unlock()
	return InboundStats{Runs: len(f.working()), MaxRuns: f.limit, Waiting: len(f.waiting),
		Admitted: f.admitted, Waited: f.waited, TimedOut: f.timedOut, Refused: f.refused}
}

// setLimit changes the number of runs that the agent may work on at a time, which
// is not limited if it is 0, and how long requests wait for it. Requests that wait
// already keep their deadline.
func (f *inboundRuns) setLimit(limit int, maxWait time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.limit, f.maxWait = limit, maxWait
	f.admitWaiting()
}

// begin adds a request to its run, which it starts if it is not in progress, and
// returns the ID of the run. If the agent works on as many runs as it may, and the
// run is not one of them, the request waits. It returns errOtherUser, errBusy, or
// the error of the context if the client does not wait any longer.
func (f *inboundRuns) begin(ctx context.Context, req inboundRequest) (string, error) {
	f.mu.Lock()
	if f.admits(&req) {
		defer f.mu.Unlock()
		return f.join(&req)
	}
	maxWait := f.maxWait
	if maxWait <= 0 || len(f.waiting) >= maxWaitingRequests {
		f.refused++
		f.mu.Unlock()
		return "", errBusy
	}
	w := &waitingRequest{inboundRequest: req, since: time.Now(), settled: make(chan struct{})}
	f.waiting = append(f.waiting, w)
	f.mu.Unlock()

	timeout := time.NewTimer(maxWait)
	defer timeout.Stop()
	var err error
	select {
	case <-w.settled:
		return w.run, w.err
	case <-timeout.C:
		err = errBusy
	case <-ctx.Done():
		err = ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if i := slices.Index(f.waiting, w); i >= 0 {
		if errors.Is(err, errBusy) {
			f.timedOut++
		}
		f.waiting = slices.Delete(f.waiting, i, i+1)
		return "", err
	}
	// The request was admitted in the meantime.
	return w.run, w.err
}

// admits reports whether a request need not wait: the agent works on its run
// already or may work on another one. Requests that only read never wait, so that
// clients can follow and cancel the work that the others wait for.
func (f *inboundRuns) admits(req *inboundRequest) bool {
	if f.limit == 0 || req.reads {
		return true
	}
	id, _ := f.resolve(req)
	if r, ok := f.runs[id]; ok && r.active() {
		return true
	}
	return len(f.working()) < f.limit
}

// admitWaiting admits the requests that need not wait any longer.
func (f *inboundRuns) admitWaiting() {
	f.waiting = slices.DeleteFunc(f.waiting, func(w *waitingRequest) bool {
		if !f.admits(&w.inboundRequest) {
			return false
		}
		f.waited += time.Since(w.since)
		w.run, w.err = f.join(&w.inboundRequest)
		close(w.settled)
		return true
	})
}

// resolve returns the run of a request, and whether the sidecar names it.
func (f *inboundRuns) resolve(req *inboundRequest) (id string, minted bool) {
	if req.minted && req.task != "" {
		if id, ok := f.taskRun(req.task, req.origin); ok {
			return id, true
		}
	}
	return req.run, req.minted
}

// join adds a request to its run. The origin of a run that is in progress, or ended
// recently, is kept. Such a run does not accept requests of another user, or
// without one if it has one: the agent would answer them with the identity of the
// run's user.
func (f *inboundRuns) join(req *inboundRequest) (string, error) {
	id, minted := f.resolve(req)
	r, ok := f.runs[id]
	if ok {
		if !identityOf(r.user).Is(identityOf(req.user)) {
			return "", errOtherUser
		}
		if req.user != nil && req.user.Expires.After(r.user.Expires) {
			r.user = req.user
		}
	} else {
		origin := req.origin
		if e, ok := f.ended[id]; ok {
			if !e.user.Is(identityOf(req.user)) {
				return "", errOtherUser
			}
			origin = e.origin
			delete(f.ended, id)
		}
		r = &inboundRun{origin: origin, user: req.user, minted: minted}
		if f.runs == nil {
			f.runs = map[string]*inboundRun{}
		}
		f.runs[id] = r
	}
	if req.reads {
		r.reads++
	} else {
		r.requests++
		f.admitted++
	}
	return id, nil
}

// done removes a request of a run, and reports whether the run ended with it.
// Runs that clients named do not end: further requests may name them.
func (f *inboundRuns) done(id string, reads bool, now time.Time) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	defer f.admitWaiting()
	r, ok := f.runs[id]
	if !ok {
		return false
	}
	if reads {
		r.reads--
	} else {
		r.requests--
	}
	return f.release(id, r, now)
}

// release forgets a run that is no longer in progress, and reports whether it
// ended.
func (f *inboundRuns) release(id string, r *inboundRun, now time.Time) bool {
	if r.requests > 0 || r.reads > 0 || len(r.tasks) > 0 {
		return false
	}
	delete(f.runs, id)
	if r.origin != nil || r.user != nil || !r.minted {
		if len(f.ended) >= maxEndedRuns {
			for k := range f.ended {
				delete(f.ended, k)
				break
			}
		}
		if f.ended == nil {
			f.ended = map[string]endedRun{}
		}
		f.ended[id] = endedRun{origin: r.origin, user: identityOf(r.user), at: now}
	}
	return r.minted
}

// taskRun returns the run of an unfinished task if the same call, or no agent
// call, started it: a run has the limits and the origin of its first request,
// which must not apply to requests with another origin.
func (f *inboundRuns) taskRun(task string, origin *event.Origin) (string, bool) {
	id, ok := f.tasks[task]
	if !ok {
		return "", false
	}
	return id, sameOrigin(f.runs[id].origin, origin)
}

func sameOrigin(a, b *event.Origin) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// openTask records that a request of a run created or continued a task that is
// not finished, and that the agent works on it unless it waits for the client.
// It returns the run that ended because the task left it, if any.
func (f *inboundRuns) openTask(run, task string, working bool, now time.Time) (ended string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	defer f.admitWaiting()
	r, ok := f.runs[run]
	if !ok {
		return ""
	}
	if previous, ok := f.tasks[task]; ok && previous != run {
		ended = f.dropTask(task, now)
	}
	if r.tasks == nil {
		r.tasks = map[string]bool{}
	}
	r.tasks[task] = working
	if f.tasks == nil {
		f.tasks = map[string]string{}
	}
	f.tasks[task] = run
	return ended
}

// updateTask records whether the agent works on an unfinished task. It returns
// the run of the task, or an empty string for unknown tasks.
func (f *inboundRuns) updateTask(task string, working bool) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	defer f.admitWaiting()
	run, ok := f.tasks[task]
	if ok {
		f.runs[run].tasks[task] = working
	}
	return run
}

// closeTask records that a task is finished. It returns the run that ended
// with it, if any.
func (f *inboundRuns) closeTask(task string, now time.Time) (ended string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	defer f.admitWaiting()
	return f.dropTask(task, now)
}

func (f *inboundRuns) dropTask(task string, now time.Time) string {
	id, ok := f.tasks[task]
	if !ok {
		return ""
	}
	delete(f.tasks, task)
	r := f.runs[id]
	delete(r.tasks, task)
	if f.release(id, r, now) {
		return id
	}
	return ""
}

// expire forgets the tasks of a run that has been inactive, and runs that ended
// before cutoff.
func (f *inboundRuns) expire(runs []string, now, cutoff time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	defer f.admitWaiting()
	for _, id := range runs {
		r, ok := f.runs[id]
		if !ok {
			continue
		}
		for task := range r.tasks {
			delete(f.tasks, task)
		}
		r.tasks = nil
		f.release(id, r, now)
	}
	for id, e := range f.ended {
		if e.at.Before(cutoff) {
			delete(f.ended, id)
		}
	}
}

// working returns the runs that the agent works on.
func (f *inboundRuns) working() []string {
	var ids []string
	for id, r := range f.runs {
		if r.active() {
			ids = append(ids, id)
		}
	}
	return ids
}

// single returns the run on whose behalf the agent makes a request that names
// none, or an empty string if it may be one of several. That is the run that the
// agent works on, unless the agent also serves a request that reads on behalf of
// another user or agent.
func (f *inboundRuns) single() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	working := f.working()
	if len(working) > 1 {
		return ""
	}
	var found string
	if len(working) == 1 {
		found = working[0]
	}
	for id, r := range f.runs {
		switch {
		case r.reads == 0 || id == found:
		case found == "":
			found = id
		case len(working) == 0, !f.runs[found].sameClient(r):
			return ""
		}
	}
	return found
}

// serving returns the run that the agent works on if it may only work on one, and
// an empty string otherwise.
func (f *inboundRuns) serving() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.limit != 1 {
		return ""
	}
	if working := f.working(); len(working) == 1 {
		return working[0]
	}
	return ""
}

// sameClient reports whether two runs have the same origin and user.
func (r *inboundRun) sameClient(o *inboundRun) bool {
	return sameOrigin(r.origin, o.origin) && identityOf(r.user).Is(identityOf(o.user))
}

// origin returns the origin of a run, which is nil if no agent call started it,
// and whether an inbound request is known to have started the run.
func (f *inboundRuns) origin(id string) (*event.Origin, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r, ok := f.runs[id]; ok {
		return r.origin, true
	}
	e := f.ended[id]
	return e.origin, e.origin != nil
}

// user returns the user of a run that is in progress or ended recently, or nil.
func (f *inboundRuns) user(id string) *oidc.User {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r, ok := f.runs[id]; ok {
		return identityOf(r.user)
	}
	return f.ended[id].user
}

// userToken returns the token of the user of a run that the agent works on, or nil.
// The agent does not act for users who only read or whose tasks wait for them.
func (f *inboundRuns) userToken(id string) *oidc.Token {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r, ok := f.runs[id]; ok && r.active() {
		return r.user
	}
	return nil
}

// deepest returns the origin with the longest chain of calls among the runs that
// the agent works on, or nil.
func (f *inboundRuns) deepest() *event.Origin {
	f.mu.Lock()
	defer f.mu.Unlock()
	var deepest *event.Origin
	for _, r := range f.runs {
		if r.origin != nil && (r.active() || r.reads > 0) && (deepest == nil || r.origin.Depth > deepest.Depth) {
			deepest = r.origin
		}
	}
	return deepest
}
