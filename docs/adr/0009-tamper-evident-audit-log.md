# 0009. Tamper-evident audit log

- Status: Proposed
- Date: 2026-12-18

## Context

During an incident review, the record of what an agent did is only useful if it
can be shown not to have been altered, including by someone with access to the
database.

## Decision

Audit records are organized in one append-only chain per agent. Each record
includes the hash of the previous record, computed over a canonical encoding.
The server periodically signs checkpoints that cover the latest hash of every
chain, and checkpoints can be exported to external storage. A verification
command recomputes the chains and checks the signatures.

## Consequences

- Modifying, deleting or reordering records is detected by verification.
- Retention must prune whole chain segments behind a signed checkpoint so that
  the remaining records stay verifiable.
- The signing key must be protected and rotated; checkpoints identify the key
  that signed them.
