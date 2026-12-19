package audit

import (
	"crypto/ed25519"
	"fmt"
	"sort"
	"time"
)

// Report is the result of verifying an agent's audit chain.
type Report struct {
	Namespace string `json:"namespace"`
	Agent     string `json:"agent"`
	// FirstSeq and LastSeq delimit the verified records. Records before
	// FirstSeq were removed by the retention policy.
	FirstSeq int64 `json:"firstSeq"`
	LastSeq  int64 `json:"lastSeq"`
	Records  int   `json:"records"`
	// PrunedData counts records whose step data was removed by the retention
	// policy; their place in the chain is still verified.
	PrunedData int `json:"prunedData"`
	// Checkpoints counts the valid checkpoints that match the records.
	Checkpoints int `json:"checkpoints"`
	// AttestedSeq is the highest sequence number covered by a checkpoint;
	// later records are consistent but not attested yet.
	AttestedSeq    int64     `json:"attestedSeq"`
	LastCheckpoint time.Time `json:"lastCheckpoint,omitzero"`
	Problems       []string  `json:"problems,omitempty"`
}

// OK reports whether no problems were found.
func (r *Report) OK() bool { return len(r.Problems) == 0 }

func (r *Report) problem(format string, args ...any) {
	r.Problems = append(r.Problems, fmt.Sprintf(format, args...))
}

// VerifyOptions configures Verify.
type VerifyOptions struct {
	Namespace string
	Agent     string
	// Keys are the trusted public keys, by key ID.
	Keys map[string]ed25519.PublicKey
	// RetainedSince is the time before which step data may have been
	// removed by the retention policy. Missing data of later steps is a
	// problem.
	RetainedSince time.Time
}

// Verify checks the records of a chain, which must be the complete suffix of
// the chain that the store retains, against its checkpoints.
func Verify(records []Record, checkpoints []Checkpoint, o VerifyOptions) *Report {
	r := &Report{Namespace: o.Namespace, Agent: o.Agent, Records: len(records)}
	sort.Slice(records, func(i, j int) bool { return records[i].Seq < records[j].Seq })
	bySeq := make(map[int64]*Record, len(records))
	for i := range records {
		rec := &records[i]
		if i == 0 {
			r.FirstSeq = rec.Seq
			if rec.Seq == 1 && rec.PrevHash != (Hash{}) {
				r.problem("record 1 does not start the chain")
			}
		} else {
			prev := &records[i-1]
			switch {
			case rec.Seq == prev.Seq:
				r.problem("record %d appears more than once", rec.Seq)
				continue
			case rec.Seq == prev.Seq+2:
				r.problem("record %d is missing", prev.Seq+1)
			case rec.Seq != prev.Seq+1:
				r.problem("records %d to %d are missing", prev.Seq+1, rec.Seq-1)
			case rec.PrevHash != prev.Hash:
				r.problem("record %d does not follow record %d", rec.Seq, prev.Seq)
			}
		}
		r.LastSeq = rec.Seq
		bySeq[rec.Seq] = rec
		if len(rec.Data) == 0 {
			r.PrunedData++
			if !rec.StepTime.Before(o.RetainedSince) {
				r.problem("the data of record %d is missing", rec.Seq)
			}
			continue
		}
		want, err := RecordHash(rec.PrevHash, rec.Seq, rec.Data)
		if err != nil {
			r.problem("record %d: %v", rec.Seq, err)
			continue
		}
		if want != rec.Hash {
			r.problem("record %d was modified", rec.Seq)
		}
	}

	for i := range checkpoints {
		c := &checkpoints[i]
		if c.Namespace != o.Namespace || c.Agent != o.Agent {
			continue
		}
		if err := c.VerifySignature(o.Keys); err != nil {
			r.problem("%v", err)
			continue
		}
		switch rec := bySeq[c.Seq]; {
		case len(records) > 0 && c.Seq < r.FirstSeq:
			// The attested record was removed by the retention policy.
			continue
		case rec == nil:
			r.problem("checkpoint of %s attests record %d, which is missing", c.Time.Format(time.RFC3339), c.Seq)
			continue
		case rec.Hash != c.Hash:
			r.problem("record %d does not match the checkpoint of %s", c.Seq, c.Time.Format(time.RFC3339))
			continue
		}
		r.Checkpoints++
		if c.Seq > r.AttestedSeq {
			r.AttestedSeq = c.Seq
		}
		if c.Time.After(r.LastCheckpoint) {
			r.LastCheckpoint = c.Time
		}
	}
	return r
}
