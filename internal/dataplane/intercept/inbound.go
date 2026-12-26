package intercept

import (
	"bufio"
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"time"
)

// Inbound receives the pod's redirected inbound connections and relays them to
// the agent on the original destination port. Plain HTTP requests pass through
// a handler, which attributes them to runs; other protocols are relayed
// unchanged.
type Inbound struct {
	// Handler returns the handler of HTTP requests addressed to target.
	Handler func(target *url.URL) http.Handler
	// Destination returns the original destination of a connection. Defaults
	// to OriginalDestination.
	Destination DestinationFunc
	// Dial opens connections to the agent. Defaults to a net.Dialer.
	Dial DialFunc
	// AgentAddress is the address the agent is reached at. Defaults to the
	// loopback address of the destination's family.
	AgentAddress netip.Addr
	Logger       *slog.Logger
	// ProtocolTimeout bounds the wait for the client's first bytes.
	ProtocolTimeout time.Duration
	// HandshakeTimeout bounds the time to receive request headers.
	HandshakeTimeout time.Duration
	// ReservedPorts are the sidecar's own ports. Inbound connections to them
	// are refused, so that clients outside the pod cannot reach the explicit
	// proxy, which acts with the agent's credentials, through the relay.
	ReservedPorts []uint16
	// RelayOpaque reports whether connections of protocols other than HTTP are
	// relayed. Defaults to relaying them.
	RelayOpaque func() bool
}

func (in *Inbound) defaults() {
	if in.Destination == nil {
		in.Destination = OriginalDestination
	}
	if in.Dial == nil {
		in.Dial = defaultDialer()
	}
	if in.Logger == nil {
		in.Logger = slog.Default()
	}
	if in.ProtocolTimeout <= 0 {
		in.ProtocolTimeout = defaultProtocolTimeout
	}
	if in.HandshakeTimeout <= 0 {
		in.HandshakeTimeout = defaultHandshakeTimeout
	}
}

// Serve accepts connections from l until ctx is canceled.
func (in *Inbound) Serve(ctx context.Context, l net.Listener) error {
	in.defaults()
	httpConns := newConnListener(l.Addr())
	srv := &http.Server{
		Handler:           in.httpHandler(),
		ConnContext:       connContext,
		ReadHeaderTimeout: in.HandshakeTimeout,
		ErrorLog:          slog.NewLogLogger(in.Logger.Handler(), slog.LevelDebug),
	}
	go func() { _ = srv.Serve(httpConns) }()
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()
	return acceptLoop(ctx, l, in.Logger, func(c net.Conn) { in.handle(ctx, c, httpConns) })
}

func (in *Inbound) agentAddress(dst netip.AddrPort) string {
	addr := in.AgentAddress
	if !addr.IsValid() {
		addr = netip.AddrFrom4([4]byte{127, 0, 0, 1})
		if dst.Addr().Is6() && !dst.Addr().Is4In6() {
			addr = netip.IPv6Loopback()
		}
	}
	return net.JoinHostPort(addr.String(), strconv.Itoa(int(dst.Port())))
}

func (in *Inbound) handle(ctx context.Context, raw net.Conn, httpConns *connListener) {
	dst, err := in.Destination(raw)
	if err != nil || slices.Contains(in.ReservedPorts, dst.Port()) {
		_ = raw.Close()
		return
	}
	c := &conn{Conn: raw, r: bufio.NewReaderSize(raw, peekBufferSize), dst: dst}
	proto, _, err := detect(c, in.ProtocolTimeout, in.HandshakeTimeout)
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
	if in.RelayOpaque != nil && !in.RelayOpaque() {
		in.Logger.Debug("refused an inbound connection of a protocol other than HTTP", "port", dst.Port())
		return
	}
	upstream, err := in.Dial(ctx, "tcp", in.agentAddress(dst))
	if err != nil {
		in.Logger.Debug("connecting to the agent failed", "port", dst.Port(), "error", err)
		return
	}
	defer func() { _ = upstream.Close() }()
	splice(c, upstream)
}

func (in *Inbound) httpHandler() http.Handler {
	var handlers sync.Map // agent address to handler
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dst, ok := destination(r.Context())
		if !ok {
			http.Error(w, "unknown destination", http.StatusInternalServerError)
			return
		}
		addr := in.agentAddress(dst)
		h, ok := handlers.Load(addr)
		if !ok {
			h, _ = handlers.LoadOrStore(addr, in.Handler(&url.URL{Scheme: "http", Host: addr}))
		}
		h.(http.Handler).ServeHTTP(w, r)
	})
}
