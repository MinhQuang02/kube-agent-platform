package nodeagent

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"golang.org/x/time/rate"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

// Defaults of Options.
const (
	DefaultEventsPerPod   = 50
	DefaultBurstPerPod    = 500
	DefaultBatchSize      = 500
	DefaultFlushInterval  = time.Second
	DefaultQueueSize      = 10000
	DefaultMaxRetryPeriod = 30 * time.Second
)

// Drop reasons of the dropped events metric.
const (
	dropRateLimited = "rate_limited"
	dropQueueFull   = "queue_full"
	dropRejected    = "rejected"
	dropMalformed   = "malformed"
	dropTooLong     = "too_long"
)

// Sender delivers batches of runtime events.
type Sender interface {
	Send(ctx context.Context, events []event.RuntimeEvent) error
}

// Options configure an Agent.
type Options struct {
	Follower *Follower
	Parser   *Parser
	Sender   Sender
	// EventsPerPod and BurstPerPod limit the rate of events reported for a
	// pod; events beyond the limit are dropped.
	EventsPerPod float64
	BurstPerPod  int
	// BatchSize and FlushInterval bound how many events are sent at once and
	// how long an event waits for its batch.
	BatchSize     int
	FlushInterval time.Duration
	// QueueSize is how many events wait for delivery; events are dropped
	// while the queue is full, such as while the server is unavailable.
	QueueSize int
	// Metrics registers the agent's metrics if set.
	Metrics prometheus.Registerer
	Logger  *slog.Logger
}

// Agent reports the runtime events of governed pods on its node.
type Agent struct {
	o Options

	limitersMu sync.Mutex
	limiters   map[string]*podLimiter
	retryBase  time.Duration

	read    prometheus.Counter
	sent    prometheus.Counter
	dropped *prometheus.CounterVec
	failed  prometheus.Counter
}

type podLimiter struct {
	limiter *rate.Limiter
	used    time.Time
}

// New creates an agent.
func New(o Options) *Agent {
	if o.EventsPerPod <= 0 {
		o.EventsPerPod = DefaultEventsPerPod
	}
	if o.BurstPerPod <= 0 {
		o.BurstPerPod = DefaultBurstPerPod
	}
	if o.BatchSize <= 0 {
		o.BatchSize = DefaultBatchSize
	}
	if o.FlushInterval <= 0 {
		o.FlushInterval = DefaultFlushInterval
	}
	if o.QueueSize <= 0 {
		o.QueueSize = DefaultQueueSize
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	a := &Agent{
		o:         o,
		limiters:  map[string]*podLimiter{},
		retryBase: time.Second,
		read: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "kap_node_agent_events_read_total",
			Help: "Runtime events of governed pods read from the Tetragon export.",
		}),
		sent: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "kap_node_agent_events_sent_total",
			Help: "Runtime events delivered to the server.",
		}),
		dropped: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kap_node_agent_events_dropped_total",
			Help: "Runtime events or export lines dropped, by reason.",
		}, []string{"reason"}),
		failed: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "kap_node_agent_send_failures_total",
			Help: "Failed attempts to deliver a batch of runtime events.",
		}),
	}
	if o.Metrics != nil {
		o.Metrics.MustRegister(a.read, a.sent, a.dropped, a.failed)
	}
	return a
}

// Run reads, filters and reports events until ctx is done.
func (a *Agent) Run(ctx context.Context) error {
	queue := make(chan event.RuntimeEvent, a.o.QueueSize)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	wg.Go(func() { a.deliver(ctx, queue) })
	wg.Go(func() { a.expireLimiters(ctx) })

	follower := *a.o.Follower
	follower.Skipped = func() { a.dropped.WithLabelValues(dropTooLong).Inc() }
	err := follower.Run(ctx, func(line []byte) {
		ev, ok, err := a.o.Parser.Parse(line)
		if err != nil {
			a.dropped.WithLabelValues(dropMalformed).Inc()
			a.o.Logger.Debug("skipping malformed event", "error", err)
			return
		}
		if !ok {
			return
		}
		a.read.Inc()
		if !a.allow(ev.Namespace+"/"+ev.Pod, time.Now()) {
			a.dropped.WithLabelValues(dropRateLimited).Inc()
			return
		}
		select {
		case queue <- ev:
		default:
			a.dropped.WithLabelValues(dropQueueFull).Inc()
		}
	})
	cancel()
	wg.Wait()
	return err
}

func (a *Agent) allow(pod string, now time.Time) bool {
	a.limitersMu.Lock()
	defer a.limitersMu.Unlock()
	l, ok := a.limiters[pod]
	if !ok {
		l = &podLimiter{limiter: rate.NewLimiter(rate.Limit(a.o.EventsPerPod), a.o.BurstPerPod)}
		a.limiters[pod] = l
	}
	l.used = now
	return l.limiter.AllowN(now, 1)
}

// expireLimiters forgets the limiters of pods without recent events.
func (a *Agent) expireLimiters(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			a.limitersMu.Lock()
			for pod, l := range a.limiters {
				if now.Sub(l.used) > 5*time.Minute {
					delete(a.limiters, pod)
				}
			}
			a.limitersMu.Unlock()
		}
	}
}

// deliver sends the queued events in batches.
func (a *Agent) deliver(ctx context.Context, queue <-chan event.RuntimeEvent) {
	batch := make([]event.RuntimeEvent, 0, a.o.BatchSize)
	t := time.NewTimer(a.o.FlushInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-queue:
			batch = append(batch, ev)
			if len(batch) < a.o.BatchSize {
				continue
			}
		case <-t.C:
		}
		if len(batch) > 0 {
			a.send(ctx, batch)
			batch = batch[:0]
		}
		t.Reset(a.o.FlushInterval)
	}
}

// send delivers a batch, retrying with backoff while the server is
// unavailable. Events queue up meanwhile and are dropped once the queue is
// full.
func (a *Agent) send(ctx context.Context, batch []event.RuntimeEvent) {
	backoff := a.retryBase
	for {
		err := a.o.Sender.Send(ctx, batch)
		if err == nil {
			a.sent.Add(float64(len(batch)))
			return
		}
		if ctx.Err() != nil {
			return
		}
		a.failed.Inc()
		var rejected *RejectedError
		if errors.As(err, &rejected) {
			a.dropped.WithLabelValues(dropRejected).Add(float64(len(batch)))
			a.o.Logger.Error("the server rejected runtime events", "events", len(batch), "error", err)
			return
		}
		a.o.Logger.Warn("delivering runtime events failed", "events", len(batch), "retryIn", backoff.String(), "error", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, DefaultMaxRetryPeriod)
	}
}
