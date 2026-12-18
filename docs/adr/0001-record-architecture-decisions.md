# 0001. Record architecture decisions

- Status: Accepted
- Date: 2026-12-18

## Context

The platform makes design choices with lasting consequences for security,
operability and API compatibility. Contributors need to understand why the
system is built the way it is before changing it.

## Decision

Significant architectural decisions are recorded as ADRs in `docs/adr`, using the
template in the [index](README.md). A pull request that changes an accepted
decision adds a new ADR that supersedes the old one.

## Consequences

Design discussions produce a durable record. Writing an ADR adds a small cost to
large changes, which is intended.
