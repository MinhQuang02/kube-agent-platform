# 0012. Serve recorded data through API aggregation

- Status: Accepted
- Date: 2026-12-19
- Supersedes: [0011](0011-runs-api-authorization.md)

## Context

The server's first API for recorded runs authenticated bearer tokens with the
TokenReview API ([ADR 0011](0011-runs-api-authorization.md)). Users whose
kubeconfig authenticates with client certificates, which includes clusters
created by kubeadm and kind, have no bearer token to present. Every client
also had to reach the server's Service, typically through a port forward,
and could not use kubectl.

## Decision

The server serves its user-facing API as the aggregated API
`records.kap.dev/v1alpha1`, registered with the APIService
`v1alpha1.records.kap.dev`. Clients send requests to the Kubernetes API
server, which authenticates them with any of its methods, authorizes them, and
proxies them to the server with the user's identity in request headers.

- **Authentication.** The server trusts the identity headers only on
  connections whose client certificate is issued by the front proxy CA and
  carries an allowed common name, as published by the API server in the
  `kube-system/extension-apiserver-authentication` ConfigMap. The server
  rereads the ConfigMap every minute, so CA rotations take effect.
- **Authorization.** The API server authorizes each request against the
  attributes it derives from the path, and the server checks the same
  attributes again with the SubjectAccessReview API, caching decisions for ten
  seconds:

  | Path under `/apis/records.kap.dev/v1alpha1` | Attributes |
  |---|---|
  | `/runs` | `list` `runs`, cluster-wide |
  | `/namespaces/{ns}/runs` | `list` `runs` |
  | `/namespaces/{ns}/runs/{run}` | `get` `runs` named by the run ID |
  | `/namespaces/{ns}/agents/{agent}/runs[/{run}]` | `get` `agents/runs` named by the agent |
  | `/namespaces/{ns}/agents/{agent}/audit` | `get` `agents/audit` named by the agent |

  The platform's aggregated ClusterRoles grant `runs` and `agents/runs` to the
  built-in `view`, `edit` and `admin` roles, and `agents/audit` to `edit` and
  `admin`.
- **Representation.** Runs are returned as Kubernetes-style objects (`Run`,
  `RunList`) with object metadata. Lists honor `limit`, `continue` and a label
  selector on `kap.dev/agent`, and are returned in the Table format when the
  client asks for it, so `kubectl get runs.records.kap.dev` prints them.
  Errors are returned as `Status` objects.
- **Discovery.** The server serves discovery for the group without
  authentication and without a database, so the APIService stays available
  when recording is not configured. The API is read-only: it supports no
  watch, write or delete verbs, so garbage collection and namespace deletion
  do not depend on listing its resources.
- **Certificates.** The controller maintains the APIService's CA bundle with
  the platform CA, as it does for the webhook configurations.

## Consequences

- Every kubectl user can read runs, whatever their authentication method, and
  in-cluster clients use the API server's address and their service account
  token.
- Clients never send credentials to the platform server.
- When no server replica is available, discovery of the group fails, and
  clients that enumerate all API groups report it as an error; this is common
  to all aggregated APIs. The server runs two replicas with a disruption
  budget.
- The cluster must enable the aggregation layer, which kubeadm, kind and
  managed Kubernetes services do by default.

## Alternatives considered

- Keeping TokenReview authentication leaves certificate-based users without
  access and requires a port forward for every client.
- Proxying through the API server's service proxy removes the user's
  credentials before the request reaches the server, so the server cannot
  identify the user.
