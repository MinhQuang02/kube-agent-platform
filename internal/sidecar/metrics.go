package sidecar

import (
	"fmt"
	"io"
	"strconv"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/version"
)

// writeMetrics writes the state of the sidecar in the text format of Prometheus.
// What the agent does is measured by the server, from the steps of all pods. These
// metrics describe the pod itself. They are written without a client library to
// keep the sidecar small, and name neither the agent nor the namespace, which the
// scraper knows from the pod.
func (s *Sidecar) writeMetrics(w io.Writer) {
	metric(w, "kap_sidecar_build_info", "gauge", "Version of the sidecar.",
		sample{labels: "{version=" + strconv.Quote(version.Version) + "}", value: 1})
	if b := s.opts.StepBuffer; b != nil {
		metric(w, "kap_sidecar_buffered_steps", "gauge", "Steps that wait for their delivery to the server.", sample{value: float64(b.Buffered())})
		metric(w, "kap_sidecar_lost_steps_total", "counter", "Steps that are missing from the records: the buffer was full, or the server rejected them.",
			sample{value: float64(b.Dropped())})
	}
	snap := s.proxy.Config()
	if snap == nil || snap.Agent.Mode != kapv1alpha1.AgentModeService {
		return
	}
	st := s.proxy.InboundStats()
	metric(w, "kap_sidecar_runs_in_progress", "gauge", "Runs that the pod works on.", sample{value: float64(st.Runs)})
	if st.MaxRuns > 0 {
		metric(w, "kap_sidecar_max_runs", "gauge", "Runs that the pod may work on at a time.", sample{value: float64(st.MaxRuns)})
	}
	metric(w, "kap_sidecar_waiting_requests", "gauge", "Requests that wait for the pod to finish a run.", sample{value: float64(st.Waiting)})
	metric(w, "kap_sidecar_request_wait_seconds", "summary", "Time that the requests given to the agent waited for the pod.",
		sample{suffix: "_sum", value: st.Waited.Seconds()}, sample{suffix: "_count", value: float64(st.Admitted)})
	metric(w, "kap_sidecar_requests_rejected_total", "counter", "Requests rejected because the pod works on as many runs as it may.",
		sample{labels: `{reason="timeout"}`, value: float64(st.TimedOut)}, sample{labels: `{reason="queue_full"}`, value: float64(st.Refused)})
}

type sample struct {
	suffix, labels string
	value          float64
}

func metric(w io.Writer, name, kind, help string, samples ...sample) {
	_, _ = fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, kind)
	for _, m := range samples {
		_, _ = fmt.Fprintf(w, "%s%s%s %s\n", name, m.suffix, m.labels, strconv.FormatFloat(m.value, 'g', -1, 64))
	}
}
