package store

import (
	"context"
	"io"
	"net"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func fastRetries(t *testing.T) {
	t.Helper()
	old := connectRetryInterval
	connectRetryInterval = 20 * time.Millisecond
	t.Cleanup(func() { connectRetryInterval = old })
}

// closedAddress returns a local address on which nothing listens.
func closedAddress(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return addr
}

func TestOpenGivesUpWhenTheContextEnds(t *testing.T) {
	fastRetries(t)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := Open(ctx, Options{URL: "postgres://kap:kap@" + closedAddress(t) + "/kap?sslmode=disable&connect_timeout=1"})
	if err == nil || !strings.Contains(err.Error(), "connecting to the database") {
		t.Fatalf("Open() error = %v", err)
	}
	if elapsed := time.Since(start); elapsed < 250*time.Millisecond {
		t.Errorf("Open gave up after %v instead of retrying until the context ended", elapsed)
	}
}

func TestOpenWaitsForTheDatabase(t *testing.T) {
	base := os.Getenv("KAP_TEST_DATABASE_URL")
	if base == "" {
		t.Skip("KAP_TEST_DATABASE_URL is not set")
	}
	fastRetries(t)
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	upstream := u.Host
	// The proxy starts listening only after the first attempts failed.
	addr := closedAddress(t)
	go func() {
		time.Sleep(300 * time.Millisecond)
		l, err := net.Listen("tcp", addr)
		if err != nil {
			t.Error(err)
			return
		}
		t.Cleanup(func() { _ = l.Close() })
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go proxy(c, upstream)
		}
	}()
	u.Host = addr
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := Open(ctx, Options{URL: u.String()})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
}

func TestOpenFailsFastOnAuthenticationErrors(t *testing.T) {
	base := os.Getenv("KAP_TEST_DATABASE_URL")
	if base == "" {
		t.Skip("KAP_TEST_DATABASE_URL is not set")
	}
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(u.User.Username(), "wrong-password")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	start := time.Now()
	if _, err := Open(ctx, Options{URL: u.String()}); err == nil {
		t.Fatal("Open succeeded with a wrong password")
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Errorf("Open retried an authentication failure for %v", elapsed)
	}
}

func proxy(c net.Conn, upstream string) {
	defer func() { _ = c.Close() }()
	u, err := net.Dial("tcp", upstream)
	if err != nil {
		return
	}
	defer func() { _ = u.Close() }()
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(u, c); done <- struct{}{} }()
	go func() { _, _ = io.Copy(c, u); done <- struct{}{} }()
	<-done
}
