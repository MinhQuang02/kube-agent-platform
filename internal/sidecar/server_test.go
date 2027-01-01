package sidecar

import (
	"context"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/budget"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

func testServer(t *testing.T, srv *httptest.Server, tokenFile string) *Server {
	t.Helper()
	s, err := NewServer(srv.URL+"/", tokenFile, caPEM(srv))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func caPEM(srv *httptest.Server) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
}

func TestNewServerRejectsInsecureConfiguration(t *testing.T) {
	for _, tt := range []struct {
		url string
		ca  []byte
	}{
		{url: "http://kap-server.kap-system.svc"},
		{url: "not a url"},
		{url: "https://kap-server.kap-system.svc", ca: []byte("not pem")},
	} {
		if _, err := NewServer(tt.url, "token", tt.ca); err == nil {
			t.Errorf("NewServer(%q, %q) succeeded", tt.url, tt.ca)
		}
	}
}

// newHTTP2Server returns a server that answers long polls after they were
// canceled, and all other requests at once.
func newHTTP2Server(t *testing.T) (srv *httptest.Server, connections *atomic.Int64, tokenFile string) {
	t.Helper()
	connections = &atomic.Int64{}
	srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		switch r.URL.Path {
		case ConfigPath:
			<-r.Context().Done()
		case LeasesPath:
			_, _ = io.WriteString(w, `{"grants":[]}`)
		case EventsPath:
			w.WriteHeader(http.StatusAccepted)
		}
	}))
	srv.EnableHTTP2 = true
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			connections.Add(1)
		}
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	tokenFile = filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("t"), 0o600); err != nil {
		t.Fatal(err)
	}
	return srv, connections, tokenFile
}

func TestClientsShareOneConnection(t *testing.T) {
	srv, connections, tokenFile := newHTTP2Server(t)
	s := testServer(t, srv, tokenFile)
	leases, sink := NewLeaseClient(s), NewServerSink(ServerSinkOptions{Server: s, FlushInterval: 10 * time.Millisecond})
	if _, err := leases.Lease(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	wg.Go(func() { (&ServerSource{Server: s}).Run(ctx, nil) })
	wg.Go(func() { sink.Run(ctx) })
	for range 20 {
		sink.Emit(event.Step{Kind: event.KindToolCall})
		if _, err := leases.Lease(ctx, []budget.Claim{{}}); err != nil {
			t.Error(err)
		}
	}
	waitFor(t, "the steps to be sent", func() bool { return sink.Buffered() == 0 })
	if n := connections.Load(); n != 1 {
		t.Errorf("the clients of a sidecar use %d connections, want 1", n)
	}
	cancel()
	wg.Wait()
}

// blackhole relays connections to a server until it is lost: from then on it
// neither relays nor closes the connections it has, like a failed node, and relays
// new ones to another server.
type blackhole struct {
	net.Listener
	lost chan struct{}
}

func newBlackhole(t *testing.T, target string) *blackhole {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	b := &blackhole{Listener: l, lost: make(chan struct{})}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			up, err := net.Dial("tcp", target)
			if err != nil {
				_ = c.Close()
				continue
			}
			lost := b.lost
			select {
			case <-lost:
				lost = nil // a connection to the server that remains
			default:
			}
			relay := func(dst, src net.Conn) {
				buf := make([]byte, 32<<10)
				for {
					n, err := src.Read(buf)
					select {
					case <-lost:
						return
					default:
					}
					if _, werr := dst.Write(buf[:n]); err != nil || werr != nil {
						_, _ = c.Close(), up.Close()
						return
					}
				}
			}
			go relay(up, c)
			go relay(c, up)
		}
	}()
	return b
}

func TestLostServerIsReplaced(t *testing.T) {
	srv, _, tokenFile := newHTTP2Server(t)
	proxy := newBlackhole(t, srv.Listener.Addr().String())
	s, err := NewServer("https://"+proxy.Addr().String(), tokenFile, caPEM(srv))
	if err != nil {
		t.Fatal(err)
	}
	s.transport.HTTP2.SendPingTimeout, s.transport.HTTP2.PingTimeout = 100*time.Millisecond, 100*time.Millisecond
	leases := NewLeaseClient(s)
	if _, err := leases.Lease(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	close(proxy.lost)
	start := time.Now()
	waitFor(t, "a connection to another server", func() bool {
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		_, err := leases.Lease(ctx, nil)
		return err == nil
	})
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("requests failed for %s after the server was lost", elapsed)
	}
}
