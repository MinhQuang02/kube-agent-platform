package traces

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

// NewOTLPExporter returns an OTLP span exporter configured by the standard
// OpenTelemetry environment variables, such as OTEL_EXPORTER_OTLP_ENDPOINT,
// OTEL_EXPORTER_OTLP_HEADERS and OTEL_EXPORTER_OTLP_PROTOCOL, or nil if no
// endpoint is configured or OTEL_TRACES_EXPORTER is none.
func NewOTLPExporter(ctx context.Context) (sdktrace.SpanExporter, error) {
	if os.Getenv("OTEL_TRACES_EXPORTER") == "none" ||
		(os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") == "" && os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") == "") {
		return nil, nil
	}
	protocol := os.Getenv("OTEL_EXPORTER_OTLP_TRACES_PROTOCOL")
	if protocol == "" {
		protocol = os.Getenv("OTEL_EXPORTER_OTLP_PROTOCOL")
	}
	switch protocol {
	case "", "http/protobuf":
		return otlptracehttp.New(ctx)
	case "grpc":
		return otlptracegrpc.New(ctx)
	}
	return nil, fmt.Errorf("unsupported OTLP protocol %q: use http/protobuf or grpc", protocol)
}

// Options configure an Exporter.
type Options struct {
	Logger *slog.Logger
	// Metrics registers the exporter's metrics if set.
	Metrics prometheus.Registerer
	// BatchSize is the maximum number of spans per export, 512 by default.
	BatchSize int
	// Interval is the longest time spans wait before they are exported, two
	// seconds by default.
	Interval time.Duration
	// QueueSize bounds the spans waiting for export; spans beyond it are
	// dropped. It defaults to 20000.
	QueueSize int
	// Timeout bounds each export, ten seconds by default.
	Timeout time.Duration
}

// Exporter receives step events, converts them into spans and exports them in
// batches. Exporting never delays or fails the recording of steps: when the
// queue is full or an export fails, spans are dropped and counted.
type Exporter struct {
	exporter sdktrace.SpanExporter
	opts     Options
	conv     *converter

	mu     sync.Mutex
	queue  []sdktrace.ReadOnlySpan
	notify chan struct{}

	exported prometheus.Counter
	dropped  *prometheus.CounterVec
}

// New returns an Exporter that sends spans to exp.
func New(exp sdktrace.SpanExporter, opts Options) *Exporter {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.BatchSize <= 0 {
		opts.BatchSize = 512
	}
	if opts.Interval <= 0 {
		opts.Interval = 2 * time.Second
	}
	if opts.QueueSize <= 0 {
		opts.QueueSize = 20000
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 10 * time.Second
	}
	e := &Exporter{
		exporter: exp,
		opts:     opts,
		conv:     newConverter(),
		notify:   make(chan struct{}, 1),
		exported: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "kap_trace_spans_exported_total",
			Help: "Spans exported to the OpenTelemetry collector.",
		}),
		dropped: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kap_trace_spans_dropped_total",
			Help: "Spans that were not exported, by reason: queue_full or export_failed.",
		}, []string{"reason"}),
	}
	if opts.Metrics != nil {
		opts.Metrics.MustRegister(e.exported, e.dropped)
	}
	return e
}

// Record implements the server's Recorder interface. It queues the spans of
// the steps and never fails.
func (e *Exporter) Record(_ context.Context, steps []event.Step) error {
	spans := e.conv.convert(steps)
	e.mu.Lock()
	room := e.opts.QueueSize - len(e.queue)
	if room < len(spans) {
		e.dropped.WithLabelValues("queue_full").Add(float64(len(spans) - max(room, 0)))
		spans = spans[:max(room, 0)]
	}
	e.queue = append(e.queue, spans...)
	full := len(e.queue) >= e.opts.BatchSize
	e.mu.Unlock()
	if full {
		select {
		case e.notify <- struct{}{}:
		default:
		}
	}
	return nil
}

// Start implements manager.Runnable: it exports queued spans until ctx is
// done, then exports the remaining spans and shuts the exporter down.
func (e *Exporter) Start(ctx context.Context) error {
	t := time.NewTicker(e.opts.Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return e.shutdown()
		case <-t.C:
			e.conv.expire(time.Now().Add(-time.Hour))
		case <-e.notify:
		}
		for e.exportBatch(ctx) {
		}
	}
}

// shutdown exports the queued spans and shuts the exporter down.
func (e *Exporter) shutdown() error {
	ctx, cancel := context.WithTimeout(context.Background(), e.opts.Timeout)
	defer cancel()
	for e.exportBatch(ctx) {
	}
	return e.exporter.Shutdown(ctx)
}

// NeedLeaderElection implements manager.LeaderElectionRunnable: every replica
// exports the spans of the steps it receives.
func (e *Exporter) NeedLeaderElection() bool { return false }

// exportBatch exports up to one batch of queued spans and reports whether
// more are queued.
func (e *Exporter) exportBatch(ctx context.Context) bool {
	e.mu.Lock()
	n := min(len(e.queue), e.opts.BatchSize)
	batch := e.queue[:n:n]
	e.queue = e.queue[n:]
	more := len(e.queue) > 0
	e.mu.Unlock()
	if n == 0 {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, e.opts.Timeout)
	defer cancel()
	if err := e.exporter.ExportSpans(ctx, batch); err != nil {
		e.dropped.WithLabelValues("export_failed").Add(float64(n))
		e.opts.Logger.Warn("exporting spans failed", "spans", n, "error", err)
		return more && ctx.Err() == nil
	}
	e.exported.Add(float64(n))
	return more
}
