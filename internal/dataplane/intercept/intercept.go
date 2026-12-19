// Package intercept implements the transparent listeners of the sidecar that
// receive the pod's redirected TCP connections: outbound connections, which
// are authorized by destination host, and inbound connections, which are
// relayed to the agent.
package intercept

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/egress"
)

const (
	// peekBufferSize holds a TLS record of maximal size with its header.
	peekBufferSize = 5 + 1<<14 + 256

	defaultProtocolTimeout  = time.Second
	defaultHandshakeTimeout = 10 * time.Second
	defaultDialTimeout      = 10 * time.Second
)

// Protocol is the protocol detected on a connection.
type Protocol int

// Detected protocols.
const (
	// ProtocolOpaque is any protocol other than TLS and HTTP/1.x, including
	// protocols in which the server sends first.
	ProtocolOpaque Protocol = iota
	ProtocolTLS
	ProtocolHTTP
)

// DestinationFunc returns the original destination of a redirected connection.
type DestinationFunc func(net.Conn) (netip.AddrPort, error)

// DialFunc opens a connection.
type DialFunc func(ctx context.Context, network, address string) (net.Conn, error)

// OriginalDestination returns the destination of a connection redirected by
// iptables.
func OriginalDestination(c net.Conn) (netip.AddrPort, error) {
	tc, ok := c.(*net.TCPConn)
	if !ok {
		return netip.AddrPort{}, errors.New("not a TCP connection")
	}
	return egress.OriginalDestination(tc)
}

// conn is an accepted connection whose first bytes were read for protocol
// detection. Reads return the buffered bytes first.
type conn struct {
	net.Conn
	r   *bufio.Reader
	dst netip.AddrPort
}

func (c *conn) Read(p []byte) (int, error) { return c.r.Read(p) }

// detect reads the first bytes of a connection to identify its protocol. For
// TLS it also returns the server name from the ClientHello.
func detect(c *conn, protocolTimeout, handshakeTimeout time.Duration) (Protocol, string, error) {
	_ = c.SetReadDeadline(time.Now().Add(protocolTimeout))
	first, err := c.r.Peek(1)
	if err != nil {
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			_ = c.SetReadDeadline(time.Time{})
			return ProtocolOpaque, "", nil
		}
		return ProtocolOpaque, "", err
	}
	_ = c.SetReadDeadline(time.Now().Add(handshakeTimeout))
	defer func() { _ = c.SetReadDeadline(time.Time{}) }()

	if first[0] == 0x16 {
		header, err := c.r.Peek(5)
		if err != nil {
			return ProtocolOpaque, "", err
		}
		length := int(header[3])<<8 | int(header[4])
		record, err := c.r.Peek(min(5+length, peekBufferSize))
		if err != nil {
			return ProtocolOpaque, "", err
		}
		_, name, err := egress.ReadClientHello(bytes.NewReader(record))
		if err != nil {
			// Not a parsable ClientHello: treat the connection as opaque.
			return ProtocolOpaque, "", nil
		}
		return ProtocolTLS, name, nil
	}

	prefix, err := c.r.Peek(min(8, max(c.r.Buffered(), 1)))
	if err != nil {
		return ProtocolOpaque, "", err
	}
	if egress.LooksLikeHTTP(prefix) {
		return ProtocolHTTP, "", nil
	}
	return ProtocolOpaque, "", nil
}

// splice copies data between two connections in both directions until both
// directions are closed.
func splice(client *conn, upstream net.Conn) {
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(upstream, client)
		closeWrite(upstream)
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(client.Conn, upstream)
		closeWrite(client.Conn)
	}()
	wg.Wait()
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
		return
	}
	_ = c.Close()
}

// connListener hands connections that carry HTTP to an http.Server.
type connListener struct {
	addr   net.Addr
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newConnListener(addr net.Addr) *connListener {
	return &connListener{addr: addr, conns: make(chan net.Conn), closed: make(chan struct{})}
}

func (l *connListener) push(c net.Conn) bool {
	select {
	case l.conns <- c:
		return true
	case <-l.closed:
		return false
	}
}

func (l *connListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *connListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *connListener) Addr() net.Addr { return l.addr }

type dstKey struct{}

// destination returns the original destination of the connection a request
// arrived on.
func destination(ctx context.Context) (netip.AddrPort, bool) {
	dst, ok := ctx.Value(dstKey{}).(netip.AddrPort)
	return dst, ok
}

func connContext(ctx context.Context, c net.Conn) context.Context {
	if ic, ok := c.(*conn); ok {
		return context.WithValue(ctx, dstKey{}, ic.dst)
	}
	return ctx
}

// acceptLoop accepts connections until the listener is closed.
func acceptLoop(ctx context.Context, l net.Listener, log *slog.Logger, handle func(net.Conn)) error {
	go func() {
		<-ctx.Done()
		_ = l.Close()
	}()
	for {
		c, err := l.Accept()
		if err == nil {
			go handle(c)
			continue
		}
		if errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
			return nil //nolint:nilerr // closing the listener is how serving stops
		}
		var ne net.Error
		if !errors.As(err, &ne) || !ne.Timeout() {
			log.Error("accepting connection failed", "error", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func defaultDialer() DialFunc {
	d := &net.Dialer{Timeout: defaultDialTimeout, KeepAlive: 30 * time.Second}
	return d.DialContext
}
