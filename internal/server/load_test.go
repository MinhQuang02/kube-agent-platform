package server

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sync/singleflight"
	authenticationv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

func TestSharedCallsTheAPIOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var g singleflight.Group
		var calls atomic.Int32
		call := func(ctx context.Context) (int, error) {
			return shared(ctx, &g, "key", func(ctx context.Context) (int, error) {
				calls.Add(1)
				select {
				case <-time.After(time.Second):
					return 7, nil
				case <-ctx.Done():
					return 0, ctx.Err()
				}
			})
		}
		// The caller that makes the call leaves before the response.
		first, leave := context.WithCancel(t.Context())
		go func() {
			if _, err := call(first); !errors.Is(err, context.Canceled) {
				t.Errorf("error of the caller that left = %v", err)
			}
		}()
		synctest.Wait()
		var wg sync.WaitGroup
		for range 10 {
			wg.Go(func() {
				if v, err := call(t.Context()); v != 7 || err != nil {
					t.Errorf("shared() = %d, %v", v, err)
				}
			})
		}
		synctest.Wait()
		leave()
		wg.Wait()
		if n := calls.Load(); n != 1 {
			t.Errorf("the API was called %d times", n)
		}
	})
}

// pausedReviews delays every review until the channel is closed.
type pausedReviews struct {
	fakeReviews
	proceed chan struct{}
}

func (p *pausedReviews) Create(ctx context.Context, r *authenticationv1.TokenReview, o metav1.CreateOptions) (*authenticationv1.TokenReview, error) {
	<-p.proceed
	return p.fakeReviews.Create(ctx, r, o)
}

func TestConcurrentRequestsShareATokenReview(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reviews := &pausedReviews{proceed: make(chan struct{}), fakeReviews: fakeReviews{statuses: map[string]authenticationv1.TokenReviewStatus{
			"good": boundStatus("team-a", "sa", "p", "u"), "bad": {Error: "token expired"},
		}}}
		a := &TokenReviewAuthenticator{Reviews: reviews, Audience: "kap-server"}
		var wg sync.WaitGroup
		for range 5 {
			wg.Go(func() {
				if c, err := a.Authenticate(t.Context(), "good"); err != nil || c.PodName != "p" {
					t.Errorf("Authenticate(good) = %+v, %v", c, err)
				}
			})
			wg.Go(func() {
				if _, err := a.Authenticate(t.Context(), "bad"); !errors.Is(err, ErrUnauthenticated) {
					t.Errorf("Authenticate(bad) = %v", err)
				}
			})
		}
		synctest.Wait()
		close(reviews.proceed)
		wg.Wait()
		if n := reviews.calls.Load(); n != 2 {
			t.Errorf("two tokens were reviewed %d times", n)
		}
	})
}

func TestTokenCacheEviction(t *testing.T) {
	now := time.Now()
	fill := func(expires func(i int) time.Time) *TokenReviewAuthenticator {
		a := &TokenReviewAuthenticator{cache: map[[sha256.Size]byte]cachedCaller{}}
		for i := range maxCachedTokens {
			a.cache[sha256.Sum256(fmt.Append(nil, i))] = cachedCaller{expires: expires(i)}
		}
		return a
	}
	a := fill(func(i int) time.Time { return now.Add(time.Duration(i%2*2-1) * time.Second) })
	if a.evict(now); len(a.cache) != maxCachedTokens/2 {
		t.Errorf("%d of %d callers remain, want those that did not expire", len(a.cache), maxCachedTokens)
	}
	a = fill(func(int) time.Time { return now.Add(time.Second) })
	if a.evict(now); len(a.cache) != maxCachedTokens-1 {
		t.Errorf("%d of %d callers remain, want room for one", len(a.cache), maxCachedTokens)
	}
}

// pausedRecorder holds batches until the channel is closed, and counts the largest
// number of them.
type pausedRecorder struct {
	proceed       chan struct{}
	holding, most atomic.Int32
}

func (p *pausedRecorder) Record(context.Context, []event.Step) error {
	p.most.Store(max(p.most.Load(), p.holding.Add(1)))
	defer p.holding.Add(-1)
	<-p.proceed
	return nil
}

func TestEventsHandlerBoundsBatchesInFlight(t *testing.T) {
	h, _ := newEventsHandler(t)
	synctest.Test(t, func(t *testing.T) {
		recorder := &pausedRecorder{proceed: make(chan struct{})}
		h.Recorder = recorder
		batch := "[]" + strings.Repeat(" ", maxEventsBody-2)
		codes := make(chan int, 6)
		for range 6 {
			go func() { codes <- postEvents(h, "agent", batch).Code }()
		}
		synctest.Wait()
		if n := recorder.holding.Load(); n != maxEventsInFlight/maxEventsBody {
			t.Errorf("%d batches are recorded at the same time", n)
		}
		// Those that wait for too long are sent again later.
		time.Sleep(maxEventsWait)
		for range 2 {
			if c := <-codes; c != http.StatusServiceUnavailable {
				t.Errorf("status of a waiting batch = %d", c)
			}
		}
		close(recorder.proceed)
		for range 4 {
			if c := <-codes; c != http.StatusAccepted {
				t.Errorf("status of an admitted batch = %d", c)
			}
		}
		if c := postEvents(h, "agent", "[]").Code; c != http.StatusAccepted {
			t.Errorf("status after the others completed = %d", c)
		}
	})
	if c := postEvents(h, "agent", "[]"+strings.Repeat(" ", maxEventsBody)).Code; c != http.StatusRequestEntityTooLarge {
		t.Errorf("status of a batch that is too large = %d", c)
	}
}

func TestExpiredConnectionsAreReplaced(t *testing.T) {
	const maxAge = 200 * time.Millisecond
	release := make(chan struct{})
	srv := httptest.NewUnstartedServer(limitConnectionAge(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/wait" {
			<-release
		}
		_, _ = io.WriteString(w, r.RemoteAddr)
	})))
	srv.EnableHTTP2 = true
	srv.Config.ConnContext = expireConnection(maxAge)
	var connections atomic.Int32
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			connections.Add(1)
		}
	}
	srv.StartTLS()
	defer srv.Close()
	get := func(path string) string {
		resp, err := srv.Client().Get(srv.URL + path)
		if err != nil {
			t.Error(err)
			return ""
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.ProtoMajor != 2 {
			t.Errorf("%s over %s: %v", path, resp.Proto, err)
		}
		return string(body)
	}
	first := get("/")
	waiting := make(chan string)
	go func() { waiting <- get("/wait") }()
	time.Sleep(maxAge)
	get("/") // the last response on the connection
	if second := get("/"); second == first {
		t.Errorf("the expired connection %s is still used", first)
	}
	close(release)
	if addr := <-waiting; addr != first {
		t.Errorf("the request in progress was answered on %s, want %s", addr, first)
	}
	if n := connections.Load(); n != 2 {
		t.Errorf("the client used %d connections, want 2", n)
	}
}
