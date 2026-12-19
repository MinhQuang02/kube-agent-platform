package audit

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestCanonical(t *testing.T) {
	a, err := Canonical([]byte(`{"b": 1.50, "a": {"y": "<x>", "x": [true, null]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if string(a) != `{"a":{"x":[true,null],"y":"<x>"},"b":1.50}` {
		t.Errorf("canonical = %s", a)
	}
	b, _ := Canonical([]byte("{\"a\":{\"x\":[true,null],\"y\":\"\\u003cx>\"},\n \"b\":1.50}"))
	if !bytes.Equal(a, b) {
		t.Errorf("equal documents encode differently: %s and %s", a, b)
	}
	for _, bad := range []string{`{`, `{} {}`, ``} {
		if _, err := Canonical([]byte(bad)); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestHashRoundTrip(t *testing.T) {
	h, err := RecordHash(Hash{}, 1, []byte(`{"kind":"ModelCall"}`))
	if err != nil {
		t.Fatal(err)
	}
	text, _ := json.Marshal(h)
	var back Hash
	if err := json.Unmarshal(text, &back); err != nil || back != h {
		t.Errorf("round trip = %v, %v", back, err)
	}
	if err := back.UnmarshalText([]byte("abc")); err == nil {
		t.Error("short hash accepted")
	}
	other, _ := RecordHash(Hash{}, 2, []byte(`{"kind":"ModelCall"}`))
	if other == h {
		t.Error("the sequence number does not affect the hash")
	}
}

// chain builds n records with the given step data.
func chain(t *testing.T, n int) []Record {
	t.Helper()
	var records []Record
	var prev Hash
	for i := 1; i <= n; i++ {
		data := fmt.Appendf(nil, `{"id":"s%d","kind":"ToolCall"}`, i)
		h, err := RecordHash(prev, int64(i), data)
		if err != nil {
			t.Fatal(err)
		}
		records = append(records, Record{Seq: int64(i), PrevHash: prev, Hash: h, Data: data,
			StepTime: time.Date(2026, 12, 19, 10, 0, i, 0, time.UTC)})
		prev = h
	}
	return records
}

func signer(t *testing.T) (ed25519.PrivateKey, map[string]ed25519.PublicKey) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key, map[string]ed25519.PublicKey{KeyID(pub): pub}
}

func checkpoint(key ed25519.PrivateKey, r Record) Checkpoint {
	c := Checkpoint{Namespace: "team-a", Agent: "triage", Seq: r.Seq, Hash: r.Hash, Time: r.StepTime.Add(time.Minute)}
	c.Sign(key)
	return c
}

func verify(records []Record, cps []Checkpoint, keys map[string]ed25519.PublicKey) *Report {
	return Verify(records, cps, VerifyOptions{Namespace: "team-a", Agent: "triage", Keys: keys})
}

func TestVerifyIntactChain(t *testing.T) {
	key, keys := signer(t)
	records := chain(t, 10)
	cps := []Checkpoint{checkpoint(key, records[3]), checkpoint(key, records[7])}
	r := verify(records, cps, keys)
	if !r.OK() || r.FirstSeq != 1 || r.LastSeq != 10 || r.Checkpoints != 2 || r.AttestedSeq != 8 {
		t.Errorf("report = %+v", r)
	}
}

func TestVerifyDetectsTampering(t *testing.T) {
	key, keys := signer(t)
	for _, tt := range []struct {
		name   string
		mutate func([]Record, []Checkpoint) ([]Record, []Checkpoint)
		want   string
	}{
		{"modified data", func(r []Record, c []Checkpoint) ([]Record, []Checkpoint) {
			r[2].Data = json.RawMessage(`{"id":"s3","kind":"ModelCall"}`)
			return r, c
		}, "record 3 was modified"},
		{"deleted record", func(r []Record, c []Checkpoint) ([]Record, []Checkpoint) {
			return append(r[:4], r[5:]...), c
		}, "record 5 is missing"},
		{"rewritten chain after a modification", func(r []Record, c []Checkpoint) ([]Record, []Checkpoint) {
			// Rehashing every later record keeps the chain consistent but
			// contradicts the signed checkpoint.
			r[1].Data = json.RawMessage(`{"id":"s2","kind":"Egress"}`)
			for i := 1; i < len(r); i++ {
				r[i].PrevHash = r[i-1].Hash
				r[i].Hash, _ = RecordHash(r[i].PrevHash, r[i].Seq, r[i].Data)
			}
			return r, c
		}, "record 6 does not match the checkpoint"},
		{"truncated tail", func(r []Record, c []Checkpoint) ([]Record, []Checkpoint) {
			return r[:5], c
		}, "attests record 6, which is missing"},
		{"forged checkpoint", func(r []Record, c []Checkpoint) ([]Record, []Checkpoint) {
			c[0].Seq = 7
			return r, c
		}, "invalid signature"},
		{"reordered records", func(r []Record, c []Checkpoint) ([]Record, []Checkpoint) {
			r[3].Data, r[4].Data = r[4].Data, r[3].Data
			return r, c
		}, "record 4 was modified"},
		{"missing data within retention", func(r []Record, c []Checkpoint) ([]Record, []Checkpoint) {
			r[8].Data = nil
			return r, c
		}, "the data of record 9 is missing"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			records := chain(t, 10)
			cps := []Checkpoint{checkpoint(key, records[5])}
			records, cps = tt.mutate(records, cps)
			r := verify(records, cps, keys)
			if r.OK() || !strings.Contains(strings.Join(r.Problems, "; "), tt.want) {
				t.Errorf("problems = %q, want %q", r.Problems, tt.want)
			}
		})
	}
}

func TestVerifyAfterRetention(t *testing.T) {
	key, keys := signer(t)
	records := chain(t, 10)
	cps := []Checkpoint{checkpoint(key, records[1]), checkpoint(key, records[8])}
	// Records 1 to 3 were removed, and the data of record 4 too.
	kept := records[3:]
	kept[0].Data = nil
	r := Verify(kept, cps, VerifyOptions{Namespace: "team-a", Agent: "triage", Keys: keys,
		RetainedSince: records[4].StepTime})
	if !r.OK() || r.FirstSeq != 4 || r.PrunedData != 1 || r.Checkpoints != 1 {
		t.Errorf("report = %+v", r)
	}
}

func TestVerifyUnknownKey(t *testing.T) {
	key, _ := signer(t)
	_, otherKeys := signer(t)
	records := chain(t, 3)
	r := verify(records, []Checkpoint{checkpoint(key, records[2])}, otherKeys)
	if r.OK() || !strings.Contains(r.Problems[0], "unknown key") {
		t.Errorf("problems = %q", r.Problems)
	}
}
