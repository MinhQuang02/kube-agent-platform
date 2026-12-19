package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/prometheus/client_golang/prometheus"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
)

// ViolationsPath is the path of the endpoint to which sidecars report
// breaches of their pod's isolation.
const ViolationsPath = "/v1/sidecar/violations"

const maxViolationBody = 64 << 10

// maxQuarantineReason bounds the reason that the server writes into an
// Agent's quarantine.
const maxQuarantineReason = 1024

// ReasonBypassDetected is the reason of the events about traffic around a
// sidecar.
const ReasonBypassDetected = "BypassDetected"

// violation is a report of a sidecar.
type violation struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
	Sockets []struct {
		Protocol string `json:"protocol"`
		Local    string `json:"local"`
		Remote   string `json:"remote"`
		State    string `json:"state"`
	} `json:"sockets"`
}

// ViolationsHandler receives reports of traffic around a sidecar: a container
// of the pod that runs as the sidecar's user reaches the network without
// passing the sidecar. The server records a Warning event on the Agent, counts
// the report and, unless disabled, quarantines the agent, whose NetworkPolicy
// isolates its pods whatever user their containers run as.
type ViolationsHandler struct {
	Auth Authenticator
	Pods *PodVerifier
	// Client reads and quarantines Agents.
	Client   client.Client
	Recorder events.EventRecorder
	// Quarantine quarantines the agent of a report.
	Quarantine bool
	Logger     *slog.Logger

	reports *prometheus.CounterVec
}

// RegisterMetrics registers the handler's metrics.
func (h *ViolationsHandler) RegisterMetrics(reg prometheus.Registerer) {
	h.reports = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kap_bypass_detections_total",
		Help: "Reports of sidecars that detected traffic around them, by agent.",
	}, []string{"namespace", "agent"})
	reg.MustRegister(h.reports)
}

func (h *ViolationsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	log := h.Logger
	if log == nil {
		log = slog.Default()
	}
	caller, agentName, ok := identify(w, r, h.Auth, h.Pods, log)
	if !ok {
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxViolationBody+1))
	if err != nil || len(body) > maxViolationBody {
		http.Error(w, "invalid violation report", http.StatusBadRequest)
		return
	}
	var v violation
	if err := json.Unmarshal(body, &v); err != nil || v.Kind == "" {
		http.Error(w, "invalid violation report", http.StatusBadRequest)
		return
	}

	log.Error("a sidecar detected traffic around it", "namespace", caller.Namespace, "agent", agentName,
		"pod", caller.PodName, "kind", v.Kind, "message", v.Message, "sockets", v.Sockets)
	if h.reports != nil {
		h.reports.WithLabelValues(caller.Namespace, agentName).Inc()
	}

	agent := &kapv1alpha1.Agent{}
	if err := h.Client.Get(r.Context(), types.NamespacedName{Namespace: caller.Namespace, Name: agentName}, agent); err != nil {
		log.Error("reading the agent of a violation failed", "namespace", caller.Namespace, "agent", agentName, "error", err)
		http.Error(w, "reading the agent failed", http.StatusServiceUnavailable)
		return
	}
	summary := violationSummary(caller.PodName, &v)
	if h.Recorder != nil {
		h.Recorder.Eventf(agent, nil, corev1.EventTypeWarning, ReasonBypassDetected, "Detect", "%s", summary)
	}
	if h.Quarantine && agent.Spec.Quarantine == nil {
		if err := h.quarantine(r.Context(), agent, summary); err != nil {
			log.Error("quarantining the agent of a violation failed", "namespace", caller.Namespace, "agent", agentName, "error", err)
			http.Error(w, "quarantining the agent failed", http.StatusServiceUnavailable)
			return
		}
		log.Info("quarantined the agent of a violation", "namespace", caller.Namespace, "agent", agentName)
	}
	w.WriteHeader(http.StatusNoContent)
}

// quarantine sets the Agent's quarantine unless it is set, with a merge
// patch that leaves every other field to its owners.
func (h *ViolationsHandler) quarantine(ctx context.Context, agent *kapv1alpha1.Agent, reason string) error {
	patch, err := json.Marshal(map[string]any{
		"spec": map[string]any{"quarantine": map[string]string{"reason": reason}},
	})
	if err != nil {
		return err
	}
	return h.Client.Patch(ctx, agent, client.RawPatch(types.MergePatchType, patch), client.FieldOwner(FieldManager))
}

// violationSummary describes a report for the Agent's event and quarantine
// reason.
func violationSummary(pod string, v *violation) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Traffic around the sidecar of pod %s: ", pod)
	if v.Message != "" {
		b.WriteString(v.Message)
	} else {
		b.WriteString(v.Kind)
	}
	s := b.String()
	if len(s) > maxQuarantineReason {
		s = s[:maxQuarantineReason]
	}
	return s
}
