package proxy

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// upgradingServer switches to the protocol that a request asks for and then
// answers whatever it receives, like servers that accept HTTP/2 upgrades.
func upgradingServer(t *testing.T) (string, <-chan string) {
	t.Helper()
	tunneled := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proto := r.Header.Get("Upgrade")
		if proto == "" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{}`)
			return
		}
		c, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = c.Close() }()
		_, _ = fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: %s\r\n\r\n", proto)
		_ = rw.Flush()
		line, _ := rw.ReadString('\n')
		tunneled <- strings.TrimSpace(line)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, tunneled
}

// A connection that switches protocols is a tunnel to the upstream server, in
// which the proxy sees no request.
func TestProtocolUpgradesAreNotRelayed(t *testing.T) {
	url, tunneled := upgradingServer(t)
	p, _ := newTestProxy(t, testBundle(url, url))
	srv := httptest.NewServer(p.Handler())
	defer srv.Close()

	for _, tt := range []struct{ name, method, path, body string }{
		{"tool stream", http.MethodGet, "/mcp/tickets", ""},
		{"tool message", http.MethodPost, "/mcp/tickets", `{"jsonrpc":"2.0","id":1,"method":"ping"}`},
		{"tool call", http.MethodPost, "/mcp/tickets", toolCall(1, "search_tickets", `{}`)},
		{"model list", http.MethodGet, "/llm/openai/models", ""},
		{"model call", http.MethodPost, "/llm/openai/chat/completions", `{"model":"gpt-5-mini","messages":[]}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c, err := net.Dial("tcp", srv.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = c.Close() }()
			_ = c.SetDeadline(time.Now().Add(5 * time.Second))
			_, _ = fmt.Fprintf(c, "%s %s HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: h2c\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s",
				tt.method, tt.path, len(tt.body), tt.body)
			resp, err := http.ReadResponse(bufio.NewReader(c), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != http.StatusSwitchingProtocols {
				return
			}
			_, _ = io.WriteString(c, "ungoverned request\n")
			t.Errorf("the connection became a tunnel; the upstream server received %q", <-tunneled)
		})
	}
}
