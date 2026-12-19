package egress

import (
	"bytes"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"testing"
	"time"
)

// clientHello captures the first TLS record a real Go TLS client sends.
func clientHello(t *testing.T, serverName string) []byte {
	t.Helper()
	client, server := net.Pipe()
	defer server.Close()
	go func() {
		conn := tls.Client(client, &tls.Config{ServerName: serverName, InsecureSkipVerify: serverName == ""}) //nolint:gosec // never completes a handshake
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		_ = conn.Handshake()
		_ = client.Close()
	}()
	_ = server.SetDeadline(time.Now().Add(5 * time.Second))
	consumed, _, err := ReadClientHello(server)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("capturing ClientHello: %v", err)
	}
	return consumed
}

func TestReadClientHello(t *testing.T) {
	hello := clientHello(t, "api.example.com")
	consumed, name, err := ReadClientHello(bytes.NewReader(append(hello, "trailing"...)))
	if err != nil {
		t.Fatal(err)
	}
	if name != "api.example.com" {
		t.Errorf("server name = %q", name)
	}
	if !bytes.Equal(consumed, hello) {
		t.Error("consumed bytes differ from the record")
	}
}

func TestReadClientHelloWithoutSNI(t *testing.T) {
	hello := clientHello(t, "")
	_, name, err := ReadClientHello(bytes.NewReader(hello))
	if err != nil || name != "" {
		t.Errorf("ReadClientHello() = %q, %v", name, err)
	}
}

func TestReadClientHelloRejectsOtherProtocols(t *testing.T) {
	consumed, _, err := ReadClientHello(bytes.NewReader([]byte("GET / HTTP/1.1\r\nHost: x\r\n\r\n")))
	if !errors.Is(err, ErrNotTLS) {
		t.Errorf("error = %v, want ErrNotTLS", err)
	}
	if string(consumed) != "GET /" {
		t.Errorf("consumed = %q", consumed)
	}
}

func TestReadClientHelloMalformed(t *testing.T) {
	hello := clientHello(t, "api.example.com")
	for _, cut := range []int{3, 10, 60, len(hello) - 5} {
		truncated := append([]byte(nil), hello[:cut]...)
		if cut > 5 {
			// Fix the record length so that the truncation is inside the handshake.
			truncated[3], truncated[4] = byte((cut-5)>>8), byte(cut-5)
		}
		if _, name, err := ReadClientHello(bytes.NewReader(truncated)); err == nil && name == "api.example.com" {
			t.Errorf("truncated hello at %d parsed successfully", cut)
		}
	}
	bad := append([]byte(nil), hello...)
	bad[5] = 0x02 // ServerHello
	if _, _, err := ReadClientHello(bytes.NewReader(bad)); err == nil {
		t.Error("non-ClientHello handshake accepted")
	}
}

func TestLooksLikeHTTP(t *testing.T) {
	for in, want := range map[string]bool{
		"GET / HTTP/1.1": true,
		"POST /v1":       true,
		"PO":             true,
		"OPTIONS *":      true,
		"\x16\x03\x01":   false,
		"SSH-2.0":        false,
		"GETX":           false,
		"":               false,
	} {
		if got := LooksLikeHTTP([]byte(in)); got != want {
			t.Errorf("LooksLikeHTTP(%q) = %v, want %v", in, got, want)
		}
	}
}
