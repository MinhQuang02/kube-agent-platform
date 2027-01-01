# API versions and compatibility

The platform has two API groups: `kap.dev`, the resources that configure agents, and
`records.kap.dev`, which serves [what agents did](api.md). Both are served in two versions:

| Version | Status | Served |
|---|---|---|
| `v1beta1` | Current | Since v0.10.0 |
| `v1alpha1` | Deprecated in v0.10.0 | Since v0.1.0, at least through v0.12 |

Both versions have the same fields. Every object can be read and written in either, whatever
version it was created with. Requests for `v1alpha1` are answered with a warning that names
the replacement, which kubectl displays.

## What to rely on

Within `v1beta1`:

- A field is not removed or renamed, its type does not change, and its values keep their
  meaning.
- Validation does not become stricter, so that an object that was accepted stays valid.
- New optional fields and new values of enumerations may be added. Clients should ignore
  fields that they do not know.

A change that breaks these rules requires a new version. Both versions are then served for
at least two further minor releases, and the older one is deprecated.

The names of labels and annotations under `kap.dev`, of the reasons of conditions, and of
the metrics are part of the same commitment, and so is the format of approval
notifications. The protocol between the sidecar, the node
agent and the server is not an API: only the components of the platform use it.

## Move to v1beta1

Change the `apiVersion` of manifests from `kap.dev/v1alpha1` to `kap.dev/v1beta1`, including
the `scaleTargetRef` of a HorizontalPodAutoscaler and the `ownerReferences` of objects that
belong to agents. Nothing else changes, and applying the manifest in the new version neither
changes the agent nor restarts its pods.

Clients of the records API replace `/apis/records.kap.dev/v1alpha1` in paths, and
`records.kap.dev/v1alpha1` in the `apiVersion` of scores and decisions that they send.
Commands such as `kubectl get runs.records.kap.dev` use the current version by themselves.

Find manifests and scripts to change, for example in a Git repository:

```sh
grep -rl "kap.dev/v1alpha1" .
```

Resources in the cluster need no change, and neither do RBAC rules, which apply to all
versions of a group.

## Stored version

The API server stores the objects of `kap.dev` in one of the versions and converts them when they are read.
It stores `v1alpha1` for now: releases before v0.10 serve only that version, so an
installation can be rolled back to them as long as no object is stored in another. A later
release changes the stored version, and its notes describe the steps of the upgrade.

## Versions of components

| Component | Supported |
|---|---|
| Controller, server and console | The same version; they are released and upgraded together. |
| Sidecar | Older than the server. Pods keep their sidecar until they are recreated; the [runbook](../operations/runbook.md#upgrades) lists what older sidecars do not enforce. |
| CustomResourceDefinitions | At least as new as the controller. The chart upgrades both; with `crds.install=false`, apply the CRDs first. |
| `kubectl kap` | The version of the platform. An older plugin works as long as the platform serves the API version that it uses; a newer one may need a newer platform. Plugins since v0.10.0 need a platform of v0.10.0 or later. |
