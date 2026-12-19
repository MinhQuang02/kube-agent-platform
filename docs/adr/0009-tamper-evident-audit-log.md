# 0009. Tamper-evident audit log

- Status: Accepted
- Date: 2026-12-19

## Context

During an incident review, the record of what an agent did is only useful if it
can be shown not to have been altered, including by someone with write access
to the database. The recorded steps are already stored in PostgreSQL
([ADR 0007](0007-store-runs-outside-etcd.md)); they need to be bound together
so that modifications, deletions and reordering are detectable, without a
second copy of every step.

## Decision

**One hash chain per agent.** Every recorded step is appended to the chain of
its agent, in the transaction that records it. The record of a step stores its
sequence number in the chain, the hash of the previous record and its own
hash; the step stays in the step table and is referenced by its time and ID.
The hash is

```text
SHA-256("kap-audit-record/v1" || previous hash || big-endian uint64 sequence || canonical step)
```

where the canonical step is the JSON document of the step with object keys
sorted, no insignificant whitespace and no HTML escaping. The first record of a
chain has sequence number 1 and a previous hash of 32 zero bytes. Steps that
are delivered more than once are appended once. Batches of the same agent are
serialized by a row lock on the head of its chain; locks are taken in a fixed
order to avoid deadlocks.

**Signed checkpoints.** Every five minutes, one server replica signs the head
(sequence number and hash) of every chain that advanced since its last
checkpoint, with an Ed25519 key. The signed message names the format version,
the namespace, the agent, the sequence number, the hash, the time and the ID of
the key, which is the first eight bytes of the SHA-256 of the public key, in
hexadecimal.

**Keys.** The controller generates the signing key in the `kap-audit-key`
Secret of the platform namespace and publishes its public key in the
`kap-audit-public-keys` ConfigMap, one entry per key ID. Deleting the Secret
rotates the key: a new key is generated and published next to the earlier ones,
which remain published so that existing checkpoints stay verifiable. The server
reads the Secret before each round of checkpoints, so rotations take effect
without a restart.

**Export and verification.** The server exports the chain of an agent, with
the referenced steps and the checkpoints, to users who may get the
`agents/audit` subresource, which the built-in `admin` and `edit` roles grant.
Verification recomputes every hash from the steps, checks the links and the
sequence numbers, and checks each checkpoint's signature against the published
keys and its hash against the record it attests.

**Retention.** Records are removed with their steps' retention period, always
as a prefix of the chain, so that the remaining records form a contiguous
suffix whose first record links to a removed one. A step that falls out of
retention while later records of its chain are kept leaves its record in place
without data; verification reports it as pruned when its time precedes the
retention boundary and as missing otherwise. Checkpoints are removed when the
records they attest are gone.

## Consequences

- Modifying, deleting, reordering or inserting steps or records is detected by
  verification, as is truncating the chain behind its latest checkpoint.
- Records appended after the latest checkpoint can be removed from the end of
  the chain without detection until the next checkpoint; the window is the
  checkpoint interval.
- Someone who holds the signing key and write access to the database can
  rewrite a chain consistently. Exporting checkpoints to storage outside the
  cluster's control narrows this, and is planned.
- Recording a batch takes row locks on the chains of its agents, which
  serializes concurrent recordings of the same agent.
- The chain attests what the server recorded. Steps that a compromised sidecar
  never reported cannot be attested.

## Alternatives considered

- A single global chain is simpler to checkpoint but serializes all recording
  and makes per-agent export and retention impossible without the whole chain.
- Signing every record removes the checkpoint window but adds a signature to
  the recording path of every step.
- An external transparency log provides stronger guarantees but adds an
  operational dependency; it can consume the checkpoints later.
