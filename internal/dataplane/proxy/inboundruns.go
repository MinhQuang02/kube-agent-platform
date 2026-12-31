package proxy

import (
	"sync"
	"time"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/oidc"
)

// maxEndedRuns bounds the runs whose origin and user are remembered after their
// end.
const maxEndedRuns = 10000

// inboundRuns tracks the runs that inbound requests started and that are in
// progress. A run is in progress while requests of it are served and while the
// agent has an unfinished A2A task that a request of the run created.
type inboundRuns struct {
	mu   sync.Mutex
	runs map[string]*inboundRun
	// tasks maps the IDs of unfinished tasks to their runs.
	tasks map[string]string
	// ended holds the origins and users of runs that ended, because an agent may
	// still make requests for them, and clients may name them again.
	ended map[string]endedRun
}

type inboundRun struct {
	origin *event.Origin
	// user is the token of the run's user, or nil. A run has one user.
	user *oidc.Token
	// minted reports whether the sidecar named the run, and hence knows when
	// it ends.
	minted   bool
	requests int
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

// begin adds a request of a run, and reports whether the run may continue with
// it. The origin of a run that is in progress, or ended recently, is kept. Such a
// run does not accept requests of another user, or without one if it has one:
// the agent would answer them with the identity of the run's user.
func (f *inboundRuns) begin(id string, origin *event.Origin, user *oidc.Token, minted bool) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.runs[id]
	if ok {
		if !identityOf(r.user).Is(identityOf(user)) {
			return false
		}
		if user != nil && user.Expires.After(r.user.Expires) {
			r.user = user
		}
	} else {
		if e, ok := f.ended[id]; ok {
			if !e.user.Is(identityOf(user)) {
				return false
			}
			origin = e.origin
			delete(f.ended, id)
		}
		r = &inboundRun{origin: origin, user: user, minted: minted}
		if f.runs == nil {
			f.runs = map[string]*inboundRun{}
		}
		f.runs[id] = r
	}
	r.requests++
	return true
}

// done removes a request of a run, and reports whether the run ended with it.
// Runs that clients named do not end: further requests may name them.
func (f *inboundRuns) done(id string, now time.Time) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.runs[id]
	if !ok {
		return false
	}
	r.requests--
	return f.release(id, r, now)
}

// release forgets a run that is no longer in progress, and reports whether it
// ended.
func (f *inboundRuns) release(id string, r *inboundRun, now time.Time) bool {
	if r.requests > 0 || len(r.tasks) > 0 {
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
	f.mu.Lock()
	defer f.mu.Unlock()
	id, ok := f.tasks[task]
	if !ok {
		return "", false
	}
	have := f.runs[id].origin
	if have == nil || origin == nil {
		return id, have == origin
	}
	return id, *have == *origin
}

// openTask records that a request of a run created or continued a task that is
// not finished, and that the agent works on it unless it waits for the client.
// It returns the run that ended because the task left it, if any.
func (f *inboundRuns) openTask(run, task string, working bool, now time.Time) (ended string) {
	f.mu.Lock()
	defer f.mu.Unlock()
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

// single returns the run on whose behalf the agent works if it is the only one,
// and an empty string otherwise.
func (f *inboundRuns) single() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	found := ""
	for id, r := range f.runs {
		if !r.active() {
			continue
		}
		if found != "" {
			return ""
		}
		found = id
	}
	return found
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

// userToken returns the token of the user of a run that is in progress, or nil.
func (f *inboundRuns) userToken(id string) *oidc.Token {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r, ok := f.runs[id]; ok {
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
		if r.origin != nil && r.active() && (deepest == nil || r.origin.Depth > deepest.Depth) {
			deepest = r.origin
		}
	}
	return deepest
}
