// Command console serves the Kube Agent Platform web console.
package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/MinhQuang02/kube-agent-platform/internal/certs"
	"github.com/MinhQuang02/kube-agent-platform/internal/console"
	"github.com/MinhQuang02/kube-agent-platform/internal/memlimit"
	"github.com/MinhQuang02/kube-agent-platform/internal/version"
	"github.com/MinhQuang02/kube-agent-platform/web"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run() error {
	var (
		addr, tlsCert, tlsKey string
		auth, sessionKeyFile  string
		kubeconfig, keysCM    string
		logLevel              string
		showVer               bool
		o                     console.Options
	)
	flag.StringVar(&addr, "bind-address", ":8080", "Address the console listens on.")
	flag.StringVar(&tlsCert, "tls-cert-file", "", "Certificate to serve HTTPS with; the console serves HTTP without one.")
	flag.StringVar(&tlsKey, "tls-key-file", "", "Private key of --tls-cert-file.")
	flag.StringVar(&auth, "auth", string(console.AuthToken),
		"How users authenticate: token, to sign in with a bearer token, or header, to take it from an authenticating proxy.")
	flag.StringVar(&sessionKeyFile, "session-key-file", "",
		"File of 32 random bytes that encrypt session cookies; replicas must share it. Defaults to a key generated at startup.")
	flag.DurationVar(&o.SessionTTL, "session-ttl", console.DefaultSessionTTL, "How long a sign-in lasts.")
	flag.BoolVar(&o.InsecureCookies, "insecure-cookies", false,
		"Allow session cookies over plain HTTP. Browsers accept secure cookies from http://localhost without it.")
	flag.StringVar(&kubeconfig, "kubeconfig", "",
		"Kubeconfig of the cluster, for running outside it. Its server is used for users' requests and its credentials for the console's own.")
	flag.StringVar(&keysCM, "audit-keys-configmap", "kap-system/"+certs.AuditPublicKeysConfigMapName,
		"ConfigMap, as namespace/name, that publishes the audit public keys.")
	flag.IntVar(&o.MaxAuditRecords, "max-audit-records", console.DefaultMaxAuditRecords, "Longest audit chain the console verifies.")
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

	cfg, err := restConfig(kubeconfig)
	if err != nil {
		return err
	}
	o.APIServer, o.Transport, err = userTransport(cfg)
	if err != nil {
		return err
	}
	o.Auth = console.AuthMode(auth)
	if o.Auth == console.AuthToken {
		if o.SessionKey, err = sessionKey(sessionKeyFile); err != nil {
			return err
		}
		if sessionKeyFile == "" {
			log.Warn("using a session key generated at startup: sessions end when the console restarts, and replicas do not share them")
		}
	}
	namespace, cmName, ok := strings.Cut(keysCM, "/")
	if !ok || namespace == "" || cmName == "" {
		return fmt.Errorf("invalid --audit-keys-configmap %q, expected namespace/name", keysCM)
	}
	clientset, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return err
	}
	o.AuditKeys = func(ctx context.Context) (map[string]ed25519.PublicKey, error) {
		cm, err := clientset.CoreV1().ConfigMaps(namespace).Get(ctx, cmName, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		return certs.ParseAuditPublicKeys(cm.Data)
	}
	o.Assets, o.Version, o.Logger = web.Assets(), version.String(), log
	srv, err := console.New(o)
	if err != nil {
		return err
	}

	httpServer := &http.Server{
		Addr:              addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	errs := make(chan error, 1)
	go func() {
		log.Info("serving the console", "version", version.String(), "address", addr, "auth", auth, "apiServer", o.APIServer.String())
		if tlsCert != "" {
			errs <- httpServer.ListenAndServeTLS(tlsCert, tlsKey)
		} else {
			errs <- httpServer.ListenAndServe()
		}
	}()
	select {
	case err := <-errs:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return httpServer.Shutdown(shutdown)
}

func restConfig(kubeconfig string) (*rest.Config, error) {
	if kubeconfig == "" {
		cfg, err := rest.InClusterConfig()
		if err != nil {
			return nil, fmt.Errorf("reading the in-cluster configuration (use --kubeconfig outside a cluster): %w", err)
		}
		return cfg, nil
	}
	return clientcmd.BuildConfigFromFlags("", kubeconfig)
}

// userTransport returns the API server's URL and a transport that trusts its
// certificate authority but carries none of the console's own credentials.
func userTransport(cfg *rest.Config) (*url.URL, http.RoundTripper, error) {
	host, err := url.Parse(cfg.Host)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid API server address %q: %w", cfg.Host, err)
	}
	if host.Scheme == "" {
		host.Scheme = "https"
	}
	anonymous := rest.AnonymousClientConfig(cfg)
	transport, err := rest.TransportFor(anonymous)
	if err != nil {
		return nil, nil, err
	}
	return host, transport, nil
}

func sessionKey(file string) ([]byte, error) {
	if file == "" {
		key := make([]byte, console.SessionKeySize)
		_, err := rand.Read(key)
		return key, err
	}
	key, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	if len(key) != console.SessionKeySize {
		return nil, fmt.Errorf("%s must hold exactly %d bytes, not %d", file, console.SessionKeySize, len(key))
	}
	return key, nil
}
