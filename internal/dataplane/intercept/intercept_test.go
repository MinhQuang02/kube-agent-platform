package intercept

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

// fakeAuthorizer allows a fixed set of hosts and records every decision.
type fakeAuthorizer struct {
	allowed map[string]bool
	mu      sync.Mutex
	calls   []string
	headers []http.Header
}

func (a *fakeAuthorizer) AuthorizeEgress(h http.Header, host string, port int) event.Decision {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, net.JoinHostPort(host, strconv.Itoa(port)))
	a.headers = append(a.headers, h)
	if a.allowed[host] {
		return event.Decision{Allowed: true}
	}
	return event.Decision{Reason: "host " + host + " is not granted"}
}

func (a *fakeAuthorizer) recorded() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.calls...)
}

// router maps upstream addresses to test servers and records dialed addresses.
type router struct {
	mu     sync.Mutex
	routes map[string]string
	dialed []string
}

func (r *router) dial(ctx context.Context, network, address string) (net.Conn, error) {
	r.mu.Lock()
	r.dialed = append(r.dialed, address)
	target, ok := r.routes[address]
	r.mu.Unlock()
	if !ok {
		return nil, &net.OpError{Op: "dial", Net: network, Err: io.ErrUnexpectedEOF}
	}
	var d net.Dialer
	return d.DialContext(ctx, network, target)
}

func (r *router) dialedAddresses() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.dialed...)
}

func listen(t *testing.T) net.Listener {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func startOutbound(t *testing.T, dst netip.AddrPort, auth Authorizer, rt *router) string {
	t.Helper()
	l := listen(t)
	ctx, cancel := context.WithCancel(context.Background())
	o := &Outbound{
		Authorizer:      auth,
		Destination:     func(net.Conn) (netip.AddrPort, error) { return dst, nil },
		Dial:            rt.dial,
		ProtocolTimeout: 100 * time.Millisecond,
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = o.Serve(ctx, l)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return l.Addr().String()
}

// clientVia returns an HTTP client whose connections all go to addr, as if
// they had been redirected there.
func clientVia(addr string) *http.Client {
	return &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, network, addr)
			},
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // test servers use self-signed certificates
		},
	}
}

func TestOutboundTLSAllowed(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "hello over tls")
	}))
	defer upstream.Close()
	auth := &fakeAuthorizer{allowed: map[string]bool{"allowed.test": true}}
	rt := &router{routes: map[string]string{"allowed.test:443": upstream.Listener.Addr().String()}}
	// The original destination is some IP address; the server name decides.
	addr := startOutbound(t, netip.MustParseAddrPort("203.0.113.10:443"), auth, rt)

	resp, err := clientVia(addr).Get("https://allowed.test/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "hello over tls" {
		t.Errorf("body = %q", body)
	}
	if got := auth.recorded(); len(got) != 1 || got[0] != "allowed.test:443" {
		t.Errorf("authorized = %v", got)
	}
	if got := rt.dialedAddresses(); len(got) != 1 || got[0] != "allowed.test:443" {
		t.Errorf("dialed = %v, want the server name rather than the original address", got)
	}
}

func TestOutboundTLSDenied(t *testing.T) {
	auth := &fakeAuthorizer{}
	rt := &router{}
	addr := startOutbound(t, netip.MustParseAddrPort("203.0.113.10:443"), auth, rt)

	if resp, err := clientVia(addr).Get("https://denied.test/"); err == nil {
		_ = resp.Body.Close()
		t.Fatal("request to a denied host succeeded")
	}
	if got := auth.recorded(); len(got) != 1 || got[0] != "denied.test:443" {
		t.Errorf("authorized = %v", got)
	}
	if len(rt.dialedAddresses()) != 0 {
		t.Error("denied host was dialed")
	}
}

func TestOutboundHTTP(t *testing.T) {
	var gotHost, gotRun string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost, gotRun = r.Host, r.Header.Get("X-Kap-Run-Id")
		_, _ = io.WriteString(w, "plain "+r.URL.Path)
	}))
	defer upstream.Close()
	auth := &fakeAuthorizer{allowed: map[string]bool{"api.allowed.test": true}}
	rt := &router{routes: map[string]string{"api.allowed.test:8080": upstream.Listener.Addr().String()}}
	addr := startOutbound(t, netip.MustParseAddrPort("10.0.0.7:8080"), auth, rt)
	client := clientVia(addr)

	req, _ := http.NewRequest(http.MethodGet, "http://api.allowed.test:8080/data", nil)
	req.Header.Set("X-Kap-Run-Id", "run-1")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "plain /data" {
		t.Fatalf("response = %d %q", resp.StatusCode, body)
	}
	if gotHost != "api.allowed.test:8080" || gotRun != "" {
		t.Errorf("upstream saw Host %q and run header %q", gotHost, gotRun)
	}
	auth.mu.Lock()
	runHeader := auth.headers[0].Get("X-Kap-Run-Id")
	auth.mu.Unlock()
	if runHeader != "run-1" {
		t.Error("request headers were not passed to the authorizer")
	}

	// Every request on a kept-alive connection is authorized by its own host.
	resp, err = client.Get("http://other.test:8080/")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || resp.Header.Get("X-Kap-Error") != "kap_denied" {
		t.Errorf("denied request = %d", resp.StatusCode)
	}
	if got := auth.recorded(); len(got) != 2 || got[1] != "other.test:8080" {
		t.Errorf("authorized = %v", got)
	}
}

// serverFirst is a TCP server that sends a banner before reading.
func serverFirst(t *testing.T) string {
	t.Helper()
	l := listen(t)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_, _ = io.WriteString(c, "BANNER\n")
				buf := make([]byte, 16)
				n, _ := c.Read(buf)
				_, _ = c.Write(append([]byte("echo "), buf[:n]...))
			}()
		}
	}()
	t.Cleanup(func() { _ = l.Close() })
	return l.Addr().String()
}

func TestOutboundOpaque(t *testing.T) {
	backend := serverFirst(t)
	auth := &fakeAuthorizer{allowed: map[string]bool{"198.51.100.7": true}}
	rt := &router{routes: map[string]string{"198.51.100.7:5432": backend}}
	addr := startOutbound(t, netip.MustParseAddrPort("198.51.100.7:5432"), auth, rt)

	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 64)
	n, err := c.Read(buf)
	if err != nil || string(buf[:n]) != "BANNER\n" {
		t.Fatalf("read %q, %v", buf[:n], err)
	}
	_, _ = c.Write([]byte("ping"))
	n, _ = io.ReadFull(c, buf[:9])
	if string(buf[:n]) != "echo ping" {
		t.Errorf("read %q", buf[:n])
	}
	if got := auth.recorded(); len(got) != 1 || got[0] != "198.51.100.7:5432" {
		t.Errorf("authorized = %v", got)
	}
}

func TestOutboundOpaqueDenied(t *testing.T) {
	auth := &fakeAuthorizer{}
	addr := startOutbound(t, netip.MustParseAddrPort("198.51.100.7:22"), auth, &router{})
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, _ = c.Write([]byte("SSH-2.0-client\r\n"))
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if n, err := c.Read(make([]byte, 8)); err == nil {
		t.Errorf("read %d bytes from a denied connection", n)
	}
}

func TestOutboundRefusesDirectConnections(t *testing.T) {
	auth := &fakeAuthorizer{allowed: map[string]bool{"127.0.0.1": true}}
	l := listen(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	o := &Outbound{
		Authorizer: auth,
		// Without redirection the original destination is the listener itself.
		Destination: func(c net.Conn) (netip.AddrPort, error) { return netip.ParseAddrPort(c.LocalAddr().String()) },
		Dial:        (&router{}).dial,
	}
	go func() { _ = o.Serve(ctx, l) }()

	c, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Read(make([]byte, 1)); err == nil {
		t.Error("direct connection was accepted")
	}
	if len(auth.recorded()) != 0 {
		t.Error("direct connection was authorized")
	}
}

func TestInbound(t *testing.T) {
	agentHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "agent "+r.Header.Get("X-Test-Handler"))
	}))
	defer agentHTTP.Close()
	agentRaw := serverFirst(t)
	httpPort := netip.MustParseAddrPort(agentHTTP.Listener.Addr().String()).Port()
	rawPort := netip.MustParseAddrPort(agentRaw).Port()

	var targets sync.Map
	in := &Inbound{
		Handler: func(target *url.URL) http.Handler {
			targets.Store(target.Host, true)
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r.Header.Set("X-Test-Handler", "wrapped")
				resp, err := http.Get("http://" + target.Host + r.URL.Path)
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadGateway)
					return
				}
				defer resp.Body.Close()
				body, _ := io.ReadAll(resp.Body)
				_, _ = w.Write(append(body, " via handler"...))
			})
		},
		ProtocolTimeout: 100 * time.Millisecond,
	}

	// Each listener simulates connections redirected from a different port.
	serveWith := func(port uint16) string {
		l := listen(t)
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		in := *in
		in.Destination = func(net.Conn) (netip.AddrPort, error) {
			return netip.AddrPortFrom(netip.MustParseAddr("10.0.0.5"), port), nil
		}
		go func() { _ = in.Serve(ctx, l) }()
		return l.Addr().String()
	}

	resp, err := clientVia(serveWith(httpPort)).Get("http://10.0.0.5/work")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "agent  via handler" {
		t.Errorf("HTTP body = %q", body)
	}
	if _, ok := targets.Load(net.JoinHostPort("127.0.0.1", strconv.Itoa(int(httpPort)))); !ok {
		t.Error("handler was not created for the agent's loopback address")
	}

	c, err := net.Dial("tcp", serveWith(rawPort))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 7)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "BANNER\n" {
		t.Errorf("raw relay read %q, %v", buf, err)
	}
}

func TestInboundRefusesReservedPorts(t *testing.T) {
	called := false
	in := &Inbound{
		Handler: func(*url.URL) http.Handler {
			called = true
			return http.NotFoundHandler()
		},
		Destination:   func(net.Conn) (netip.AddrPort, error) { return netip.MustParseAddrPort("10.0.0.5:15000"), nil },
		ReservedPorts: []uint16{15000, 15001},
	}
	l := listen(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = in.Serve(ctx, l) }()

	c, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, _ = c.Write([]byte("GET / HTTP/1.1\r\nHost: x\r\n\r\n"))
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Read(make([]byte, 1)); err == nil {
		t.Error("connection to a reserved port was relayed")
	}
	if called {
		t.Error("handler created for a reserved port")
	}
}

func TestInboundRefusesOpaqueConnections(t *testing.T) {
	raw := serverFirst(t)
	var relay atomic.Bool
	in := &Inbound{
		Handler: func(*url.URL) http.Handler { return http.NotFoundHandler() },
		Destination: func(net.Conn) (netip.AddrPort, error) {
			return netip.AddrPortFrom(netip.MustParseAddr("10.0.0.5"), netip.MustParseAddrPort(raw).Port()), nil
		},
		RelayOpaque:     relay.Load,
		ProtocolTimeout: 50 * time.Millisecond,
	}
	l := listen(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = in.Serve(ctx, l) }()
	read := func() error {
		c, err := net.Dial("tcp", l.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, err = c.Read(make([]byte, 1))
		return err
	}
	if err := read(); err == nil {
		t.Error("an opaque connection was relayed")
	}
	relay.Store(true)
	if err := read(); err != nil {
		t.Errorf("an accepted connection was not relayed: %v", err)
	}
}
