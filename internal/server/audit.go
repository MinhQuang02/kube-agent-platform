package server

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/MinhQuang02/kube-agent-platform/internal/audit"
	"github.com/MinhQuang02/kube-agent-platform/internal/certs"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

// AuditSubresource is the subresource of agents that authorizes exporting
// their audit chains.
const AuditSubresource = "audit"

// AuditStore reads audit chains.
type AuditStore interface {
	AuditRecords(ctx context.Context, namespace, agent string, from int64, limit int) ([]audit.Record, error)
	AuditCheckpoints(ctx context.Context, namespace, agent string) ([]audit.Checkpoint, error)
	RetainedSince(ctx context.Context) (time.Time, error)
}

// AuditExport is a page of an agent's audit chain with its checkpoints.
type AuditExport struct {
	Namespace string         `json:"namespace"`
	Agent     string         `json:"agent"`
	Records   []audit.Record `json:"records"`
	// Checkpoints are included in the first page only.
	Checkpoints []audit.Checkpoint `json:"checkpoints,omitempty"`
	// RetainedSince is the time before which step data may have been removed
	// by the retention policy.
	RetainedSince time.Time `json:"retainedSince,omitzero"`
	// Next is the sequence number to continue from, zero on the last page.
	Next int64 `json:"next,omitempty"`
}

// AuditHandler exports the audit chain of an agent for verification:
//
//	GET /v1/namespaces/{namespace}/agents/{agent}/audit?from=&limit=
//
// It requires the get verb on the agents/audit subresource.
type AuditHandler struct {
	Users  *UserAuthenticator
	Access *AccessAuthorizer
	// Store is nil if recording is not configured.
	Store  AuditStore
	Logger *slog.Logger
}

// Register adds the handler's route to mux.
func (h *AuditHandler) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/namespaces/{namespace}/agents/{agent}/audit", h.export)
}

func (h *AuditHandler) export(w http.ResponseWriter, r *http.Request) {
	log := h.Logger
	if log == nil {
		log = slog.Default()
	}
	if h.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "run recording is not configured on this server")
		return
	}
	ns, agent := r.PathValue("namespace"), r.PathValue("agent")
	if !authorizeAgentAccess(w, r, h.Users, h.Access, log, "get", AuditSubresource, ns, agent) {
		return
	}
	q := r.URL.Query()
	var from int64
	if v := q.Get("from"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "from must be a non-negative sequence number")
			return
		}
		from = n
	}
	limit := store.MaxPageSize
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > store.MaxPageSize {
			writeError(w, http.StatusBadRequest, "limit must be between 1 and "+strconv.Itoa(store.MaxPageSize))
			return
		}
		limit = n
	}
	ctx := r.Context()
	out := AuditExport{Namespace: ns, Agent: agent}
	var err error
	if out.Records, err = h.Store.AuditRecords(ctx, ns, agent, from, limit+1); err == nil {
		if len(out.Records) > limit {
			out.Next = out.Records[limit].Seq
			out.Records = out.Records[:limit]
		}
		if from == 0 {
			out.Checkpoints, err = h.Store.AuditCheckpoints(ctx, ns, agent)
		}
	}
	if err == nil {
		out.RetainedSince, err = h.Store.RetainedSince(ctx)
	}
	if err != nil {
		log.Error("exporting the audit chain failed", "namespace", ns, "agent", agent, "error", err)
		writeError(w, http.StatusServiceUnavailable, "the audit chain could not be read")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// Checkpointer periodically signs the heads of the audit chains with the
// audit key, which it reads from its Secret so that rotations take effect.
type Checkpointer struct {
	Store interface {
		Checkpoint(ctx context.Context, sign store.Signer) (int, error)
	}
	// Reader reads the audit key Secret; it should not be backed by a cache.
	Reader    client.Reader
	Namespace string
	Interval  time.Duration
	Logger    *slog.Logger

	raw []byte
	key ed25519.PrivateKey
}

// Start implements manager.Runnable.
func (c *Checkpointer) Start(ctx context.Context) error {
	interval := c.Interval
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
		if n, err := c.Run(ctx); err != nil && ctx.Err() == nil {
			c.Logger.Error("signing audit checkpoints failed", "error", err)
		} else if n > 0 {
			c.Logger.Debug("signed audit checkpoints", "chains", n)
		}
	}
}

// NeedLeaderElection implements manager.LeaderElectionRunnable; replicas
// coordinate through the database.
func (c *Checkpointer) NeedLeaderElection() bool { return false }

// Run signs one round of checkpoints.
func (c *Checkpointer) Run(ctx context.Context) (int, error) {
	secret := &corev1.Secret{}
	if err := c.Reader.Get(ctx, types.NamespacedName{Namespace: c.Namespace, Name: certs.AuditKeySecretName}, secret); err != nil {
		return 0, err
	}
	raw := secret.Data[certs.KeyAuditPrivateKey]
	if c.key == nil || !bytes.Equal(raw, c.raw) {
		key, err := certs.ParseAuditKey(raw)
		if err != nil {
			return 0, err
		}
		c.raw, c.key = raw, key
	}
	key := c.key
	return c.Store.Checkpoint(ctx, func(cp *audit.Checkpoint) { cp.Sign(key) })
}
