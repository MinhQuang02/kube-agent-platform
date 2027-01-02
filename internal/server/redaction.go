package server

import (
	"context"
	"log/slog"
	"slices"
	"sync"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/redact"
)

// RedactingRecorder removes credentials and the matches of the platform's and the
// agent's patterns from the content of steps before the next recorder receives them. The
// server does this rather than the sidecar, so that it applies to all pods as soon as the
// patterns of an agent change.
type RedactingRecorder struct {
	Next Recorder
	// Platform has the patterns that apply to all agents.
	Platform *redact.Redactor
	// Agents reads Agents from a cache.
	Agents client.Reader
	Logger *slog.Logger

	mu sync.Mutex
	// agents caches the redactors of agents, which outlive the agents.
	agents map[types.NamespacedName]agentRedactor
}

type agentRedactor struct {
	patterns []string
	redactor *redact.Redactor
}

// Record implements Recorder. It changes the steps.
func (r *RedactingRecorder) Record(ctx context.Context, steps []event.Step) error {
	for i := range steps {
		s := &steps[i]
		command := s.Process != nil && s.Process.Arguments != ""
		if len(s.Request) == 0 && len(s.Response) == 0 && s.Error == "" && !command {
			continue
		}
		redactor, err := r.redactor(ctx, types.NamespacedName{Namespace: s.Namespace, Name: s.Agent})
		if err != nil {
			return err
		}
		text := func(v string) string {
			if redactor == nil && v != "" {
				return redact.Marker
			}
			return redactor.Text(v)
		}
		if redactor == nil {
			s.Request, s.Response = nil, nil
		} else {
			s.Request, s.Response = redactor.JSON(s.Request), redactor.JSON(s.Response)
		}
		s.Error = text(s.Error)
		if command {
			p := *s.Process
			p.Arguments = text(p.Arguments)
			s.Process = &p
		}
	}
	return r.Next.Record(ctx, steps)
}

// redactor returns the redactor of an agent, or nil if its patterns are not known.
func (r *RedactingRecorder) redactor(ctx context.Context, key types.NamespacedName) (*redact.Redactor, error) {
	agent := &kapv1beta1.Agent{}
	err := r.Agents.Get(ctx, key, agent)
	if err != nil && !apierrors.IsNotFound(err) {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	cached, ok := r.agents[key]
	if err != nil {
		// The agent was deleted, and its last steps follow.
		return cached.redactor, nil
	}
	var patterns []string
	if o := agent.Spec.Observability; o != nil {
		patterns = o.RedactPatterns
	}
	if ok && slices.Equal(cached.patterns, patterns) {
		return cached.redactor, nil
	}
	redactor := r.Platform
	if len(patterns) > 0 {
		if redactor, err = r.Platform.With(patterns...); err != nil {
			// The API server validates patterns, so this happens only if it accepts others
			// than the server.
			r.log().Error("the content of steps is not recorded", "namespace", key.Namespace, "agent", key.Name, "error", err)
			redactor = nil
		}
	}
	if r.agents == nil {
		r.agents = map[types.NamespacedName]agentRedactor{}
	}
	r.agents[key] = agentRedactor{patterns: slices.Clone(patterns), redactor: redactor}
	return redactor, nil
}

func (r *RedactingRecorder) log() *slog.Logger {
	if r.Logger == nil {
		return slog.Default()
	}
	return r.Logger
}
