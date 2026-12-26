package server

import (
	"context"
	"log/slog"

	"github.com/prometheus/client_golang/prometheus"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

// DetectingStore records steps and returns the anomalies they reveal.
type DetectingStore interface {
	RecordAndDetect(ctx context.Context, steps []event.Step, o store.AnomalyOptions) ([]store.Anomaly, error)
}

// AnomalyDetector is a Recorder that stores steps, detects behavior that
// deviates from the agents' recent history, and reports it as events on the
// Agent and in metrics.
type AnomalyDetector struct {
	Store   DetectingStore
	Options store.AnomalyOptions
	// Reader reads agents.
	Reader   client.Reader
	Recorder events.EventRecorder
	Logger   *slog.Logger

	anomalies *prometheus.CounterVec
}

// RegisterMetrics registers the metrics of anomalies.
func (d *AnomalyDetector) RegisterMetrics(reg prometheus.Registerer) {
	d.anomalies = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kap_anomalies_total",
		Help: "Behavior that deviates from an agent's recent history, by agent and type: NewAccess or RunOutlier.",
	}, []string{"namespace", "agent", "type"})
	reg.MustRegister(d.anomalies)
}

// Record implements Recorder.
func (d *AnomalyDetector) Record(ctx context.Context, steps []event.Step) error {
	found, err := d.Store.RecordAndDetect(ctx, steps, d.Options)
	if err != nil {
		return err
	}
	for i := range found {
		d.report(ctx, &found[i])
	}
	return nil
}

func (d *AnomalyDetector) report(ctx context.Context, a *store.Anomaly) {
	if d.anomalies != nil {
		d.anomalies.WithLabelValues(a.Namespace, a.Agent, string(a.Type)).Inc()
	}
	if d.Recorder == nil || d.Reader == nil {
		return
	}
	agent := &kapv1alpha1.Agent{}
	if err := d.Reader.Get(ctx, types.NamespacedName{Namespace: a.Namespace, Name: a.Agent}, agent); err != nil {
		if d.Logger != nil {
			d.Logger.Warn("an anomaly could not be reported on its agent", "namespace", a.Namespace, "agent", a.Agent, "error", err)
		}
		return
	}
	action := "Use"
	if a.Type == recordsv1alpha1.AnomalyRunOutlier {
		action = "Run"
	}
	d.Recorder.Eventf(agent, nil, corev1.EventTypeWarning, string(a.Type), action, "%s%s", anomalyMessage(a), runSuffixIn(a.Run))
}

func runSuffixIn(run string) string {
	if run == "" {
		return ""
	}
	return " (run " + run + ")"
}
