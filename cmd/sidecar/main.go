// Command sidecar runs the Kube Agent Platform data plane next to an agent.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/budget"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/proxy"
	"github.com/MinhQuang02/kube-agent-platform/internal/memlimit"
	"github.com/MinhQuang02/kube-agent-platform/internal/sidecar"
	"github.com/MinhQuang02/kube-agent-platform/internal/version"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run() error {
	var (
		o          sidecar.Options
		bundleFile string
		serverURL  string
		serverCA   string
		tokenFile  string
		logLevel   string
		showVer    bool
		sendEvents bool
		detect     bool
		sink       *sidecar.ServerSink
		reporter   *sidecar.ViolationReporter
	)
	flag.StringVar(&o.ProxyAddr, "proxy-address", sidecar.DefaultProxyAddr, "Address of the model and tool proxy.")
	flag.StringVar(&o.OutboundAddr, "outbound-address", sidecar.DefaultOutboundAddr,
		"Address that receives redirected outbound connections. Empty disables outbound interception.")
	flag.StringVar(&o.InboundAddr, "inbound-address", sidecar.DefaultInboundAddr,
		"Address that receives redirected inbound connections. Empty disables inbound interception.")
	flag.StringVar(&o.AdminAddr, "admin-address", sidecar.DefaultAdminAddr, "Address of the health and status endpoints.")
	flag.StringVar(&serverURL, "server-url", os.Getenv("KAP_SERVER_URL"), "Base URL of the platform server that provides the configuration.")
	flag.StringVar(&serverCA, "server-ca-file", os.Getenv("KAP_SERVER_CA_FILE"),
		"Certificate authority of the server. Defaults to the PEM in $KAP_SERVER_CA, then to the system roots.")
	flag.StringVar(&tokenFile, "token-file", envOr("KAP_TOKEN_FILE", "/var/run/secrets/kap.dev/token"),
		"Projected service account token used to authenticate to the server.")
	flag.StringVar(&bundleFile, "bundle-file", os.Getenv("KAP_BUNDLE_FILE"),
		"Path of a configuration bundle file, used instead of the server.")
	flag.BoolVar(&sendEvents, "send-events", true, "Send step events to the server, in addition to logging them.")
	flag.BoolVar(&detect, "detect-bypass", true,
		"Detect sockets of the sidecar's user outside the sidecar, lock the pod down and report them to the server.")
	flag.DurationVar(&o.RunIdleTimeout, "run-idle-timeout", 15*time.Minute, "End runs that have made no request for this long.")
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
	memlimit.Set()

	switch {
	case bundleFile != "" && serverURL != "":
		return fmt.Errorf("--bundle-file and --server-url are mutually exclusive")
	case bundleFile != "":
		o.Source = &sidecar.FileSource{Path: bundleFile, Logger: log}
	case serverURL != "":
		ca := []byte(os.Getenv("KAP_SERVER_CA"))
		if serverCA != "" {
			var err error
			if ca, err = os.ReadFile(serverCA); err != nil {
				return fmt.Errorf("reading server certificate authority: %w", err)
			}
		}
		o.Source = &sidecar.ServerSource{URL: serverURL, TokenFile: tokenFile, CA: ca, Logger: log}
		leases, err := sidecar.NewLeaseClient(serverURL, tokenFile, ca)
		if err != nil {
			return err
		}
		o.Budgets = budget.NewManager(leases, log)
		tokens, err := sidecar.NewTokenClient(serverURL, tokenFile, ca)
		if err != nil {
			return err
		}
		o.IdentityTokens = tokens
		if o.Callers, err = sidecar.NewCallerVerifier(serverURL, ca); err != nil {
			return err
		}
		if o.Approvals, err = sidecar.NewApprovalClient(serverURL, tokenFile, ca); err != nil {
			return err
		}
		if o.Tasks, err = sidecar.NewTaskClient(serverURL, tokenFile, ca, log); err != nil {
			return err
		}
		if sendEvents {
			var err error
			sink, err = sidecar.NewServerSink(sidecar.ServerSinkOptions{URL: serverURL, TokenFile: tokenFile, CA: ca, Logger: log})
			if err != nil {
				return err
			}
			o.Sink = event.Sinks{event.LogSink{Logger: log}, sink}
			o.StepBuffer = sink
		}
		if reporter, err = sidecar.NewViolationReporter(serverURL, ca, tokenFile, log); err != nil {
			return err
		}
	default:
		return fmt.Errorf("one of --server-url or --bundle-file is required")
	}
	if raw := os.Getenv("KAP_PROBES"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &o.Probes); err != nil {
			return fmt.Errorf("invalid KAP_PROBES: %w", err)
		}
	}
	o.Logger = log
	o.Identity = proxy.Identity{
		Namespace: os.Getenv("POD_NAMESPACE"),
		Pod:       os.Getenv("POD_NAME"),
		PodUID:    os.Getenv("POD_UID"),
	}

	s, err := sidecar.New(o)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	// Background workers outlive the sidecar's listeners: budget leases are
	// released with the final consumption, and events emitted during
	// shutdown, such as the end of a task's run, are still sent.
	workers, stopWorkers := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	if o.Budgets != nil {
		wg.Go(func() { o.Budgets.Run(workers) })
	}
	if sink != nil {
		wg.Go(func() { sink.Run(workers) })
	}
	if detect && o.OutboundAddr != "" {
		if d := bypassDetector(s, reporter, log); d != nil {
			wg.Go(func() { d.Run(workers) })
		}
	}
	err = s.Run(ctx)
	stopWorkers()
	wg.Wait()
	return err
}

// bypassDetector returns the detector of sockets that other containers open
// as the sidecar's user, or nil if the sidecar runs as root, whose traffic
// the redirection rules do not exempt.
func bypassDetector(s *sidecar.Sidecar, reporter *sidecar.ViolationReporter, log *slog.Logger) *sidecar.BypassDetector {
	uid := os.Getuid()
	if uid <= 0 {
		log.Warn("detection of traffic around the sidecar is disabled: the sidecar runs as root")
		return nil
	}
	return &sidecar.BypassDetector{
		UID:    uint32(uid),
		Logger: log,
		Detected: func(ctx context.Context, sockets []sidecar.Socket) {
			msg := fmt.Sprintf("a container of the pod runs as the sidecar's user %d and opened %d socket(s) around the sidecar, the first %s",
				uid, len(sockets), sockets[0])
			log.Error("traffic around the sidecar detected; denying every further request", "sockets", sockets)
			s.Proxy().Lockdown(msg)
			if reporter != nil {
				go reporter.Report(ctx, sidecar.Violation{Kind: sidecar.ViolationBypass, Message: msg, Sockets: sockets})
			}
		},
	}
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
