package server

import (
	"context"
	"math/rand/v2"
	"net"
	"net/http"
	"time"

	"golang.org/x/sync/singleflight"
)

const (
	// maxConnectionAge is how long a connection is used at most. Sidecars keep their
	// connection for as long as they run. Without a limit, all would stay with the
	// replica that started first after an update, and a new replica would get none.
	maxConnectionAge = 10 * time.Minute

	// maxStreamBuffer bounds what the server receives of a request before it reads
	// the body. It is less than the buffer of a connection, so that a batch of steps
	// that waits does not hold up the other requests of its sidecar.
	maxStreamBuffer     = 128 << 10
	maxConnectionBuffer = 512 << 10
)

// sharedCallTimeout bounds calls of the Kubernetes API that requests share.
const sharedCallTimeout = 10 * time.Second

// shared calls fn once for concurrent callers with the same key. After an outage or
// an update, all sidecars ask for the same things at the same time. A caller that
// leaves does not cancel the call of the others.
func shared[T any](ctx context.Context, g *singleflight.Group, key string, fn func(context.Context) (T, error)) (T, error) {
	result := g.DoChan(key, func() (any, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sharedCallTimeout)
		defer cancel()
		return fn(ctx)
	})
	var zero T
	select {
	case r := <-result:
		if r.Err != nil {
			return zero, r.Err
		}
		return r.Val.(T), nil
	case <-ctx.Done():
		return zero, ctx.Err()
	}
}

type connectionExpiryKey struct{}

// expireConnection is an http.Server.ConnContext that assigns each connection the
// time from which limitConnectionAge ends it. The times differ, so that sidecars that
// connected together do not reconnect together.
func expireConnection(maxAge time.Duration) func(context.Context, net.Conn) context.Context {
	return func(ctx context.Context, _ net.Conn) context.Context {
		return context.WithValue(ctx, connectionExpiryKey{}, time.Now().Add(maxAge/2+rand.N(maxAge/2)))
	}
}

// limitConnectionAge asks the clients of expired connections to use a new one. With
// HTTP/2, requests in progress are completed on the old connection.
func limitConnectionAge(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if expiry, ok := r.Context().Value(connectionExpiryKey{}).(time.Time); ok && time.Now().After(expiry) {
			w.Header().Set("Connection", "close")
		}
		h.ServeHTTP(w, r)
	})
}
