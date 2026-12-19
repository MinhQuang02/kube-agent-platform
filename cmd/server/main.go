// Command server runs the Kube Agent Platform server, which distributes agent
// configurations to sidecars.
package main

import (
	"flag"
	"log/slog"
	"os"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/server"
	"github.com/MinhQuang02/kube-agent-platform/internal/version"
)

func main() {
	var (
		o         server.Options
		probeAddr string
		logLevel  string
	)
	flag.StringVar(&o.Address, "address", ":8443", "Address of the HTTPS API.")
	flag.StringVar(&o.CertFile, "tls-cert-file", "/etc/kap/tls/tls.crt", "Serving certificate.")
	flag.StringVar(&o.KeyFile, "tls-key-file", "/etc/kap/tls/tls.key", "Private key of the serving certificate.")
	flag.StringVar(&o.Audience, "token-audience", "kap-server", "Audience that sidecar tokens must be issued for.")
	flag.DurationVar(&o.MaxWait, "max-wait", time.Minute, "Maximum long-polling duration of configuration requests.")
	flag.DurationVar(&o.SecretTTL, "credential-refresh-interval", time.Minute, "How often credentials are read again from Secrets.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "Address of the health probe endpoints.")
	flag.StringVar(&logLevel, "log-level", "info", "Log level: debug, info, warn or error.")
	flag.Parse()

	var level slog.Level
	if err := level.UnmarshalText([]byte(logLevel)); err != nil {
		slog.Error("invalid log level", "level", logLevel)
		os.Exit(1)
	}
	log := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(log)
	ctrl.SetLogger(logr.FromSlogHandler(log.Handler()))
	o.Logger = log
	log.Info("starting server", "version", version.String())

	if err := run(o, probeAddr); err != nil {
		log.Error("server failed", "error", err)
		os.Exit(1)
	}
}

func run(o server.Options, probeAddr string) error {
	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(kapv1alpha1.AddToScheme(scheme))

	governedPods, err := labels.Parse(kapv1alpha1.LabelAgent)
	if err != nil {
		return err
	}
	cfg := ctrl.GetConfigOrDie()
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: "0"},
		HealthProbeBindAddress: probeAddr,
		Cache: cache.Options{
			ByObject: map[client.Object]cache.ByObject{&corev1.Pod{}: {Label: governedPods}},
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
