package controller

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	sandboxextv1beta1 "sigs.k8s.io/agent-sandbox/extensions/api/v1beta1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

// k8sClient is an uncached client for test assertions. It is nil when the
// envtest binaries are not available.
var k8sClient client.Client

// restConfig and etcdURL reach the envtest control plane and its database.
var (
	restConfig *rest.Config
	etcdURL    string
)

func TestMain(m *testing.M) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		if os.Getenv("KAP_REQUIRE_ENVTEST") != "" {
			fmt.Fprintln(os.Stderr, "KAP_REQUIRE_ENVTEST is set but KUBEBUILDER_ASSETS is empty")
			os.Exit(1)
		}
		os.Exit(m.Run())
	}
	os.Exit(runWithEnvtest(m))
}

func runWithEnvtest(m *testing.M) int {
	ctrl.SetLogger(zap.New(zap.WriteTo(os.Stderr), zap.UseDevMode(true)))
	sandbox, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "sigs.k8s.io/agent-sandbox").Output()
	if err != nil {
		fmt.Fprintf(os.Stderr, "locating the agent-sandbox module: %v\n", err)
		return 1
	}
	testEnv := &envtest.Environment{
		CRDDirectoryPaths: []string{
			filepath.Join("..", "..", "config", "crd", "bases"),
			filepath.Join(strings.TrimSpace(string(sandbox)), "k8s", "crds"),
		},
		ErrorIfCRDPathMissing: true,
	}
	cfg, err := testEnv.Start()
	if err != nil {
		fmt.Fprintf(os.Stderr, "starting envtest: %v\n", err)
		return 1
	}
	defer func() { _ = testEnv.Stop() }()
	restConfig, etcdURL = cfg, testEnv.ControlPlane.Etcd.URL.String()

	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(kapv1beta1.AddToScheme(scheme))
	utilruntime.Must(sandboxextv1beta1.AddToScheme(scheme))

	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme:  scheme,
		Metrics: metricsserver.Options{BindAddress: "0"},
		// As the controller does by default.
		Controller: config.Controller{MaxConcurrentReconciles: 10},
		Client:     client.Options{Cache: &client.CacheOptions{DisableFor: []client.Object{&corev1.Secret{}}}},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "creating manager: %v\n", err)
		return 1
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := SetupIndexes(ctx, mgr); err != nil {
		fmt.Fprintf(os.Stderr, "setting up indexes: %v\n", err)
		return 1
	}
	compiler, err := policy.NewCompiler()
	if err != nil {
		fmt.Fprintf(os.Stderr, "creating compiler: %v\n", err)
		return 1
	}
	c := mgr.GetClient()
	sandboxes, err := NewSandboxes(mgr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "setting up warm pools: %v\n", err)
		return 1
	}
	for _, setup := range []func(ctrl.Manager) error{
		(&AgentReconciler{Client: c, APIReader: mgr.GetAPIReader(), Recorder: mgr.GetEventRecorder(FieldOwner),
			Sandboxes: sandboxes, Injector: fakeInjector{}}).SetupWithManager,
		(&AgentTaskReconciler{Client: c, APIReader: mgr.GetAPIReader(), Sandboxes: sandboxes}).SetupWithManager,
		(&ModelProviderReconciler{Client: c, APIReader: mgr.GetAPIReader()}).SetupWithManager,
		(&ToolServerReconciler{Client: c, APIReader: mgr.GetAPIReader()}).SetupWithManager,
		(&IdentityProviderReconciler{Client: c, APIReader: mgr.GetAPIReader()}).SetupWithManager,
		(&AgentPolicyReconciler{Client: c, Compiler: compiler}).SetupWithManager,
		(&AgentBudgetReconciler{Client: c}).SetupWithManager,
	} {
		if err := setup(mgr); err != nil {
			fmt.Fprintf(os.Stderr, "setting up controller: %v\n", err)
			return 1
		}
	}
	go func() {
		if err := mgr.Start(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "manager stopped: %v\n", err)
		}
	}()

	k8sClient, err = client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		fmt.Fprintf(os.Stderr, "creating client: %v\n", err)
		return 1
	}
	return m.Run()
}

// requireEnvtest skips the test when the envtest control plane is not running.
func requireEnvtest(t *testing.T) {
	t.Helper()
	if k8sClient == nil {
		t.Skip("envtest binaries not available: set KUBEBUILDER_ASSETS (see `make test`)")
	}
}

// newNamespace creates a namespace that is unique to the test.
func newNamespace(t *testing.T) string {
	t.Helper()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "test-"}}
	if err := k8sClient.Create(context.Background(), ns); err != nil {
		t.Fatalf("creating namespace: %v", err)
	}
	return ns.Name
}

const (
	eventuallyTimeout  = 10 * time.Second
	eventuallyInterval = 100 * time.Millisecond
)

// eventually polls check until it returns nil or the timeout elapses.
func eventually(t *testing.T, what string, check func() error) {
	t.Helper()
	deadline := time.Now().Add(eventuallyTimeout)
	var err error
	for time.Now().Before(deadline) {
		if err = check(); err == nil {
			return
		}
		time.Sleep(eventuallyInterval)
	}
	t.Fatalf("timed out waiting for %s: %v", what, err)
}
