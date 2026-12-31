package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"

	"github.com/prometheus/client_golang/prometheus"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/webhook"
)

// RuntimeEventsPath is the path of the runtime event endpoint of node agents.
const RuntimeEventsPath = "/v1/node/runtime-events"

// Reasons for rejecting runtime events.
const (
	rejectKind      = "invalid_kind"
	rejectPod       = "unknown_pod"
	rejectNode      = "other_node"
	rejectContainer = "unknown_container"
	rejectAgent     = "unknown_agent"
)

var runtimeEventID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// RuntimeEventsHandler accepts batches of runtime events from node agents.
// The caller must run as the node agent's service account, and every event
// must belong to a governed pod on the caller's node. Events are attributed
// to the pod's agent, and for task and scheduled agents to the pod's run.
type RuntimeEventsHandler struct {
	Auth Authenticator
	// NodeAgent is the service account of node agents.
	NodeAgent types.NamespacedName
	// Reader reads governed pods and agents, typically from an informer
	// cache. Pods missing from it, or whose containers it does not list yet,
	// are read with APIReader, which also reads the callers' pods.
	Reader    client.Reader
	APIReader client.Reader
	Recorder  Recorder
	Logger    *slog.Logger

	rejected *prometheus.CounterVec
}

// RegisterMetrics registers the handler's metrics.
func (h *RuntimeEventsHandler) RegisterMetrics(reg prometheus.Registerer) {
	h.rejected = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kap_runtime_events_rejected_total",
		Help: "Runtime events from node agents that were not recorded, by reason.",
	}, []string{"reason"})
	reg.MustRegister(h.rejected)
}

func (h *RuntimeEventsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	log := h.Logger
	if log == nil {
		log = slog.Default()
	}
	ctx := r.Context()
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	caller, err := h.Auth.Authenticate(ctx, token)
	if err != nil {
		status := http.StatusUnauthorized
		if !errors.Is(err, ErrUnauthenticated) {
			status = http.StatusServiceUnavailable
		}
		log.Info("rejected node agent request", "error", err)
		http.Error(w, err.Error(), status)
		return
	}
	if caller.Namespace != h.NodeAgent.Namespace || caller.ServiceAccount != h.NodeAgent.Name {
		log.Info("rejected node agent request", "namespace", caller.Namespace, "serviceAccount", caller.ServiceAccount,
			"error", "not the node agent's service account")
		http.Error(w, "only node agents may report runtime events", http.StatusForbidden)
		return
	}
	node, err := h.nodeOf(ctx, caller)
	if err != nil {
		log.Info("rejected node agent request", "namespace", caller.Namespace, "pod", caller.PodName, "error", err)
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, maxEventsBody+1))
	if err != nil {
		http.Error(w, "reading events failed", http.StatusBadRequest)
		return
	}
	if len(body) > maxEventsBody {
		http.Error(w, fmt.Sprintf("event batches are limited to %d bytes", maxEventsBody), http.StatusRequestEntityTooLarge)
		return
	}
	var events []event.RuntimeEvent
	if err := json.Unmarshal(body, &events); err != nil {
		http.Error(w, "invalid event batch: "+err.Error(), http.StatusBadRequest)
		return
	}
	if len(events) > maxEventsPerRequest {
		http.Error(w, fmt.Sprintf("event batches are limited to %d events", maxEventsPerRequest), http.StatusRequestEntityTooLarge)
		return
	}

	steps, rejected, err := h.attribute(ctx, node, events)
	if err != nil {
		log.Error("attributing runtime events failed", "node", node, "error", err)
		http.Error(w, "the events could not be attributed", http.StatusServiceUnavailable)
		return
	}
	if err := h.Recorder.Record(ctx, steps); err != nil {
		log.Error("recording runtime events failed", "node", node, "error", err)
		http.Error(w, "the events could not be recorded", http.StatusServiceUnavailable)
		return
	}
	total := 0
	for reason, n := range rejected {
		total += n
		if h.rejected != nil {
			h.rejected.WithLabelValues(reason).Add(float64(n))
		}
	}
	if total > 0 {
		log.Debug("rejected runtime events", "node", node, "reasons", rejected)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]int{"accepted": len(steps), "rejected": total})
}

// nodeOf returns the node of the calling pod: from its token, or from the pod
// if the token does not carry it.
func (h *RuntimeEventsHandler) nodeOf(ctx context.Context, c *Caller) (string, error) {
	if c.NodeName != "" {
		return c.NodeName, nil
	}
	pod := &corev1.Pod{}
	if err := h.APIReader.Get(ctx, types.NamespacedName{Namespace: c.Namespace, Name: c.PodName}, pod); err != nil {
		return "", fmt.Errorf("reading pod %s: %w", c.PodName, err)
	}
	if string(pod.UID) != c.PodUID {
		return "", fmt.Errorf("pod %s was replaced", c.PodName)
	}
	if pod.Spec.NodeName == "" {
		return "", fmt.Errorf("pod %s is not scheduled", c.PodName)
	}
	return pod.Spec.NodeName, nil
}

// podEntry is a governed pod resolved for a batch.
type podEntry struct {
	pod   *corev1.Pod
	agent *kapv1alpha1.Agent
	fresh bool
	err   string
}

// attribute converts the events of governed pods on node into steps, and
// counts the others by the reason they were rejected.
func (h *RuntimeEventsHandler) attribute(ctx context.Context, node string, events []event.RuntimeEvent) ([]event.Step, map[string]int, error) {
	pods := map[types.NamespacedName]*podEntry{}
	rejected := map[string]int{}
	steps := make([]event.Step, 0, len(events))
	for i := range events {
		ev := &events[i]
		if !ev.Kind.IsRuntime() || !runtimeEventID.MatchString(ev.ID) {
			rejected[rejectKind]++
			continue
		}
		key := types.NamespacedName{Namespace: ev.Namespace, Name: ev.Pod}
		entry, ok := pods[key]
		if !ok {
			var err error
			if entry, err = h.resolve(ctx, key, node); err != nil {
				return nil, nil, err
			}
			pods[key] = entry
		}
		if entry.err == "" && !runsContainer(entry.pod, ev.ContainerID) && !entry.fresh {
			// The cache may not list a container that just started.
			var err error
			if entry, err = h.resolveFresh(ctx, key, node); err != nil {
				return nil, nil, err
			}
			pods[key] = entry
		}
		if entry.err != "" {
			rejected[entry.err]++
			continue
		}
		if !runsContainer(entry.pod, ev.ContainerID) || isPlatformContainer(ev.Process.Container) {
			rejected[rejectContainer]++
			continue
		}
		steps = append(steps, runtimeStep(ev, entry))
	}
	return steps, rejected, nil
}

func (h *RuntimeEventsHandler) resolve(ctx context.Context, key types.NamespacedName, node string) (*podEntry, error) {
	pod := &corev1.Pod{}
	err := h.Reader.Get(ctx, key, pod)
	if apierrors.IsNotFound(err) {
		return h.resolveFresh(ctx, key, node)
	}
	if err != nil {
		return nil, err
	}
	return h.entry(ctx, pod, node, false)
}

func (h *RuntimeEventsHandler) resolveFresh(ctx context.Context, key types.NamespacedName, node string) (*podEntry, error) {
	pod := &corev1.Pod{}
	err := h.APIReader.Get(ctx, key, pod)
	if apierrors.IsNotFound(err) {
		return &podEntry{err: rejectPod, fresh: true}, nil
	}
	if err != nil {
		return nil, err
	}
	return h.entry(ctx, pod, node, true)
}

func (h *RuntimeEventsHandler) entry(ctx context.Context, pod *corev1.Pod, node string, fresh bool) (*podEntry, error) {
	e := &podEntry{pod: pod, fresh: fresh}
	name := pod.Labels[kapv1alpha1.LabelAgent]
	switch {
	case name == "":
		e.err = rejectPod
		return e, nil
	case pod.Spec.NodeName != node:
		e.err = rejectNode
		return e, nil
	}
	agent := &kapv1alpha1.Agent{}
	err := h.Reader.Get(ctx, types.NamespacedName{Namespace: pod.Namespace, Name: name}, agent)
	switch {
	case apierrors.IsNotFound(err):
		e.err = rejectAgent
	case err != nil:
		return nil, err
	default:
		e.agent = agent
	}
	return e, nil
}

// runsContainer reports whether the pod runs or ran the container. Events
// without a container ID cannot be checked and are accepted.
func runsContainer(pod *corev1.Pod, id string) bool {
	if id == "" {
		return true
	}
	_, want, _ := strings.Cut(id, "://")
	if want == "" {
		want = id
	}
	for _, statuses := range [][]corev1.ContainerStatus{
		pod.Status.ContainerStatuses, pod.Status.InitContainerStatuses, pod.Status.EphemeralContainerStatuses,
	} {
		for i := range statuses {
			_, have, _ := strings.Cut(statuses[i].ContainerID, "://")
			if have != "" && have == want {
				return true
			}
		}
	}
	return false
}

func isPlatformContainer(name string) bool {
	return name == webhook.SidecarContainerName || name == webhook.InitContainerName
}

func runtimeStep(ev *event.RuntimeEvent, e *podEntry) event.Step {
	agent := e.agent
	st := event.Step{
		ID:        ev.ID,
		Time:      ev.Time,
		Kind:      ev.Kind,
		Namespace: e.pod.Namespace,
		Agent:     agent.Name,
		Mode:      agent.Spec.Mode,
		Pod:       e.pod.Name,
		Revision:  e.pod.Labels[kapv1alpha1.LabelRevision],
		Decision:  event.Decision{Allowed: true},
		Path:      ev.Path,
		Operation: ev.Operation,
	}
	// A pod of a task or scheduled agent runs exactly one run, whose ID is
	// the pod's UID. Pods of service agents serve many runs at once, so their
	// runtime events are attributed to the pod only.
	if agent.Spec.Mode == kapv1alpha1.AgentModeTask || agent.Spec.Mode == kapv1alpha1.AgentModeScheduled {
		st.RunID = string(e.pod.UID)
	}
	proc := ev.Process
	if agent.Spec.Observability == nil || agent.Spec.Observability.PayloadCapture != kapv1alpha1.PayloadCaptureFull {
		proc.Arguments = ""
	}
	st.Process = &proc
	if ev.Kind == event.KindNetworkConnect {
		st.Host, st.Port = ev.Host, ev.Port
	}
	return st
}
