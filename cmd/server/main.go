// Command server runs the Kube Agent Platform server, which distributes agent
// configurations to sidecars.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"
	"sigs.k8s.io/controller-runtime/pkg/metrics/filters"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
	"github.com/MinhQuang02/kube-agent-platform/internal/memlimit"
	"github.com/MinhQuang02/kube-agent-platform/internal/redact"
	"github.com/MinhQuang02/kube-agent-platform/internal/server"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
	"github.com/MinhQuang02/kube-agent-platform/internal/traces"
	"github.com/MinhQuang02/kube-agent-platform/internal/version"
)

func main() {
	var (
		o             server.Options
		probeAddr     string
		metricsAddr   string
		secureMetrics bool
		logLevel      string
		db            databaseOptions
		nodeAgent     string
	)
	flag.StringVar(&o.Address, "address", ":8443", "Address of the HTTPS API.")
	flag.StringVar(&o.CertFile, "tls-cert-file", "/etc/kap/tls/tls.crt", "Serving certificate.")
	flag.StringVar(&o.KeyFile, "tls-key-file", "/etc/kap/tls/tls.key", "Private key of the serving certificate.")
	flag.StringVar(&o.Audience, "token-audience", "kap-server", "Audience that sidecar tokens must be issued for.")
	flag.DurationVar(&o.MaxWait, "max-wait", time.Minute, "Maximum long-polling duration of configuration requests.")
	flag.DurationVar(&o.SecretTTL, "credential-refresh-interval", time.Minute, "How often credentials are read again from Secrets.")
	flag.BoolVar(&o.QuarantineOnBypass, "quarantine-on-bypass", true,
		"Quarantine agents whose sidecar detects a container that reaches the network around it.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "Address of the health probe endpoints.")
	flag.StringVar(&metricsAddr, "metrics-bind-address", ":9090",
		"Address of the metrics endpoint, which serves agent metrics derived from step events. Use 0 to disable it.")
	flag.BoolVar(&secureMetrics, "metrics-secure", true, "Serve metrics over HTTPS with authentication and authorization.")
	flag.StringVar(&db.url, "database-url", os.Getenv("KAP_DATABASE_URL"),
		"PostgreSQL connection string for recording runs and steps. Recording is disabled if empty.")
	flag.DurationVar(&db.retention, "retention", 30*24*time.Hour, "How long recorded runs and steps are kept.")
	flag.BoolVar(&db.detectAnomalies, "anomaly-detection", true,
		"Report behavior of agents that deviates from their recent history. Requires a database.")
	flag.DurationVar(&db.anomalies.Window, "anomaly-window", 14*24*time.Hour, "Period of recent history that agents are compared with.")
	flag.DurationVar(&db.anomalies.LearningPeriod, "anomaly-learning-period", 72*time.Hour,
		"How long an agent must have been active before the first use of a model, tool or host is reported.")
	flag.IntVar(&db.anomalies.MinRuns, "anomaly-min-runs", 20, "Number of recent runs an agent needs before its runs are compared with them.")
	flag.Float64Var(&db.anomalies.Factor, "anomaly-factor", 3,
		"Multiple of the 95th percentile of an agent's recent runs from which on a run is reported.")
	flag.DurationVar(&o.AccessPeriod, "access-observation-period", server.DefaultAccessPeriod,
		"Period over which access graphs report the use of grants and denied requests.")
	flag.DurationVar(&o.CheckpointInterval, "audit-checkpoint-interval", 5*time.Minute,
		"How often the heads of the audit chains are signed.")
	var redactPatterns []string
	flag.Func("redact-pattern", "RE2 regular expression of content that is not recorded, in addition to credentials. Can be repeated.", func(p string) error {
		redactPatterns = append(redactPatterns, p)
		return nil
	})
	flag.StringVar(&nodeAgent, "node-agent-service-account", "kap-node/kap-node-agent",
		"Service account, as namespace/name, of the node agents that report runtime events. Empty disables runtime events.")
	flag.StringVar(&o.Namespace, "namespace", envOr("POD_NAMESPACE", "kap-system"), "Namespace of the platform.")
	flag.StringVar(&o.Issuer, "identity-issuer", "",
		"Issuer of agent identity tokens, the URL at which tool servers reach the server. Defaults to https://kap-server.<namespace>.svc.")
	flag.StringVar(&logLevel, "log-level", "info", "Log level: debug, info, warn or error.")
	flag.Parse()
	if o.Issuer == "" {
		o.Issuer = "https://kap-server." + o.Namespace + ".svc"
	}

	var level slog.Level
	if err := level.UnmarshalText([]byte(logLevel)); err != nil {
		slog.Error("invalid log level", "level", logLevel)
		os.Exit(1)
	}
	log := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(log)
	if nodeAgent != "" {
		ns, name, ok := strings.Cut(nodeAgent, "/")
		if !ok || ns == "" || name == "" {
			log.Error("invalid node agent service account, expected namespace/name", "serviceAccount", nodeAgent)
			os.Exit(1)
		}
		o.NodeAgent = types.NamespacedName{Namespace: ns, Name: name}
	}
	ctrl.SetLogger(logr.FromSlogHandler(log.Handler()))
	o.Logger = log
	platformRedactor, err := redact.New(redactPatterns...)
	if err != nil {
		log.Error("invalid --redact-pattern", "error", err)
		os.Exit(1)
	}
	log.Info("starting server", "version", version.String(), "memoryLimit", memlimit.Set())

	metricsOpts := metricsserver.Options{BindAddress: metricsAddr, SecureServing: secureMetrics}
	if secureMetrics {
		metricsOpts.FilterProvider = filters.WithAuthenticationAndAuthorization
	}
	if err := run(o, probeAddr, metricsOpts, db, platformRedactor); err != nil {
		log.Error("server failed", "error", err)
		os.Exit(1)
	}
}

type databaseOptions struct {
	url       string
	retention time.Duration
	// detectAnomalies compares recorded steps with the history of agents.
	detectAnomalies bool
	anomalies       store.AnomalyOptions
}

func run(o server.Options, probeAddr string, metricsOpts metricsserver.Options, db databaseOptions, platformRedactor *redact.Redactor) error {
	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(kapv1beta1.AddToScheme(scheme))

	governedPods, err := labels.Parse(kapv1beta1.LabelAgent)
	if err != nil {
		return err
	}
	cfg := ctrl.GetConfigOrDie()
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsOpts,
		HealthProbeBindAddress: probeAddr,
		Cache: cache.Options{
			ByObject: map[client.Object]cache.ByObject{
				&corev1.Pod{}:           {Label: governedPods},
				&kapv1beta1.AgentTask{}: {Transform: server.TrimTask},
			},
		},
		Client: client.Options{
			Cache: &client.CacheOptions{DisableFor: []client.Object{&corev1.Secret{}}},
		},
	})
	if err != nil {
		return err
	}
	clientset, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return err
	}
	metrics := server.NewMetrics(ctrlmetrics.Registry)
	o.Recorder = metrics
	o.Metrics = ctrlmetrics.Registry
	o.AccessReviews = clientset.AuthorizationV1().SubjectAccessReviews()
	if db.url != "" {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		st, err := store.Open(ctx, store.Options{URL: db.url})
		cancel()
		if err != nil {
			return fmt.Errorf("opening the run store: %w", err)
		}
		defer st.Close()
		// The store comes first: if it fails, the sidecar sends the batch
		// again, and metrics must not count it twice.
		var recorder server.Recorder = st
		if db.detectAnomalies {
			if err := db.anomalies.Validate(); err != nil {
				return err
			}
			detector := &server.AnomalyDetector{Store: st, Options: db.anomalies, Reader: mgr.GetClient(),
				Recorder: mgr.GetEventRecorder(server.FieldManager), Logger: o.Logger}
			detector.RegisterMetrics(ctrlmetrics.Registry)
			recorder = detector
		}
		o.Recorder = server.Recorders{recorder, metrics}
		o.Anomalies = st
		o.Runs = st
		o.Scores = st
		o.Revisions = st
		o.Steps = st
		o.Ledger = st
		o.Audit = st
		o.Approvals = st
		o.Fleet = &server.CachedFleet{FleetStore: st}
		o.AccessUse = st
		o.Replay = st
		o.Checkpoints = st
		if err := mgr.Add(maintenance(st, db.retention, o.Logger)); err != nil {
			return err
		}
	} else {
		o.Logger.Warn("no database is configured; runs are not recorded and enforced budgets block model calls")
	}
	spanExporter, err := traces.NewOTLPExporter(context.Background())
	if err != nil {
		return fmt.Errorf("configuring the OTLP exporter: %w", err)
	}
	if spanExporter != nil {
		// Spans are queued last, once the batch is recorded, so that batches
		// that sidecars send again are not exported twice.
		tracer := traces.New(spanExporter, traces.Options{Logger: o.Logger, Metrics: ctrlmetrics.Registry})
		if err := mgr.Add(tracer); err != nil {
			return err
		}
		o.Recorder = server.Recorders{o.Recorder, tracer}
		o.Logger.Info("exporting runs as OpenTelemetry traces")
	}
	o.Recorder = &server.RedactingRecorder{Next: o.Recorder, Platform: platformRedactor, Agents: mgr.GetClient(), Logger: o.Logger}
	ready, err := server.Setup(mgr, clientset.AuthenticationV1().TokenReviews(), o)
	if err != nil {
		return err
	}
	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		return err
	}
	if err := mgr.AddReadyzCheck("caches", ready); err != nil {
		return err
	}
	return mgr.Start(ctrl.SetupSignalHandler())
}

// maintenance creates step partitions ahead of time and applies the retention
// period, once at startup and then every hour.
func maintenance(st *store.Store, retention time.Duration, log *slog.Logger) manager.RunnableFunc {
	return func(ctx context.Context) error {
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for {
			if err := st.Maintain(ctx, retention); err != nil && ctx.Err() == nil {
				log.Error("database maintenance failed", "error", err)
			}
			select {
			case <-ctx.Done():
				return nil
			case <-t.C:
			}
		}
	}
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
