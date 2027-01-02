# 0029. Migrate stored objects in the controller

- Status: Accepted
- Date: 2027-01-02

## Context

Since v0.10.0, the CustomResourceDefinitions of `kap.dev` serve `v1beta1` and `v1alpha1`
with one schema and store objects in `v1alpha1`, so that v0.9.0 could still be restored
([0028](0028-api-versions.md)). That release is no longer the previous one, and the stored
version can change.

Changing it affects new writes only. An object stays in the version in which it was last
written, and the definition lists every version that may still be in the database in
`status.storedVersions`. A version on that list cannot be removed from the definition.
Before `v1alpha1` can be removed, every object has to be written again and the list has to
be changed, and references to owners in that version have to be replaced, since the garbage
collector cannot resolve an owner in a version that is not served.

## Decision

**Objects are stored in `v1beta1`.** The release before this one serves it, so this upgrade
can be reversed.

**The controller migrates what is stored in another version.** The leader compares the
stored versions of each definition with its storage version one minute after it starts, by
when every API server follows the new definitions. If they differ, it writes the status of
each object without changing it. The API server notices that the encoding differs and stores
the object again; the specification, the generation and the ownership of fields stay as they
are. The stored versions of the definition are reduced to the current one only after every
object was written, and only if the definition has not changed in the meantime.

**References to owners are migrated at the same time.** The controller applies most objects
again when it starts, with their current owner. It changes the references of those that it
does not apply again: revisions, and the jobs and sandbox claims of finished tasks.

The controller may read the definitions of the platform and update their status. It may not
change their specification, or any other definition.

## Consequences

- An upgrade needs no manual step, and an interrupted migration continues when the
  controller next starts or after five minutes.
- Every object is written once after the upgrade. This takes seconds for hundreds of agents.
- Releases before v0.10 cannot be restored after the upgrade: the API server rejects their
  definitions, because they do not serve the stored version.
- A rollback to v0.10 stores new objects in `v1alpha1` again. The next upgrade repeats the
  migration.
- The same mechanism applies to every later version.

## Alternatives considered

- **The StorageVersionMigration API of Kubernetes.** It does the same, but is not enabled by
  default on the Kubernetes versions that the platform supports.
- **The external storage version migrator.** Another component to install and upgrade, for
  one migration in many releases.
- **A documented command.** An operator who skips it notices only when a later release cannot
  be installed.
