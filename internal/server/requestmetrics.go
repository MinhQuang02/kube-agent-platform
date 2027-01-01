package server

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// requestMetrics measures the requests that the server answers.
type requestMetrics struct {
	requests *prometheus.CounterVec
	duration *prometheus.HistogramVec
	sidecars prometheus.Gauge
}

func newRequestMetrics(reg prometheus.Registerer) *requestMetrics {
	m := &requestMetrics{
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kap_server_requests_total",
			Help: "Requests answered by the server by route and status code.",
		}, []string{"route", "code"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "kap_server_request_duration_seconds",
			Help:    "Duration of the server's requests by route, without requests that wait for a change.",
			Buckets: []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30},
		}, []string{"route"}),
		sidecars: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "kap_server_connected_sidecars",
			Help: "Sidecars that wait for a change of their configuration.",
		}),
	}
	reg.MustRegister(m.requests, m.duration, m.sidecars)
	return m
}

// instrument measures the requests that mux serves. The patterns of the mux are the
// routes, so that names in paths do not add time series.
func (m *requestMetrics) instrument(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == ConfigPath {
			m.sidecars.Inc()
			defer m.sidecars.Dec()
		}
		start := time.Now()
		recorder := &statusRecorder{ResponseWriter: w}
		mux.ServeHTTP(recorder, r)

		route := r.Pattern
		if _, path, ok := strings.Cut(route, " "); ok {
			route = path
		}
		if route == "" {
			route = "unknown"
		}
		if recorder.code == 0 {
			recorder.code = http.StatusOK
			if r.Context().Err() != nil {
				recorder.code = statusClientClosedRequest
			}
		}
		m.requests.WithLabelValues(route, strconv.Itoa(recorder.code)).Inc()
		if !r.URL.Query().Has("wait") {
			m.duration.WithLabelValues(route).Observe(time.Since(start).Seconds())
		}
	})
}

// statusClientClosedRequest reports requests whose client left before the response.
const statusClientClosedRequest = 499

// statusRecorder remembers the status code of a response.
type statusRecorder struct {
	http.ResponseWriter
	code int
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.code == 0 {
		s.code = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if s.code == 0 {
		s.code = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the original writer.
func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }
