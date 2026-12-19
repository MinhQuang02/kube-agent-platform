package server

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"log/slog"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/MinhQuang02/kube-agent-platform/internal/audit"
	"github.com/MinhQuang02/kube-agent-platform/internal/certs"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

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
