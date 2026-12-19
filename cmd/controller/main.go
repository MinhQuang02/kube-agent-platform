// Command controller runs the Kube Agent Platform controller manager.
package main

import (
	"crypto/tls"
	"flag"
	"os"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/metrics/filters"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/certs"
	"github.com/MinhQuang02/kube-agent-platform/internal/controller"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
	"github.com/MinhQuang02/kube-agent-platform/internal/version"
)

func main() {
	var (
		metricsAddr          string
		probeAddr            string
		secureMetrics        bool
		enableHTTP2          bool
		enableLeaderElection bool
		namespace            string
		serverService        string
	)
	flag.StringVar(&metricsAddr, "metrics-bind-address", ":8443",
		"The address the metrics endpoint binds to. Use 0 to disable the metrics endpoint.")
	flag.BoolVar(&secureMetrics, "metrics-secure", true,
		"Serve metrics over HTTPS with authentication and authorization.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the health probe endpoint binds to.")
	flag.BoolVar(&enableLeaderElection, "leader-elect", false,
		"Enable leader election to ensure only one active controller manager.")
	flag.BoolVar(&enableHTTP2, "enable-http2", false,
		"Enable HTTP/2 for the metrics server. Disabled by default to mitigate HTTP/2 stream reset attacks.")
	flag.StringVar(&namespace, "namespace", envOr("POD_NAMESPACE", "kap-system"),
		"Namespace of the platform's components, where certificates are stored.")
	flag.StringVar(&serverService, "server-service", "kap-server", "Name of the server's Service.")
	opts := zap.Options{}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))
	log := ctrl.Log.WithName("setup")
	log.Info("starting controller manager", "version", version.String())

	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(kapv1alpha1.AddToScheme(scheme))

	var tlsOpts []func(*tls.Config)
	if !enableHTTP2 {
		tlsOpts = append(tlsOpts, func(c *tls.Config) { c.NextProtos = []string{"http/1.1"} })
	}
	metricsOpts := metricsserver.Options{
		BindAddress:   metricsAddr,
		SecureServing: secureMetrics,
		TLSOpts:       tlsOpts,
	}
	if secureMetrics {
		metricsOpts.FilterProvider = filters.WithAuthenticationAndAuthorization
	}

	// Only pods governed by an agent are cached.
	governedPods, err := labels.Parse(kapv1alpha1.LabelAgent)
	if err != nil {
		log.Error(err, "invalid pod selector")
		os.Exit(1)
	}

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsOpts,
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         enableLeaderElection,
		LeaderElectionID:       "controller.kap.dev",
		Cache: cache.Options{
			ByObject: map[client.Object]cache.ByObject{
				&corev1.Pod{}: {Label: governedPods},
			},
		},
		Client: client.Options{
			// Secrets are read on demand and never cached.
			Cache: &client.CacheOptions{DisableFor: []client.Object{&corev1.Secret{}}},
		},
	})
	if err != nil {
		log.Error(err, "unable to create manager")
		os.Exit(1)
	}

	ctx := ctrl.SetupSignalHandler()
	if err := controller.SetupIndexes(ctx, mgr); err != nil {
		log.Error(err, "unable to set up field indexes")
		os.Exit(1)
	}
	compiler, err := policy.NewCompiler()
	if err != nil {
		log.Error(err, "unable to create policy compiler")
		os.Exit(1)
	}

	c := mgr.GetClient()
	setups := []struct {
		name  string
		setup func(ctrl.Manager) error
	}{
		{"Agent", (&controller.AgentReconciler{Client: c}).SetupWithManager},
		{"AgentTask", (&controller.AgentTaskReconciler{Client: c}).SetupWithManager},
		{"ModelProvider", (&controller.ModelProviderReconciler{Client: c, APIReader: mgr.GetAPIReader()}).SetupWithManager},
		{"ToolServer", (&controller.ToolServerReconciler{Client: c, APIReader: mgr.GetAPIReader()}).SetupWithManager},
		{"AgentPolicy", (&controller.AgentPolicyReconciler{Client: c, Compiler: compiler}).SetupWithManager},
		{"AgentBudget", (&controller.AgentBudgetReconciler{Client: c}).SetupWithManager},
	}
	for _, s := range setups {
		if err := s.setup(mgr); err != nil {
			log.Error(err, "unable to create controller", "controller", s.name)
			os.Exit(1)
		}
	}

	rotator := &controller.CertificateRotator{Certs: &certs.Manager{
		Client:    c,
		Namespace: namespace,
		DNSNames:  controller.ServiceDNSNames(serverService, namespace),
	}}
	if err := mgr.Add(rotator); err != nil {
		log.Error(err, "unable to set up certificate rotation")
		os.Exit(1)
	}

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		log.Error(err, "unable to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		log.Error(err, "unable to set up ready check")
		os.Exit(1)
	}

	log.Info("starting manager")
	if err := mgr.Start(ctx); err != nil {
		log.Error(err, "problem running manager")
		os.Exit(1)
	}
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
