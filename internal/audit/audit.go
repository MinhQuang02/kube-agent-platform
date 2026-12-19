// Package audit implements the tamper-evident audit log of agents.
//
// Every recorded step is appended to the hash chain of its agent: the hash of
// a record covers the hash of the previous record, the record's sequence
// number and the canonical encoding of the step. The server periodically
// signs the head of every chain with an Ed25519 key. A verifier recomputes the
// chain and checks it against the signed checkpoints, which detects records
// that were modified, removed, inserted or reordered before the latest
// checkpoint.
package audit

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"
)

// HashSize is the size of record hashes.
const HashSize = sha256.Size

// Hash is the hash of an audit record.
type Hash [HashSize]byte

// String returns the hash in hexadecimal.
func (h Hash) String() string { return hex.EncodeToString(h[:]) }

// MarshalText implements encoding.TextMarshaler.
func (h Hash) MarshalText() ([]byte, error) { return []byte(h.String()), nil }

// UnmarshalText implements encoding.TextUnmarshaler.
func (h *Hash) UnmarshalText(b []byte) error {
	n, err := hex.Decode(h[:], b)
	if err != nil || n != HashSize || len(b) != 2*HashSize {
		return fmt.Errorf("invalid hash %q", b)
	}
	return nil
}

const recordDomain = "kap-audit-record/v1"

// Canonical returns the canonical encoding of a JSON document: objects with
// keys in sorted order, no insignificant whitespace, and numbers and strings
// as written. Documents that are equal as JSON values have the same encoding,
// independently of how they were stored.
func Canonical(doc []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(doc))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("decoding the record: %w", err)
	}
	if dec.More() {
		return nil, errors.New("the record contains more than one JSON value")
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// RecordHash computes the hash of the record with sequence number seq and
// data, which follows the record with hash prev. The first record of a chain
// has sequence number 1 and follows the zero hash.
func RecordHash(prev Hash, seq int64, data []byte) (Hash, error) {
	canonical, err := Canonical(data)
	if err != nil {
		return Hash{}, err
	}
	h := sha256.New()
	h.Write([]byte(recordDomain))
	h.Write(prev[:])
	var n [8]byte
	binary.BigEndian.PutUint64(n[:], uint64(seq))
	h.Write(n[:])
	h.Write(canonical)
	var out Hash
	copy(out[:], h.Sum(nil))
	return out, nil
}

// Record is an entry of an agent's audit chain.
type Record struct {
	Seq      int64 `json:"seq"`
	PrevHash Hash  `json:"prevHash"`
	Hash     Hash  `json:"hash"`
	// StepTime is the time of the recorded step.
	StepTime time.Time `json:"stepTime"`
	// Data is the step as recorded, or empty if it was removed by the
	// retention policy.
	Data json.RawMessage `json:"data,omitempty"`
}

// Checkpoint attests the head of an agent's chain at a point in time.
type Checkpoint struct {
	Namespace string    `json:"namespace"`
	Agent     string    `json:"agent"`
	Seq       int64     `json:"seq"`
	Hash      Hash      `json:"hash"`
	Time      time.Time `json:"time"`
	KeyID     string    `json:"keyID"`
	Signature []byte    `json:"signature"`
}

const checkpointDomain = "kap-audit-checkpoint/v1"

// message returns the signed content of a checkpoint.
func (c *Checkpoint) message() []byte {
	var b bytes.Buffer
	for _, field := range []string{
		checkpointDomain, c.Namespace, c.Agent, strconv.FormatInt(c.Seq, 10), c.Hash.String(),
		c.Time.UTC().Format(time.RFC3339Nano), c.KeyID,
	} {
		b.WriteString(field)
		b.WriteByte('\n')
	}
	return b.Bytes()
}

// KeyID identifies an Ed25519 public key.
func KeyID(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:8])
}

// Sign signs the checkpoint.
func (c *Checkpoint) Sign(key ed25519.PrivateKey) {
	c.KeyID = KeyID(key.Public().(ed25519.PublicKey))
	c.Signature = ed25519.Sign(key, c.message())
}

// VerifySignature checks the checkpoint's signature with the key it names.
func (c *Checkpoint) VerifySignature(keys map[string]ed25519.PublicKey) error {
	pub, ok := keys[c.KeyID]
	if !ok {
		return fmt.Errorf("checkpoint of sequence %d is signed with unknown key %s", c.Seq, c.KeyID)
	}
	if !ed25519.Verify(pub, c.message(), c.Signature) {
		return fmt.Errorf("checkpoint of sequence %d has an invalid signature", c.Seq)
	}
	return nil
}
