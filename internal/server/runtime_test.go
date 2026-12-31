package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

func runtimePod(name, agent, node, uid string, containers ...string) *corev1.Pod {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "team-a", UID: types.UID(uid)},
		Spec:       corev1.PodSpec{NodeName: node},
	}
	if agent != "" {
		pod.Labels = map[string]string{kapv1alpha1.LabelAgent: agent}
	}
	for _, c := range containers {
		pod.Status.ContainerStatuses = append(pod.Status.ContainerStatuses,
			corev1.ContainerStatus{Name: c, ContainerID: "containerd://" + c + "-id"})
	}
	return pod
}

func runtimeObjects() []client.Object {
	builder := runtimePod("builder-x", "builder", "node-1", "pod-uid-1", "agent", "kap-sidecar")
	builder.Labels[kapv1alpha1.LabelRevision] = "builder-3"
	return []client.Object{
		&kapv1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "builder", Namespace: "team-a"},
			Spec: kapv1alpha1.AgentSpec{Mode: kapv1alpha1.AgentModeTask,
				Observability: &kapv1alpha1.ObservabilitySpec{PayloadCapture: kapv1alpha1.PayloadCaptureFull}},
		},
		&kapv1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "triage", Namespace: "team-a"},
			Spec:       kapv1alpha1.AgentSpec{Mode: kapv1alpha1.AgentModeService},
		},
		builder,
		runtimePod("triage-y", "triage", "node-1", "pod-uid-2", "triage"),
		runtimePod("elsewhere", "builder", "node-2", "pod-uid-3", "agent"),
		runtimePod("plain", "", "node-1", "pod-uid-4", "app"),
		runtimePod("orphan", "deleted", "node-1", "pod-uid-5", "app"),
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "kap-node-agent-def", Namespace: "kap-node", UID: "na-2"},
			Spec:       corev1.PodSpec{NodeName: "node-1"},
		},
	}
}

func newRuntimeHandler(t *testing.T, cache client.Reader) (*RuntimeEventsHandler, *memoryRecorder) {
	t.Helper()
	api := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(runtimeObjects()...).Build()
	if cache == nil {
		cache = api
	}
	rec := &memoryRecorder{}
	h := &RuntimeEventsHandler{
		Auth: staticAuth{
			"node-agent": {Namespace: "kap-node", ServiceAccount: "kap-node-agent", PodName: "kap-node-agent-abc",
				PodUID: "na-1", NodeName: "node-1"},
			"node-agent-without-node": {Namespace: "kap-node", ServiceAccount: "kap-node-agent", PodName: "kap-node-agent-def",
				PodUID: "na-2"},
			"replaced-node-agent": {Namespace: "kap-node", ServiceAccount: "kap-node-agent", PodName: "kap-node-agent-def",
				PodUID: "old"},
			"impostor": {Namespace: "team-a", ServiceAccount: "kap-node-agent", PodName: "x", PodUID: "u", NodeName: "node-1"},
		},
		NodeAgent: types.NamespacedName{Namespace: "kap-node", Name: "kap-node-agent"},
		Reader:    cache,
		APIReader: api,
		Recorder:  rec,
	}
	return h, rec
}

func postRuntime(h http.Handler, token string, events any) *httptest.ResponseRecorder {
	body, _ := json.Marshal(events)
	req := httptest.NewRequest(http.MethodPost, RuntimeEventsPath, strings.NewReader(string(body)))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func runtimeEvent(id string, kind event.Kind, pod, container string) event.RuntimeEvent {
	return event.RuntimeEvent{
		ID: id, Time: time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC), Kind: kind, Namespace: "team-a", Pod: pod,
		ContainerID: "containerd://" + container + "-id",
		Process:     event.Process{Container: container, Binary: "/usr/bin/curl", Arguments: "-H secret https://example.com", PID: 42},
	}
}

func TestRuntimeEventsAreAttributedToAgentsAndRuns(t *testing.T) {
	h, rec := newRuntimeHandler(t, nil)
	reg := prometheus.NewRegistry()
	h.RegisterMetrics(reg)

	connect := runtimeEvent("rt-2", event.KindNetworkConnect, "triage-y", "triage")
	connect.Host, connect.Port = "203.0.113.7", 443
	wrongContainer := runtimeEvent("rt-9", event.KindProcessExec, "builder-x", "agent")
	wrongContainer.ContainerID = "containerd://unknown"
	events := []event.RuntimeEvent{
		runtimeEvent("rt-1", event.KindProcessExec, "builder-x", "agent"),
		connect,
		runtimeEvent("rt-3", event.KindProcessExec, "elsewhere", "agent"),
		runtimeEvent("rt-4", event.KindProcessExec, "plain", "app"),
		runtimeEvent("rt-5", event.KindProcessExec, "missing", "app"),
		runtimeEvent("rt-6", event.KindProcessExec, "builder-x", "kap-sidecar"),
		runtimeEvent("rt-7", event.KindModelCall, "builder-x", "agent"),
		runtimeEvent("bad id!", event.KindProcessExec, "builder-x", "agent"),
		runtimeEvent("rt-8", event.KindProcessExec, "orphan", "app"),
		wrongContainer,
	}
	w := postRuntime(h, "node-agent", events)
	if w.Code != http.StatusAccepted {
		t.Fatalf("status = %d %s", w.Code, w.Body)
	}
	var resp map[string]int
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["accepted"] != 2 || resp["rejected"] != 8 {
		t.Errorf("response = %v", resp)
	}
	if len(rec.steps) != 2 {
		t.Fatalf("recorded %d steps", len(rec.steps))
	}

	exec := rec.steps[0]
	if exec.Agent != "builder" || exec.Namespace != "team-a" || exec.Pod != "builder-x" || exec.Mode != kapv1alpha1.AgentModeTask {
		t.Errorf("exec attributed to %s/%s pod %s mode %s", exec.Namespace, exec.Agent, exec.Pod, exec.Mode)
	}
	if exec.Revision != "builder-3" || rec.steps[1].Revision != "" {
		t.Errorf("revisions = %q and %q, want those of the pods", exec.Revision, rec.steps[1].Revision)
	}
	if exec.RunID != "pod-uid-1" {
		t.Errorf("task run = %q, want the pod UID", exec.RunID)
	}
	if exec.ID != "rt-1" || !exec.Decision.Allowed || exec.Process == nil || exec.Process.Arguments == "" {
		t.Errorf("exec step = %+v", exec)
	}

	conn := rec.steps[1]
	if conn.Agent != "triage" || conn.RunID != "" {
		t.Errorf("service agent event attributed to %s run %q", conn.Agent, conn.RunID)
	}
	if conn.Host != "203.0.113.7" || conn.Port != 443 {
		t.Errorf("connection target = %s:%d", conn.Host, conn.Port)
	}
	if conn.Process.Arguments != "" {
		t.Errorf("arguments recorded without full payload capture: %q", conn.Process.Arguments)
	}

	for reason, want := range map[string]float64{
		rejectNode: 1, rejectPod: 2, rejectContainer: 2, rejectKind: 2, rejectAgent: 1,
	} {
		if got := testutil.ToFloat64(h.rejected.WithLabelValues(reason)); got != want {
			t.Errorf("rejected %s = %v, want %v", reason, got, want)
		}
	}
}

func TestRuntimeEventsReadContainersMissingFromTheCache(t *testing.T) {
	stale := runtimePod("builder-x", "builder", "node-1", "pod-uid-1")
	cache := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(stale, runtimeObjects()[0]).Build()
	h, rec := newRuntimeHandler(t, cache)
	w := postRuntime(h, "node-agent", []event.RuntimeEvent{runtimeEvent("rt-1", event.KindProcessExec, "builder-x", "agent")})
	if w.Code != http.StatusAccepted || len(rec.steps) != 1 {
		t.Fatalf("status = %d %s, recorded %d", w.Code, w.Body, len(rec.steps))
	}
}

func TestRuntimeEventsAuthorization(t *testing.T) {
	tests := []struct {
		token string
		want  int
	}{
		{"", http.StatusUnauthorized},
		{"unknown", http.StatusUnauthorized},
		{"impostor", http.StatusForbidden},
		{"replaced-node-agent", http.StatusForbidden},
		{"node-agent-without-node", http.StatusAccepted},
		{"node-agent", http.StatusAccepted},
	}
	for _, tt := range tests {
		t.Run(tt.token, func(t *testing.T) {
			h, rec := newRuntimeHandler(t, nil)
			w := postRuntime(h, tt.token, []event.RuntimeEvent{runtimeEvent("rt-1", event.KindProcessExec, "builder-x", "agent")})
			if w.Code != tt.want {
				t.Fatalf("status = %d %s, want %d", w.Code, w.Body, tt.want)
			}
			if tt.want == http.StatusAccepted && len(rec.steps) != 1 {
				t.Errorf("recorded %d steps", len(rec.steps))
			}
		})
	}
}

func TestRuntimeEventsRequestErrors(t *testing.T) {
	h, rec := newRuntimeHandler(t, nil)

	req := httptest.NewRequest(http.MethodGet, RuntimeEventsPath, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET status = %d", w.Code)
	}

	req = httptest.NewRequest(http.MethodPost, RuntimeEventsPath, strings.NewReader("{"))
	req.Header.Set("Authorization", "Bearer node-agent")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("malformed status = %d", w.Code)
	}

	many := make([]event.RuntimeEvent, maxEventsPerRequest+1)
	for i := range many {
		many[i] = runtimeEvent(fmt.Sprintf("rt-%d", i), event.KindProcessExec, "builder-x", "agent")
	}
	if w := postRuntime(h, "node-agent", many); w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized batch status = %d", w.Code)
	}

	rec.err = errors.New("database unavailable")
	if w := postRuntime(h, "node-agent", []event.RuntimeEvent{runtimeEvent("rt-1", event.KindProcessExec, "builder-x", "agent")}); w.Code != http.StatusServiceUnavailable {
		t.Errorf("status with a failing recorder = %d", w.Code)
	}
}

func TestRunsContainer(t *testing.T) {
	pod := runtimePod("p", "a", "n", "u", "agent")
	pod.Status.InitContainerStatuses = []corev1.ContainerStatus{{ContainerID: "cri-o://init-id"}}
	for id, want := range map[string]bool{
		"":                        true,
		"containerd://agent-id":   true,
		"agent-id":                true,
		"docker://agent-id":       true,
		"containerd://init-id":    true,
		"containerd://other":      false,
		"containerd://agent-id-2": false,
	} {
		if got := runsContainer(pod, id); got != want {
			t.Errorf("runsContainer(%q) = %v, want %v", id, got, want)
		}
	}
}
