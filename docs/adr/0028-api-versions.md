# 0028. Serve v1beta1 and v1alpha1 with one schema

- Status: Accepted
- Date: 2027-01-01

## Context

`kap.dev/v1alpha1` and `records.kap.dev/v1alpha1` carry no commitment: their fields may change without notice. Operators
who keep agents, policies and budgets in version control need to know that an upgrade of the
platform does not invalidate them, and tools that are built on the API need a version to
rely on.

Since v0.1.0, every change of the API has added optional fields. A review of all resources
before the promotion found names that could be more uniform, such as `credentialsRef` next to
`clientSecretRef`, but no field whose structure or meaning prevents a feature, and none that
misleads. Renaming them would cost every existing manifest more than it gains.

A Kubernetes API can serve several versions of a resource. If their schemas differ, the API
server calls a webhook to convert objects, for every read and write in a version other than
the stored one. While that webhook is unavailable, such objects can be neither read nor
deleted, and neither can their namespaces.

## Decision

**`v1beta1` starts with the schema of `v1alpha1`.** Objects are converted by changing their
`apiVersion`, which the API server does by itself. No webhook is needed, and the version of
a manifest can be changed at any time, in any order, without an effect on the agent.

**The types of one version are maintained.** Controllers, the server and the plugin use
`v1beta1` only. The generator of the CustomResourceDefinitions adds `v1alpha1` as a copy, so
the versions cannot drift apart, and a field that is added later appears in both.

**The server serves the records API in both versions from the same handlers.** They only
differ in the `apiVersion` of the objects, which the server sets to the version of the
request. Each version is registered with its own APIService.

**`v1alpha1` is deprecated and served for at least two further minor releases.** Clients
that use it receive a warning with each response.

**Objects are stored in `v1alpha1` until the next release.** An earlier release can only be
restored if it serves the version of every stored object, and releases before v0.10 serve
only `v1alpha1`. Changing the stored version one release later keeps each upgrade
reversible. For the same reason, objects that the controller creates name their owner in the
stored version: a controller that does not serve the version of an owner reference misses
the changes of the object, for example that the job of a task has finished.

**Compatibility is checked, not only intended.** The CustomResourceDefinitions of every
change are compared with those of the last release. Removed fields, changed types and
stricter validation fail the build.

## Consequences

- Names that the review would have changed stay.
- A change that `v1beta1` does not permit needs another version with its own schema, and
  with it a conversion webhook.
- The CustomResourceDefinitions contain each schema twice, which doubles the size of the
  manifests.
- Objects that the platform creates name their owner in `v1alpha1` until the stored version
  changes. From then on, the controller updates these references when it next applies the
  objects. Those of finished tasks keep them, so before `v1alpha1` is no longer served, the
  references that are left have to be migrated: the garbage collector cannot resolve an
  owner in a version that is not served.

## Alternatives considered

- **Rename fields in `v1beta1` and convert with a webhook.** More uniform names, at the
  price of a component on which reading every governed resource depends.
- **Replace `v1alpha1`.** Existing objects would have to be recreated, which stops the
  agents.
- **Stay on `v1alpha1` until a `v1`.** Without a commitment in between, `v1` would be the
  first version whose stability is tested.
