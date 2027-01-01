package store

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/MinhQuang02/kube-agent-platform/internal/audit"
)

type chainKey struct{ namespace, agent string }

func (k chainKey) compare(o chainKey) int {
	return cmp.Or(strings.Compare(k.namespace, o.namespace), strings.Compare(k.agent, o.agent))
}

type chainHead struct {
	seq  int64
	hash audit.Hash
}

// lockChains creates and locks the audit chains of the agents of the steps, and
// returns their heads.
func lockChains(ctx context.Context, tx pgx.Tx, steps *stepRows) (map[chainKey]*chainHead, error) {
	seen := map[chainKey]bool{}
	var namespaces, agents []string
	for i := range steps.ids {
		if k := (chainKey{steps.namespaces[i], steps.agents[i]}); !seen[k] {
			seen[k] = true
			namespaces, agents = append(namespaces, k.namespace), append(agents, k.agent)
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO kap_audit_chains (namespace, agent, seq, hash, updated_at)
		SELECT namespace, agent, 0, $3::bytea, now() FROM unnest($1::text[], $2::text[]) AS a (namespace, agent)
		ORDER BY namespace, agent
		ON CONFLICT DO NOTHING`, namespaces, agents, make([]byte, audit.HashSize)); err != nil {
		return nil, err
	}
	// Rows are locked in the order of the query.
	rows, err := tx.Query(ctx, `SELECT namespace, agent, seq, hash FROM kap_audit_chains
		WHERE (namespace, agent) IN (SELECT * FROM unnest($1::text[], $2::text[]))
		ORDER BY namespace, agent FOR UPDATE`, namespaces, agents)
	if err != nil {
		return nil, err
	}
	heads := map[chainKey]*chainHead{}
	var k chainKey
	var seq int64
	var hash []byte
	_, err = pgx.ForEachRow(rows, []any{&k.namespace, &k.agent, &seq, &hash}, func() error {
		h := &chainHead{seq: seq}
		copy(h.hash[:], hash)
		heads[k] = h
		return nil
	})
	return heads, err
}

// appendToChains appends recorded steps to the audit chains of their agents.
func appendToChains(ctx context.Context, tx pgx.Tx, heads map[chainKey]*chainHead, steps []recordedStep) error {
	var namespaces, agents, ids []string
	var seqs []int64
	var prevs, hashes [][]byte
	var times []time.Time
	changed := map[chainKey]*chainHead{}
	for i := range steps {
		st := &steps[i]
		head := heads[st.chainKey]
		if head == nil {
			return fmt.Errorf("audit chain of %s/%s is not locked", st.namespace, st.agent)
		}
		seq, prev := head.seq+1, head.hash
		hash, err := audit.RecordHash(prev, seq, []byte(st.data))
		if err != nil {
			return err
		}
		namespaces, agents, seqs = append(namespaces, st.namespace), append(agents, st.agent), append(seqs, seq)
		prevs, hashes = append(prevs, prev[:]), append(hashes, hash[:])
		times, ids = append(times, st.time), append(ids, st.id)
		head.seq, head.hash = seq, hash
		changed[st.chainKey] = head
	}
	batch := &pgx.Batch{}
	batch.Queue(`INSERT INTO kap_audit_records (namespace, agent, seq, prev_hash, hash, step_time, step_id)
		SELECT * FROM unnest($1::text[], $2::text[], $3::bigint[], $4::bytea[], $5::bytea[], $6::timestamptz[], $7::text[])`,
		namespaces, agents, seqs, prevs, hashes, times, ids)
	namespaces, agents, seqs, hashes = nil, nil, nil, nil
	for key, head := range changed {
		namespaces, agents = append(namespaces, key.namespace), append(agents, key.agent)
		seqs, hashes = append(seqs, head.seq), append(hashes, head.hash[:])
	}
	batch.Queue(`UPDATE kap_audit_chains c SET seq = h.seq, hash = h.hash, updated_at = now()
		FROM unnest($1::text[], $2::text[], $3::bigint[], $4::bytea[]) AS h (namespace, agent, seq, hash)
		WHERE c.namespace = h.namespace AND c.agent = h.agent`, namespaces, agents, seqs, hashes)
	return tx.SendBatch(ctx, batch).Close()
}

// AuditRecords returns up to limit records of an agent's audit chain from the
// sequence number from on, with the recorded steps.
func (s *Store) AuditRecords(ctx context.Context, namespace, agent string, from int64, limit int) ([]audit.Record, error) {
	if limit <= 0 || limit > MaxPageSize {
		limit = MaxPageSize
	}
	rows, err := s.pool.Query(ctx, `SELECT r.seq, r.prev_hash, r.hash, r.step_time, s.data::text
		FROM kap_audit_records r
		LEFT JOIN kap_steps s ON s.time = r.step_time AND s.id = r.step_id
		WHERE r.namespace = $1 AND r.agent = $2 AND r.seq >= $3
		ORDER BY r.seq LIMIT $4`, namespace, agent, from, limit)
	if err != nil {
		return nil, err
	}
	records, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (audit.Record, error) {
		var rec audit.Record
		var prev, hash []byte
		var data *string
		if err := row.Scan(&rec.Seq, &prev, &hash, &rec.StepTime, &data); err != nil {
			return rec, err
		}
		copy(rec.PrevHash[:], prev)
		copy(rec.Hash[:], hash)
		if data != nil {
			rec.Data = json.RawMessage(*data)
		}
		return rec, nil
	})
	if records == nil {
		records = []audit.Record{}
	}
	return records, err
}

// AuditCheckpoints returns the checkpoints of an agent's chain.
func (s *Store) AuditCheckpoints(ctx context.Context, namespace, agent string) ([]audit.Checkpoint, error) {
	rows, err := s.pool.Query(ctx, `SELECT seq, hash, time, key_id, signature FROM kap_audit_checkpoints
		WHERE namespace = $1 AND agent = $2 ORDER BY seq`, namespace, agent)
	if err != nil {
		return nil, err
	}
	cps, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (audit.Checkpoint, error) {
		c := audit.Checkpoint{Namespace: namespace, Agent: agent}
		var hash []byte
		err := row.Scan(&c.Seq, &hash, &c.Time, &c.KeyID, &c.Signature)
		copy(c.Hash[:], hash)
		c.Time = c.Time.UTC()
		return c, err
	})
	if cps == nil {
		cps = []audit.Checkpoint{}
	}
	return cps, err
}

// RetainedSince returns the start of the oldest step partition. Steps before
// it were removed by the retention policy.
func (s *Store) RetainedSince(ctx context.Context) (time.Time, error) {
	rows, err := s.pool.Query(ctx, `SELECT c.relname FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid
		WHERE i.inhparent = 'kap_steps'::regclass`)
	if err != nil {
		return time.Time{}, err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return time.Time{}, err
	}
	var oldest time.Time
	for _, name := range names {
		d, err := time.Parse("20060102", strings.TrimPrefix(name, "kap_steps_p"))
		if err != nil {
			continue
		}
		if oldest.IsZero() || d.Before(oldest) {
			oldest = d
		}
	}
	return oldest, nil
}

// Signer signs audit checkpoints.
type Signer func(*audit.Checkpoint)

// Checkpoint signs the head of every audit chain that advanced since its last
// checkpoint, and returns the number of checkpoints created. It is safe to
// call concurrently from several replicas.
func (s *Store) Checkpoint(ctx context.Context, sign Signer) (int, error) {
	now := s.now().UTC().Truncate(time.Microsecond)
	created := 0
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var locked bool
		if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, int64(checkpointLockKey)).Scan(&locked); err != nil || !locked {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT c.namespace, c.agent, c.seq, c.hash FROM kap_audit_chains c
			WHERE c.seq > 0 AND c.seq > coalesce((SELECT max(seq) FROM kap_audit_checkpoints p
			    WHERE p.namespace = c.namespace AND p.agent = c.agent), 0)`)
		if err != nil {
			return err
		}
		var cps []audit.Checkpoint
		var c audit.Checkpoint
		var hash []byte
		if _, err := pgx.ForEachRow(rows, []any{&c.Namespace, &c.Agent, &c.Seq, &hash}, func() error {
			cp := audit.Checkpoint{Namespace: c.Namespace, Agent: c.Agent, Seq: c.Seq, Time: now}
			copy(cp.Hash[:], hash)
			cps = append(cps, cp)
			return nil
		}); err != nil {
			return err
		}
		rowsToCopy := make([][]any, 0, len(cps))
		for i := range cps {
			sign(&cps[i])
			cp := &cps[i]
			rowsToCopy = append(rowsToCopy, []any{cp.Namespace, cp.Agent, cp.Seq, cp.Hash[:], cp.Time, cp.KeyID, cp.Signature})
		}
		if len(rowsToCopy) == 0 {
			return nil
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"kap_audit_checkpoints"},
			[]string{"namespace", "agent", "seq", "hash", "time", "key_id", "signature"}, pgx.CopyFromRows(rowsToCopy)); err != nil {
			return err
		}
		created = len(rowsToCopy)
		return nil
	})
	return created, err
}

// pruneAudit removes the audit records of steps older than cutoff that
// precede, in their chain, every newer record, so that each chain keeps a
// complete suffix, and the checkpoints of removed records.
//
// If all records of a chain are older than cutoff, those from the latest
// checkpoint that is not older remain until it expires too. A checkpoint
// without records is what a chain with deleted records looks like.
func pruneAudit(ctx context.Context, tx pgx.Tx, cutoff time.Time) error {
	if _, err := tx.Exec(ctx, `DELETE FROM kap_audit_records r
		USING (
		    SELECT c.namespace, c.agent, coalesce(
		        min(c.seq) FILTER (WHERE c.step_time >= $1),
		        (SELECT max(p.seq) FROM kap_audit_checkpoints p
		            WHERE p.namespace = c.namespace AND p.agent = c.agent AND p.time >= $1),
		        max(c.seq) + 1
		    ) AS keep_from
		    FROM kap_audit_records c GROUP BY c.namespace, c.agent
		) k
		WHERE r.namespace = k.namespace AND r.agent = k.agent AND r.seq < k.keep_from`, cutoff); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM kap_audit_checkpoints p
		WHERE p.time < $1 AND p.seq < coalesce((SELECT min(seq) FROM kap_audit_records r
		    WHERE r.namespace = p.namespace AND r.agent = p.agent), p.seq + 1)`, cutoff)
	return err
}
