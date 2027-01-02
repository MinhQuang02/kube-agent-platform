// Command controller runs the Kube Agent Platform controller manager.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	sandboxextv1beta1 "sigs.k8s.io/agent-sandbox/extensions/api/v1beta1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/metrics/filters"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	ctrlwebhook "sigs.k8s.io/controller-runtime/pkg/webhook"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
	"github.com/MinhQuang02/kube-agent-platform/internal/certs"
	"github.com/MinhQuang02/kube-agent-platform/internal/controller"
	"github.com/MinhQuang02/kube-agent-platform/internal/memlimit"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
	"github.com/MinhQuang02/kube-agent-platform/internal/redirect"
	"github.com/MinhQuang02/kube-agent-platform/internal/version"
	"github.com/MinhQuang02/kube-agent-platform/internal/webhook"
)

// Names of the webhook configurations installed with the platform.
const (
	mutatingWebhookName   = "kap-sidecar-injector"
	validatingWebhookName = "kap-pod-validator"
)

// apiServiceNames are the names of the APIServices installed with the platform, one for
// each version of the records API.
var apiServiceNames = []string{"v1beta1.records.kap.dev", "v1alpha1.records.kap.dev"}

type options struct {
	metricsAddr          string
	probeAddr            string
	secureMetrics        bool
	enableHTTP2          bool
	enableLeaderElection bool
	namespace            string
	serverService        string
	serverURL            string

	enableWebhooks   bool
	webhookPort      int
	webhookCertDir   string
	webhookService   string
	sidecarImage     string
	initImage        string
	pullPolicy       string
	excludePorts     string
	excludeCIDRs     string
	sidecarLogLevel  string
	certSyncInterval time.Duration
	ruleLabels       string
	concurrency      int
}

func main() {
	var o options
	flag.StringVar(&o.metricsAddr, "metrics-bind-address", ":8443",
		"The address the metrics endpoint binds to. Use 0 to disable the metrics endpoint.")
	flag.BoolVar(&o.secureMetrics, "metrics-secure", true,
		"Serve metrics over HTTPS with authentication and authorization.")
	flag.StringVar(&o.probeAddr, "health-probe-bind-address", ":8081", "The address the health probe endpoint binds to.")
	flag.BoolVar(&o.enableLeaderElection, "leader-elect", false,
		"Enable leader election to ensure only one active controller manager.")
	flag.BoolVar(&o.enableHTTP2, "enable-http2", false,
		"Enable HTTP/2 for the metrics and webhook servers. Disabled by default to mitigate HTTP/2 stream reset attacks.")
	flag.StringVar(&o.namespace, "namespace", envOr("POD_NAMESPACE", "kap-system"),
		"Namespace of the platform's components, where certificates are stored.")
	flag.StringVar(&o.serverService, "server-service", "kap-server", "Name of the server's Service.")
	flag.StringVar(&o.serverURL, "server-url", "", "URL at which sidecars reach the server. Defaults to the server's Service.")
	flag.BoolVar(&o.enableWebhooks, "enable-webhooks", true, "Serve the sidecar injection and pod validation webhooks.")
	flag.IntVar(&o.webhookPort, "webhook-port", 9443, "Port of the webhook server.")
	flag.StringVar(&o.webhookCertDir, "webhook-cert-dir", "/tmp/kap/webhook-certs", "Directory for the webhook serving certificate.")
	flag.StringVar(&o.webhookService, "webhook-service", "kap-webhook", "Name of the webhook's Service.")
	flag.StringVar(&o.sidecarImage, "sidecar-image", os.Getenv("KAP_SIDECAR_IMAGE"), "Image of the injected sidecar.")
	flag.StringVar(&o.initImage, "init-image", os.Getenv("KAP_INIT_IMAGE"), "Image of the injected traffic redirection init container.")
	flag.StringVar(&o.pullPolicy, "sidecar-image-pull-policy", string(corev1.PullIfNotPresent), "Pull policy of the injected images.")
	flag.StringVar(&o.excludePorts, "sidecar-exclude-outbound-ports", "",
		"Comma-separated outbound TCP ports that bypass the sidecar in every pod. DNS to the pod's nameservers always does.")
	flag.StringVar(&o.excludeCIDRs, "sidecar-exclude-outbound-cidrs", "",
		"Comma-separated destination networks that bypass the sidecar in every pod.")
	flag.StringVar(&o.sidecarLogLevel, "sidecar-log-level", "info", "Log level of injected sidecars.")
	flag.DurationVar(&o.certSyncInterval, "certificate-sync-interval", time.Hour, "How often certificates are checked and distributed.")
	flag.StringVar(&o.ruleLabels, "prometheus-rule-labels", "",
		"Comma-separated key=value labels added to the PrometheusRules generated for SLOs, to match the rule selector of Prometheus.")
	flag.IntVar(&o.concurrency, "max-concurrent-reconciles", 10,
		"How many resources of each kind are reconciled at the same time.")
	zapOpts := zap.Options{}
	zapOpts.BindFlags(flag.CommandLine)
	flag.Parse()

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&zapOpts)))
	log := ctrl.Log.WithName("setup")
	log.Info("starting controller manager", "version", version.String(), "memoryLimit", memlimit.Set())
	if err := run(o); err != nil {
		log.Error(err, "controller manager failed")
		os.Exit(1)
	}
}

func run(o options) error {
	if o.concurrency < 1 {
		return fmt.Errorf("--max-concurrent-reconciles must be at least 1, not %d", o.concurrency)
	}
	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(kapv1beta1.AddToScheme(scheme))
	utilruntime.Must(sandboxextv1beta1.AddToScheme(scheme))

	var tlsOpts []func(*tls.Config)
	if !o.enableHTTP2 {
		tlsOpts = append(tlsOpts, func(c *tls.Config) { c.NextProtos = []string{"http/1.1"} })
	}
	metricsOpts := metricsserver.Options{BindAddress: o.metricsAddr, SecureServing: o.secureMetrics, TLSOpts: tlsOpts}
	if o.secureMetrics {
		metricsOpts.FilterProvider = filters.WithAuthenticationAndAuthorization
	}

	// Only pods governed by an agent are cached.
	governedPods, err := labels.Parse(kapv1beta1.LabelAgent)
	if err != nil {
		return err
	}
	cfg := ctrl.GetConfigOrDie()
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsOpts,
		HealthProbeBindAddress: o.probeAddr,
		LeaderElection:         o.enableLeaderElection,
		LeaderElectionID:       "controller.kap.dev",
		Controller:             config.Controller{MaxConcurrentReconciles: o.concurrency},
		WebhookServer: ctrlwebhook.NewServer(ctrlwebhook.Options{
			Port:    o.webhookPort,
			CertDir: o.webhookCertDir,
			TLSOpts: tlsOpts,
		}),
		Cache: cache.Options{
			ByObject: map[client.Object]cache.ByObject{&corev1.Pod{}: {Label: governedPods}},
		},
		Client: client.Options{
			// Secrets are read on demand and never cached.
			Cache: &client.CacheOptions{DisableFor: []client.Object{&corev1.Secret{}}},
		},
	})
	if err != nil {
		return fmt.Errorf("creating manager: %w", err)
	}

	ctx := ctrl.SetupSignalHandler()
	if err := controller.SetupIndexes(ctx, mgr); err != nil {
		return fmt.Errorf("setting up field indexes: %w", err)
	}
	compiler, err := policy.NewCompiler()
	if err != nil {
		return err
	}
	ruleLabels, err := controller.ParseLabels(o.ruleLabels)
	if err != nil {
		return fmt.Errorf("--prometheus-rule-labels: %w", err)
	}
	c := mgr.GetClient()
	sandboxes, err := controller.NewSandboxes(mgr)
	if err != nil {
		return err
	}
	agents := &controller.AgentReconciler{Client: c, APIReader: mgr.GetAPIReader(), RuleLabels: ruleLabels,
		Recorder: mgr.GetEventRecorder(controller.FieldOwner), Sandboxes: sandboxes}
	setups := []struct {
		name  string
		setup func(ctrl.Manager) error
	}{
		{"Agent", agents.SetupWithManager},
		{"AgentTask", (&controller.AgentTaskReconciler{Client: c, APIReader: mgr.GetAPIReader(), Sandboxes: sandboxes}).SetupWithManager},
		{"ModelProvider", (&controller.ModelProviderReconciler{Client: c, APIReader: mgr.GetAPIReader()}).SetupWithManager},
		{"ToolServer", (&controller.ToolServerReconciler{Client: c, APIReader: mgr.GetAPIReader()}).SetupWithManager},
		{"IdentityProvider", (&controller.IdentityProviderReconciler{Client: c, APIReader: mgr.GetAPIReader()}).SetupWithManager},
		{"AgentPolicy", (&controller.AgentPolicyReconciler{Client: c, Compiler: compiler}).SetupWithManager},
		{"AgentBudget", (&controller.AgentBudgetReconciler{Client: c}).SetupWithManager},
	}
	for _, s := range setups {
		if err := s.setup(mgr); err != nil {
			return fmt.Errorf("creating %s controller: %w", s.name, err)
		}
	}

	// Certificates are managed with an uncached client: the controller reads
	// only its own Secrets and the platform's webhook configurations.
	direct, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		return err
	}
	dnsNames := controller.ServiceDNSNames(o.serverService, o.namespace)
	rotator := &controller.CertificateRotator{
		Client:      direct,
		Interval:    o.certSyncInterval,
		APIServices: apiServiceNames,
	}
	if o.enableWebhooks {
		dnsNames = append(dnsNames, controller.ServiceDNSNames(o.webhookService, o.namespace)...)
		rotator.CertDir = o.webhookCertDir
		rotator.MutatingWebhook = mutatingWebhookName
		rotator.ValidatingWebhook = validatingWebhookName
	}
	rotator.Certs = &certs.Manager{Client: direct, Namespace: o.namespace, DNSNames: dnsNames}
	rotator.AuditKeys = &certs.AuditKeys{Client: direct, Namespace: o.namespace}
	rotator.IdentityKeys = &certs.IdentityKeys{Client: direct, Namespace: o.namespace}
	rotator.SessionKey = &certs.ConsoleSessionKey{Client: direct, Namespace: o.namespace}
	// The webhook server needs its certificate before it starts.
	if err := syncWithRetry(ctx, rotator); err != nil {
		return fmt.Errorf("preparing certificates: %w", err)
	}
	if err := mgr.Add(rotator); err != nil {
		return err
	}

	if err := mgr.Add(&controller.StorageMigrator{Client: direct, Delay: time.Minute, RetryInterval: 5 * time.Minute}); err != nil {
		return err
	}

	if o.enableWebhooks {
		injector, err := setupWebhooks(mgr, o, rotator)
		if err != nil {
			return err
		}
		agents.Injector = injector
		if err := mgr.AddReadyzCheck("webhook", mgr.GetWebhookServer().StartedChecker()); err != nil {
			return err
		}
	}
	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		return err
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		return err
	}
	return mgr.Start(ctx)
}

func setupWebhooks(mgr ctrl.Manager, o options, rotator *controller.CertificateRotator) (*webhook.Injector, error) {
	if o.sidecarImage == "" || o.initImage == "" {
		return nil, errors.New("--sidecar-image and --init-image are required when webhooks are enabled")
	}
	ports, err := redirect.ParsePorts(o.excludePorts)
	if err != nil {
		return nil, fmt.Errorf("--sidecar-exclude-outbound-ports: %w", err)
	}
	cidrs, err := redirect.ParseCIDRs(o.excludeCIDRs)
	if err != nil {
		return nil, fmt.Errorf("--sidecar-exclude-outbound-cidrs: %w", err)
	}
	cidrStrings := make([]string, len(cidrs))
	for i, p := range cidrs {
		cidrStrings[i] = p.String()
	}
	serverURL := o.serverURL
	if serverURL == "" {
		serverURL = "https://" + o.serverService + "." + o.namespace + ".svc"
	}
	cfg := webhook.InjectorConfig{
		SidecarImage:         o.sidecarImage,
		InitImage:            o.initImage,
		ImagePullPolicy:      corev1.PullPolicy(o.pullPolicy),
		ServerURL:            strings.TrimSuffix(serverURL, "/"),
		CA:                   rotator.CA,
		ExcludeOutboundPorts: ports,
		ExcludeOutboundCIDRs: cidrStrings,
		LogLevel:             o.sidecarLogLevel,
	}
	decoder := admission.NewDecoder(mgr.GetScheme())
	injector := &webhook.Injector{Client: mgr.GetClient(), APIReader: mgr.GetAPIReader(), Config: cfg, Decoder: decoder}
	server := mgr.GetWebhookServer()
	server.Register("/mutate-pods", &ctrlwebhook.Admission{Handler: injector})
	server.Register("/validate-pods", &ctrlwebhook.Admission{Handler: &webhook.Validator{Config: cfg, Decoder: decoder}})
	return injector, nil
}

func syncWithRetry(ctx context.Context, r *controller.CertificateRotator) error {
	var err error
	for attempt := range 6 {
		if err = r.Sync(ctx); err == nil {
			return nil
		}
		ctrl.Log.WithName("setup").Error(err, "preparing certificates failed", "attempt", attempt+1)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
	return err
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
