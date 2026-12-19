package intercept

import (
	"bufio"
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"strconv"
	"time"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/proxy"
)

// Authorizer decides whether the agent may connect to a host.
type Authorizer interface {
	AuthorizeEgress(h http.Header, host string, port int) event.Decision
}

// Outbound receives the pod's outbound connections and relays those to
// authorized hosts.
//
// The host of a connection is the server name of a TLS ClientHello or the Host
// header of each plain HTTP request. Connections of other protocols, and TLS
// connections without a server name, are authorized by their destination IP
// address. Authorized TLS connections are dialed by server name rather than by
// the original destination address, so that a forged server name cannot reach
// a different host.
type Outbound struct {
	Authorizer Authorizer
	// Destination returns the original destination of a connection. Defaults
	// to OriginalDestination.
	Destination DestinationFunc
	// Dial opens upstream connections. Defaults to a net.Dialer.
	Dial   DialFunc
	Logger *slog.Logger
	// ProtocolTimeout bounds the wait for the client's first bytes. Clients of
	// server-first protocols send nothing, so their connections are treated as
	// opaque when it expires. Defaults to one second.
	ProtocolTimeout time.Duration
	// HandshakeTimeout bounds the time to receive a complete ClientHello.
	HandshakeTimeout time.Duration
}

func (o *Outbound) defaults() {
	if o.Destination == nil {
		o.Destination = OriginalDestination
	}
	if o.Dial == nil {
		o.Dial = defaultDialer()
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.ProtocolTimeout <= 0 {
		o.ProtocolTimeout = defaultProtocolTimeout
	}
	if o.HandshakeTimeout <= 0 {
		o.HandshakeTimeout = defaultHandshakeTimeout
	}
}

// Serve accepts connections from l until ctx is canceled.
func (o *Outbound) Serve(ctx context.Context, l net.Listener) error {
	o.defaults()
	httpConns := newConnListener(l.Addr())
	srv := &http.Server{
		Handler:           o.httpHandler(),
		ConnContext:       connContext,
		ReadHeaderTimeout: o.HandshakeTimeout,
		ErrorLog:          slog.NewLogLogger(o.Logger.Handler(), slog.LevelDebug),
	}
	go func() { _ = srv.Serve(httpConns) }()
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()
	return acceptLoop(ctx, l, o.Logger, func(c net.Conn) { o.handle(ctx, c, httpConns) })
}

func (o *Outbound) handle(ctx context.Context, raw net.Conn, httpConns *connListener) {
	dst, err := o.Destination(raw)
	if err != nil || dst.String() == raw.LocalAddr().String() {
		// The connection was not redirected: refuse direct use of the listener.
		_ = raw.Close()
		return
	}
	c := &conn{Conn: raw, r: bufio.NewReaderSize(raw, peekBufferSize), dst: dst}
	proto, serverName, err := detect(c, o.ProtocolTimeout, o.HandshakeTimeout)
	if err != nil {
		_ = raw.Close()
		return
	}
	if proto == ProtocolHTTP {
		if !httpConns.push(c) {
			_ = raw.Close()
		}
		return
	}
	defer func() { _ = raw.Close() }()

	host, address := dst.Addr().Unmap().String(), dst.String()
	if proto == ProtocolTLS && serverName != "" {
		host = serverName
		address = net.JoinHostPort(serverName, strconv.Itoa(int(dst.Port())))
	}
	if d := o.Authorizer.AuthorizeEgress(nil, host, int(dst.Port())); !d.Allowed {
		o.Logger.Debug("egress denied", "host", host, "port", dst.Port(), "reason", d.Reason)
		return
	}
	upstream, err := o.Dial(ctx, "tcp", address)
	if err != nil {
		o.Logger.Debug("egress dial failed", "address", address, "error", err)
		return
	}
	defer func() { _ = upstream.Close() }()
	splice(c, upstream)
}

// httpHandler authorizes each plain HTTP request by its Host header and relays
// it to that host on the original destination port.
func (o *Outbound) httpHandler() http.Handler {
	transport := &http.Transport{
		DialContext:           o.Dial,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
		ResponseHeaderTimeout: 0,
	}
	rp := &httputil.ReverseProxy{
		Transport:     transport,
		FlushInterval: -1,
		Rewrite: func(pr *httputil.ProxyRequest) {
			target := pr.In.Context().Value(upstreamKey{}).(string)
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = target
			pr.Out.Host = pr.In.Host
			pr.Out.Header.Del(proxy.HeaderRunID)
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			o.Logger.Debug("egress request failed", "error", err)
			http.Error(w, "the destination could not be reached", http.StatusBadGateway)
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dst, ok := destination(r.Context())
		if !ok {
			http.Error(w, "unknown destination", http.StatusInternalServerError)
			return
		}
		if r.Method == http.MethodConnect {
			http.Error(w, "CONNECT is not supported on redirected connections", http.StatusMethodNotAllowed)
			return
		}
		host, port := r.Host, int(dst.Port())
		if h, p, err := net.SplitHostPort(r.Host); err == nil {
			host = h
			if n, err := strconv.Atoi(p); err == nil {
				port = n
			}
		}
		if host == "" {
			host = dst.Addr().Unmap().String()
		}
		if d := o.Authorizer.AuthorizeEgress(r.Header, host, port); !d.Allowed {
			w.Header().Set("X-Kap-Error", "kap_denied")
			http.Error(w, "The platform denied egress to "+host+": "+d.Reason, http.StatusForbidden)
			return
		}
		target := net.JoinHostPort(host, strconv.Itoa(port))
		rp.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), upstreamKey{}, target)))
	})
}

type upstreamKey struct{}
