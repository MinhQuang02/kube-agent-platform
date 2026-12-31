package store

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MinhQuang02/kube-agent-platform/internal/audit"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

func testSigner(t *testing.T) (Signer, map[string]ed25519.PublicKey) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return func(c *audit.Checkpoint) { c.Sign(key) }, map[string]ed25519.PublicKey{audit.KeyID(pub): pub}
}

func verifyChain(t *testing.T, s *Store, keys map[string]ed25519.PublicKey) *audit.Report {
	t.Helper()
	ctx := context.Background()
	records, err := s.AuditRecords(ctx, "team-a", "triage", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	cps, err := s.AuditCheckpoints(ctx, "team-a", "triage")
	if err != nil {
		t.Fatal(err)
	}
	since, err := s.RetainedSince(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return audit.Verify(records, cps, audit.VerifyOptions{Namespace: "team-a", Agent: "triage", Keys: keys, RetainedSince: since})
}

func TestAuditChain(t *testing.T) {
	s := testStore(t, func() time.Time { return base.Add(time.Minute) })
	ctx := context.Background()
	sign, keys := testSigner(t)

	batch := []event.Step{model("s1", "run-1", base, 10), model("s2", "run-1", base.Add(time.Second), 10)}
	if err := s.Record(ctx, batch); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Checkpoint(ctx, sign); err != nil || n != 1 {
		t.Fatalf("checkpoints = %d, %v", n, err)
	}
	// Redelivered steps are not appended again; nothing new to attest.
	if err := s.Record(ctx, batch); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.Checkpoint(ctx, sign); n != 0 {
		t.Errorf("checkpoints without new records = %d", n)
	}
	if err := s.Record(ctx, []event.Step{model("s3", "run-2", base.Add(2*time.Second), 5)}); err != nil {
		t.Fatal(err)
	}

	r := verifyChain(t, s, keys)
	if !r.OK() || r.FirstSeq != 1 || r.LastSeq != 3 || r.Checkpoints != 1 || r.AttestedSeq != 2 {
		t.Fatalf("report = %+v", r)
	}
	if n, _ := s.Checkpoint(ctx, sign); n != 1 {
		t.Errorf("checkpoints after a new record = %d", n)
	}
	if r := verifyChain(t, s, keys); r.AttestedSeq != 3 {
		t.Errorf("attested = %d", r.AttestedSeq)
	}

	// Chains are per agent.
	other := model("o1", "run-o", base, 1)
	other.Agent = "billing"
	if err := s.Record(ctx, []event.Step{other}); err != nil {
		t.Fatal(err)
	}
	records, _ := s.AuditRecords(ctx, "team-a", "billing", 0, 0)
	if len(records) != 1 || records[0].Seq != 1 || records[0].PrevHash != (audit.Hash{}) {
		t.Errorf("records of another agent = %+v", records)
	}
}

func TestAuditDetectsDatabaseTampering(t *testing.T) {
	s := testStore(t, func() time.Time { return base.Add(time.Minute) })
	ctx := context.Background()
	sign, keys := testSigner(t)
	var steps []event.Step
	for i := range 5 {
		steps = append(steps, model(fmt.Sprintf("s%d", i), "run-1", base.Add(time.Duration(i)*time.Second), 10))
	}
	if err := s.Record(ctx, steps); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Checkpoint(ctx, sign); err != nil {
		t.Fatal(err)
	}

	// Someone with access to the database hides a denial.
	if _, err := s.pool.Exec(ctx, `UPDATE kap_steps SET data = jsonb_set(data, '{model}', '"other"') WHERE id = 's2'`); err != nil {
		t.Fatal(err)
	}
	if r := verifyChain(t, s, keys); r.OK() || !strings.Contains(strings.Join(r.Problems, ";"), "record 3 was modified") {
		t.Errorf("modification: %q", r.Problems)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE kap_steps SET data = jsonb_set(data, '{model}', '"gpt"') WHERE id = 's2'`); err != nil {
		t.Fatal(err)
	}
	if r := verifyChain(t, s, keys); !r.OK() {
		t.Fatalf("restored chain: %q", r.Problems)
	}

	if _, err := s.pool.Exec(ctx, `DELETE FROM kap_audit_records WHERE seq = 5`); err != nil {
		t.Fatal(err)
	}
	if r := verifyChain(t, s, keys); r.OK() || !strings.Contains(strings.Join(r.Problems, ";"), "attests record 5, which is missing") {
		t.Errorf("deletion: %q", r.Problems)
	}
}

func TestAuditChainUnderConcurrency(t *testing.T) {
	s := testStore(t, func() time.Time { return base.Add(time.Minute) })
	ctx := context.Background()
	_, keys := testSigner(t)
	var wg sync.WaitGroup
	for w := range 6 {
		wg.Go(func() {
			var batch []event.Step
			for i := range 20 {
				batch = append(batch, model(fmt.Sprintf("w%d-%d", w, i), fmt.Sprintf("run-%d", w), base.Add(time.Duration(i)*time.Millisecond), 1))
			}
			if err := s.Record(ctx, batch); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	r := verifyChain(t, s, keys)
	if !r.OK() || r.Records != 120 || r.LastSeq != 120 {
		t.Errorf("report = %+v", r)
	}
}

func TestAuditRetention(t *testing.T) {
	now := base
	s := testStore(t, func() time.Time { return now })
	ctx := context.Background()
	sign, keys := testSigner(t)
	// Steps of the previous day and of today, and a late step of the
	// previous day that is recorded after today's.
	if err := s.Record(ctx, []event.Step{model("old", "run-old", base.Add(-20*time.Hour), 1)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Checkpoint(ctx, sign); err != nil {
		t.Fatal(err)
	}
	if err := s.Record(ctx, []event.Step{model("new", "run-new", base, 1)}); err != nil {
		t.Fatal(err)
	}
	if err := s.Record(ctx, []event.Step{model("late", "run-old", base.Add(-18*time.Hour), 1)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Checkpoint(ctx, sign); err != nil {
		t.Fatal(err)
	}

	// The previous day's partition is dropped. The chain keeps the suffix
	// from the first record within retention, including the late record,
	// whose step is gone with its partition.
	now = base.Add(30 * time.Hour)
	if err := s.Maintain(ctx, 36*time.Hour); err != nil {
		t.Fatal(err)
	}
	records, _ := s.AuditRecords(ctx, "team-a", "triage", 0, 0)
	if len(records) != 2 || records[0].Seq != 2 || records[1].Data != nil {
		t.Fatalf("records after retention = %+v", records)
	}
	if r := verifyChain(t, s, keys); !r.OK() || r.FirstSeq != 2 || r.PrunedData != 1 || r.Checkpoints != 1 {
		t.Errorf("report = %+v", r)
	}
}

// A chain whose steps all expired before the checkpoint that attests them
// must not look like a chain whose records were deleted.
func TestAuditRetentionOfIdleAgent(t *testing.T) {
	now := base
	s := testStore(t, func() time.Time { return now })
	ctx := context.Background()
	sign, keys := testSigner(t)
	if err := s.Record(ctx, []event.Step{
		model("first", "run-1", base.Add(-20*time.Minute), 1),
		model("last", "run-1", base.Add(-10*time.Minute), 1),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Checkpoint(ctx, sign); err != nil {
		t.Fatal(err)
	}

	// The steps are older than the cutoff, the checkpoint is not.
	now = base.Add(24*time.Hour - 5*time.Minute)
	if err := s.Maintain(ctx, 24*time.Hour); err != nil {
		t.Fatal(err)
	}
	if r := verifyChain(t, s, keys); !r.OK() || r.Records != 1 || r.FirstSeq != 2 || r.Checkpoints != 1 {
		t.Errorf("report while the checkpoint is retained = %+v", r)
	}

	now = base.Add(24*time.Hour + 5*time.Minute)
	if err := s.Maintain(ctx, 24*time.Hour); err != nil {
		t.Fatal(err)
	}
	if r := verifyChain(t, s, keys); !r.OK() || r.Records != 0 {
		t.Errorf("report after the checkpoint expired = %+v", r)
	}
}
