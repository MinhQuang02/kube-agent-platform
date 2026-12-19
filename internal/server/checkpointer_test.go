package server

import (
	"context"
	"log/slog"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/MinhQuang02/kube-agent-platform/internal/audit"
	"github.com/MinhQuang02/kube-agent-platform/internal/certs"
	"github.com/MinhQuang02/kube-agent-platform/internal/store"
)

type fakeCheckpointStore struct {
	signed []audit.Checkpoint
}

func (f *fakeCheckpointStore) Checkpoint(_ context.Context, sign store.Signer) (int, error) {
	cp := audit.Checkpoint{Namespace: "team-a", Agent: "triage", Seq: 1, Time: time.Now().UTC()}
	sign(&cp)
	f.signed = append(f.signed, cp)
	return 1, nil
}

func TestCheckpointerUsesTheCurrentKey(t *testing.T) {
	c := fake.NewClientBuilder().Build()
	ctx := context.Background()
	keys := &certs.AuditKeys{Client: c, Namespace: "kap-system"}
	first, err := keys.Ensure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	st := &fakeCheckpointStore{}
	cp := &Checkpointer{Store: st, Reader: c, Namespace: "kap-system", Logger: slog.Default()}
	if _, err := cp.Run(ctx); err != nil {
		t.Fatal(err)
	}

	// Rotate the key: the next round signs with the new one.
	if err := c.Delete(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "kap-system", Name: certs.AuditKeySecretName}}); err != nil {
		t.Fatal(err)
	}
	second, err := keys.Ensure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cp.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if len(st.signed) != 2 || st.signed[0].KeyID != first || st.signed[1].KeyID != second {
		t.Fatalf("signed with %q, %q; keys %s, %s", st.signed[0].KeyID, st.signed[1].KeyID, first, second)
	}

	cm := &corev1.ConfigMap{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: "kap-system", Name: certs.AuditPublicKeysConfigMapName}, cm); err != nil {
		t.Fatal(err)
	}
	pubs, err := certs.ParseAuditPublicKeys(cm.Data)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range st.signed {
		if err := s.VerifySignature(pubs); err != nil {
			t.Errorf("checkpoint signed with %s: %v", s.KeyID, err)
		}
	}

	// Without a key, no checkpoint is signed.
	empty := &Checkpointer{Store: st, Reader: fake.NewClientBuilder().Build(), Namespace: "kap-system", Logger: slog.Default()}
	if _, err := empty.Run(ctx); err == nil {
		t.Error("checkpoint without a key")
	}
}
