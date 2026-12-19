// Command sidecar runs the Kube Agent Platform data plane next to an agent.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/proxy"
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
	default:
		return fmt.Errorf("one of --server-url or --bundle-file is required")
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
	return s.Run(ctx)
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
