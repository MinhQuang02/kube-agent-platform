package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/controller"
)

// PodVerifier checks that an authenticated caller is a pod governed by an
// agent.
type PodVerifier struct {
	// Reader reads pods and agents, typically from an informer cache. Pods
	// not found there, such as pods that were just created, are read with
	// APIReader.
	Reader    client.Reader
	APIReader client.Reader
}

// AgentOf verifies that the caller is a running pod governed by an agent and
// returns the agent's name. It sets the caller's revision.
func (v *PodVerifier) AgentOf(ctx context.Context, c *Caller) (string, error) {
	key := types.NamespacedName{Namespace: c.Namespace, Name: c.PodName}
	pod := &corev1.Pod{}
	err := v.Reader.Get(ctx, key, pod)
	if apierrors.IsNotFound(err) && v.APIReader != nil {
		err = v.APIReader.Get(ctx, key, pod)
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
	// with another identity cannot act as the agent by copying its label.
	agent := &kapv1alpha1.Agent{}
	if err := v.Reader.Get(ctx, types.NamespacedName{Namespace: c.Namespace, Name: name}, agent); err != nil {
		if !apierrors.IsNotFound(err) {
			return "", err
		}
	} else if agent.Spec.Workload.Template != nil && pod.Spec.ServiceAccountName != controller.ServiceAccountName(agent) {
		return "", fmt.Errorf("pod %s does not run as the service account of agent %s", c.PodName, name)
	}
	c.Revision = pod.Labels[kapv1alpha1.LabelRevision]
	return name, nil
}

// identify authenticates the request and verifies the calling pod. It writes
// the error response and returns false if either fails.
func identify(w http.ResponseWriter, r *http.Request, auth Authenticator, pods *PodVerifier, log *slog.Logger) (*Caller, string, bool) {
	ctx := r.Context()
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		token = ""
	}
	caller, err := auth.Authenticate(ctx, token)
	if err != nil {
		status := http.StatusUnauthorized
		if !errors.Is(err, ErrUnauthenticated) {
			status = http.StatusServiceUnavailable
		}
		log.Info("rejected sidecar request", "path", r.URL.Path, "error", err)
		http.Error(w, err.Error(), status)
		return nil, "", false
	}
	// Authenticators may return the same caller for several requests.
	verified := *caller
	caller = &verified
	agent, err := pods.AgentOf(ctx, caller)
	if err != nil {
		log.Info("rejected sidecar request", "path", r.URL.Path, "namespace", caller.Namespace, "pod", caller.PodName, "error", err)
		http.Error(w, err.Error(), http.StatusForbidden)
		return nil, "", false
	}
	return caller, agent, true
}
