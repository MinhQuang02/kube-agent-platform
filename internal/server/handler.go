// Package server implements the platform's server, which distributes the
// configuration of each agent, including its credentials, to the sidecars of
// the agent's pods.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/controller"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/config"
)

// ConfigPath is the path of the configuration endpoint.
const ConfigPath = "/v1/sidecar/config"

// Notifier wakes up long-polling requests when configuration may have changed.
type Notifier struct {
	mu sync.Mutex
	ch chan struct{}
}

// Changed returns a channel that is closed at the next change.
func (n *Notifier) Changed() <-chan struct{} {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.ch == nil {
		n.ch = make(chan struct{})
	}
	return n.ch
}

// Notify signals a change.
func (n *Notifier) Notify() {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.ch != nil {
		close(n.ch)
	}
	n.ch = make(chan struct{})
}

// Builder builds the bundle of an agent.
type Builder interface {
	Build(ctx context.Context, namespace, agent string) (*config.Bundle, error)
}

// ConfigHandler serves configuration bundles to sidecars.
//
// A sidecar sends GET ConfigPath with its projected service account token and
// the version of the bundle it enforces. The handler responds with the current
// bundle as soon as its version differs, waiting up to the requested duration
// for a change, and with 304 Not Modified if none occurs.
type ConfigHandler struct {
	Auth     Authenticator
	Builder  Builder
	Notifier *Notifier
	// Reader reads pods and agents, typically from an informer cache. Pods
	// not found there, such as pods that were just created, are read with
	// APIReader.
	Reader    client.Reader
	APIReader client.Reader
	// MaxWait caps the long-polling duration requested by sidecars.
	MaxWait time.Duration
	Logger  *slog.Logger
}

func (h *ConfigHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ctx := r.Context()
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		token = ""
	}
	caller, err := h.Auth.Authenticate(ctx, token)
	if err != nil {
		status := http.StatusUnauthorized
		if !errors.Is(err, ErrUnauthenticated) {
			status = http.StatusServiceUnavailable
		}
		h.log().Info("rejected configuration request", "error", err)
		http.Error(w, err.Error(), status)
		return
	}
	agent, err := h.agentOf(ctx, caller)
	if err != nil {
		h.log().Info("rejected configuration request", "namespace", caller.Namespace, "pod", caller.PodName, "error", err)
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}

	known := r.URL.Query().Get("version")
	var wait time.Duration
	if v := r.URL.Query().Get("wait"); v != "" {
		if wait, err = time.ParseDuration(v); err != nil || wait < 0 {
			http.Error(w, "invalid wait duration", http.StatusBadRequest)
			return
		}
	}
	wait = min(wait, h.MaxWait)
	timer := time.NewTimer(wait)
	defer timer.Stop()

	for {
		changed := h.Notifier.Changed()
		bundle, err := h.Builder.Build(ctx, caller.Namespace, agent)
		switch {
		case apierrors.IsNotFound(err):
			http.Error(w, fmt.Sprintf("agent %s/%s does not exist", caller.Namespace, agent), http.StatusNotFound)
			return
		case err != nil:
			h.log().Error("building configuration failed", "namespace", caller.Namespace, "agent", agent, "error", err)
			http.Error(w, "the configuration could not be built", http.StatusInternalServerError)
			return
		case bundle.Version != known:
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			_ = json.NewEncoder(w).Encode(bundle)
			return
		}
		select {
		case <-changed:
		case <-timer.C:
			w.WriteHeader(http.StatusNotModified)
			return
		case <-ctx.Done():
			return
		}
	}
}

// agentOf verifies that the caller is a running pod governed by an agent and
// returns the agent's name.
func (h *ConfigHandler) agentOf(ctx context.Context, c *Caller) (string, error) {
	key := types.NamespacedName{Namespace: c.Namespace, Name: c.PodName}
	pod := &corev1.Pod{}
	err := h.Reader.Get(ctx, key, pod)
	if apierrors.IsNotFound(err) && h.APIReader != nil {
		err = h.APIReader.Get(ctx, key, pod)
	}
	if err != nil {
		return "", fmt.Errorf("reading pod %s: %w", c.PodName, err)
	}
	if string(pod.UID) != c.PodUID {
		return "", fmt.Errorf("pod %s was replaced", c.PodName)
	}
	if pod.Spec.ServiceAccountName != c.ServiceAccount {
		return "", fmt.Errorf("token of service account %s does not belong to pod %s", c.ServiceAccount, c.PodName)
	}
	name := pod.Labels[kapv1alpha1.LabelAgent]
	if name == "" {
		return "", fmt.Errorf("pod %s is not governed by an agent", c.PodName)
	}

	// Pods of managed workloads run as the agent's service account, so a pod
	// with another identity cannot obtain the agent's configuration by copying
	// its label.
	agent := &kapv1alpha1.Agent{}
	if err := h.Reader.Get(ctx, types.NamespacedName{Namespace: c.Namespace, Name: name}, agent); err != nil {
		if apierrors.IsNotFound(err) {
			return name, nil
		}
		return "", err
	}
	if agent.Spec.Workload.Template != nil && pod.Spec.ServiceAccountName != controller.ServiceAccountName(agent) {
		return "", fmt.Errorf("pod %s does not run as the service account of agent %s", c.PodName, name)
	}
	return name, nil
}

func (h *ConfigHandler) log() *slog.Logger {
	if h.Logger == nil {
		return slog.Default()
	}
	return h.Logger
}
