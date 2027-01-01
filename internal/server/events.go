package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"golang.org/x/sync/semaphore"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

// EventsPath is the path of the step event endpoint.
const EventsPath = "/v1/sidecar/events"

const (
	maxEventsPerRequest = 1000
	maxEventsBody       = 8 << 20
	// maxEventsInFlight bounds the size of the batches that are read and recorded at
	// the same time, and with it the memory of the server when many sidecars send
	// what they buffered during an outage.
	maxEventsInFlight = 32 << 20
	// maxEventsWait is how long a batch waits for its turn, and how long the server
	// waits for its body.
	maxEventsWait = 10 * time.Second
)

// Recorder receives step events accepted from sidecars.
type Recorder interface {
	Record(ctx context.Context, steps []event.Step) error
}

// Recorders sends events to several recorders in order and stops at the
// first error. A failed batch is retried by the sidecar, so recorders that
// are not idempotent, such as metrics, belong after those that can fail, such
// as the database.
type Recorders []Recorder

// Record implements Recorder.
func (rs Recorders) Record(ctx context.Context, steps []event.Step) error {
	for _, r := range rs {
		if err := r.Record(ctx, steps); err != nil {
			return err
		}
	}
	return nil
}

// EventsHandler accepts batches of step events from sidecars. The agent, its
// revision, the namespace and the pod of every event are set from the caller's verified
// identity, so a sidecar can only report events of its own agent.
type EventsHandler struct {
	Auth     Authenticator
	Pods     *PodVerifier
	Recorder Recorder
	Logger   *slog.Logger

	once     sync.Once
	inFlight *semaphore.Weighted
}

// admit waits until the server has room for the batch of a request and returns its
// size. It writes the response if the request cannot be served.
func (h *EventsHandler) admit(w http.ResponseWriter, r *http.Request) (int64, bool) {
	h.once.Do(func() { h.inFlight = semaphore.NewWeighted(maxEventsInFlight) })
	size := r.ContentLength
	if size < 0 {
		size = maxEventsBody
	}
	if size > maxEventsBody {
		http.Error(w, fmt.Sprintf("event batches are limited to %d bytes", maxEventsBody), http.StatusRequestEntityTooLarge)
		return 0, false
	}
	ctx, cancel := context.WithTimeout(r.Context(), maxEventsWait)
	defer cancel()
	if err := h.inFlight.Acquire(ctx, size); err != nil {
		http.Error(w, "the server is recording other events", http.StatusServiceUnavailable)
		return 0, false
	}
	return size, true
}

func (h *EventsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	log := h.Logger
	if log == nil {
		log = slog.Default()
	}
	caller, agent, ok := identify(w, r, h.Auth, h.Pods, log)
	if !ok {
		return
	}
	size, ok := h.admit(w, r)
	if !ok {
		return
	}
	defer h.inFlight.Release(size)
	// A sidecar that sends slowly must not keep others from recording.
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(maxEventsWait))
	body, err := io.ReadAll(io.LimitReader(r.Body, maxEventsBody+1))
	if err != nil {
		http.Error(w, "reading events failed", http.StatusBadRequest)
		return
	}
	if len(body) > maxEventsBody {
		http.Error(w, fmt.Sprintf("event batches are limited to %d bytes", maxEventsBody), http.StatusRequestEntityTooLarge)
		return
	}
	var steps []event.Step
	if err := json.Unmarshal(body, &steps); err != nil {
		http.Error(w, "invalid event batch: "+err.Error(), http.StatusBadRequest)
		return
	}
	if len(steps) > maxEventsPerRequest {
		http.Error(w, fmt.Sprintf("event batches are limited to %d events", maxEventsPerRequest), http.StatusRequestEntityTooLarge)
		return
	}
	accepted := steps[:0]
	for i := range steps {
		s := &steps[i]
		switch s.Kind {
		case event.KindModelCall, event.KindToolCall, event.KindAgentCall, event.KindEgress, event.KindRunEnded:
		default:
			continue
		}
		s.Namespace, s.Agent, s.Pod, s.Revision = caller.Namespace, agent, caller.PodName, caller.Revision
		accepted = append(accepted, *s)
	}
	if err := h.Recorder.Record(r.Context(), accepted); err != nil {
		log.Error("recording events failed", "namespace", caller.Namespace, "agent", agent, "error", err)
		http.Error(w, "the events could not be recorded", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]int{"accepted": len(accepted)})
}
