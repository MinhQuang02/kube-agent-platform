// Command node-agent reports the runtime events that Tetragon observes in
// governed pods on its node to the Kube Agent Platform server.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/MinhQuang02/kube-agent-platform/internal/memlimit"
	"github.com/MinhQuang02/kube-agent-platform/internal/nodeagent"
	"github.com/MinhQuang02/kube-agent-platform/internal/version"
	"github.com/MinhQuang02/kube-agent-platform/internal/webhook"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run() error {
	var (
		follower    nodeagent.Follower
		parser      nodeagent.Parser
		o           nodeagent.Options
		serverURL   string
		serverCA    string
		caConfigMap string
		tokenFile   string
		metricsAddr string
		logLevel    string
		showVer     bool
	)
	flag.StringVar(&follower.Path, "export-file", "/var/log/tetragon/tetragon.log", "Tetragon's JSON export file.")
	flag.BoolVar(&follower.FromStart, "from-start", false,
		"Read the export file from its beginning rather than from its end at startup.")
	flag.StringVar(&parser.PolicyName, "tracing-policy", "kap-agent-runtime",
		"TracingPolicy whose network and file access events are reported.")
	flag.StringVar(&serverURL, "server-url", "https://kap-server.kap-system.svc", "Base URL of the platform server.")
	flag.StringVar(&serverCA, "server-ca-file", "",
		"Certificate authority of the server. Defaults to the one published in --ca-configmap.")
	flag.StringVar(&caConfigMap, "ca-configmap", "kap-system/kap-server-ca",
		"ConfigMap, as namespace/name, that publishes the server's certificate authority in ca.crt.")
	flag.StringVar(&tokenFile, "token-file", "/var/run/secrets/kap.dev/token",
		"Projected service account token used to authenticate to the server.")
	flag.Float64Var(&o.EventsPerPod, "events-per-pod", nodeagent.DefaultEventsPerPod,
		"Sustained rate of runtime events reported per pod, in events per second.")
	flag.IntVar(&o.BurstPerPod, "burst-per-pod", nodeagent.DefaultBurstPerPod, "Burst of runtime events reported per pod.")
	flag.IntVar(&o.QueueSize, "queue-size", nodeagent.DefaultQueueSize, "Runtime events that wait for delivery at most.")
	flag.StringVar(&metricsAddr, "metrics-bind-address", ":9090",
		"Address of the metrics and health endpoints. Use 0 to disable them.")
	flag.StringVar(&logLevel, "log-level", "info", "Log level: debug, info, warn or error.")
	flag.BoolVar(&showVer, "version", false, "Print the version and exit.")
	flag.Parse()

	if showVer {
		fmt.Println(version.String())
		return nil
	}
	var level slog.Level
	if err := level.UnmarshalText([]byte(logLevel)); err != nil {
		return fmt.Errorf("invalid log level %q", logLevel)
	}
	log := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(log)
	log.Info("starting node agent", "version", version.String(), "memoryLimit", memlimit.Set(), "exportFile", follower.Path)

	sender := &nodeagent.HTTPSender{URL: serverURL, TokenFile: tokenFile}
	if serverCA != "" {
		sender.CA = nodeagent.FileCA(serverCA)
	} else {
		namespace, name, ok := strings.Cut(caConfigMap, "/")
		if !ok || namespace == "" || name == "" {
			return fmt.Errorf("invalid --ca-configmap %q, expected namespace/name", caConfigMap)
		}
		cfg, err := rest.InClusterConfig()
		if err != nil {
			return fmt.Errorf("reading the in-cluster configuration: %w", err)
		}
		clientset, err := kubernetes.NewForConfig(cfg)
		if err != nil {
			return err
		}
		sender.CA = nodeagent.ConfigMapCA(clientset.CoreV1().ConfigMaps(namespace), name, "ca.crt")
	}

	parser.SkipContainers = []string{webhook.SidecarContainerName, webhook.InitContainerName}
	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	o.Follower, o.Parser, o.Sender, o.Metrics, o.Logger = &follower, &parser, sender, reg, log

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if metricsAddr != "0" {
		srv := metricsServer(metricsAddr, reg)
		go func() {
			if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Error("metrics server failed", "error", err)
				stop()
			}
		}()
		defer func() {
			shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = srv.Shutdown(shutdown)
		}()
	}
	return nodeagent.New(o).Run(ctx)
}

func metricsServer(addr string, reg *prometheus.Registry) *http.Server {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	return &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
}
