package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestRequestMetrics(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reg := prometheus.NewRegistry()
		mux := http.NewServeMux()
		mux.HandleFunc("GET /agents/{agent}", func(w http.ResponseWriter, r *http.Request) {
			if r.PathValue("agent") == "missing" {
				http.Error(w, "not found", http.StatusNotFound)
				return
			}
			_, _ = w.Write([]byte("ok"))
		})
		mux.HandleFunc(ConfigPath, func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		})
		h := newRequestMetrics(reg).instrument(mux)
		serve := func(ctx context.Context, path string) {
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil))
		}
		for _, path := range []string{"/agents/a", "/agents/b", "/agents/missing", "/elsewhere"} {
			serve(t.Context(), path)
		}
		ctx, leave := context.WithCancel(t.Context())
		for range 2 {
			go serve(ctx, ConfigPath+"?wait=30s")
		}
		synctest.Wait()
		waiting := `
# HELP kap_server_connected_sidecars Sidecars that wait for a change of their configuration.
# TYPE kap_server_connected_sidecars gauge
kap_server_connected_sidecars 2
`
		if err := testutil.GatherAndCompare(reg, strings.NewReader(waiting), "kap_server_connected_sidecars"); err != nil {
			t.Error(err)
		}
		leave()
		synctest.Wait()
		want := strings.Replace(waiting, "sidecars 2", "sidecars 0", 1) + `
# HELP kap_server_requests_total Requests answered by the server by route and status code.
# TYPE kap_server_requests_total counter
kap_server_requests_total{code="200",route="/agents/{agent}"} 2
kap_server_requests_total{code="404",route="/agents/{agent}"} 1
kap_server_requests_total{code="404",route="unknown"} 1
kap_server_requests_total{code="499",route="/v1/sidecar/config"} 2
`
		if err := testutil.GatherAndCompare(reg, strings.NewReader(want), "kap_server_connected_sidecars", "kap_server_requests_total"); err != nil {
			t.Error(err)
		}
		// Requests that wait are not part of the latency.
		if n := testutil.CollectAndCount(reg, "kap_server_request_duration_seconds"); n != 2 {
			t.Errorf("the duration of %d routes is reported, want 2", n)
		}
	})
}
