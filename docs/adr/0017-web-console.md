# 0017. Serve the web console as a credential-forwarding client of the Kubernetes API

- Status: Accepted
- Date: 2026-12-19

## Context

Operators need a console to see the fleet, investigate runs, review access
graphs, verify audit chains and act on agents during an incident. All of this
data is already served through the Kubernetes API: agents, policies and
budgets as `kap.dev` resources, and runs, steps, summaries, access graphs and
audit chains through the aggregated `records.kap.dev` API, authorized with
the cluster's RBAC rules. A console with an identity and a data path of its
own would duplicate that authorization, and a console that reads with a
privileged service account would let any of its users see what the service
account sees.

## Decision

The console, `kap-console`, is a Deployment installed with the platform that
serves a single-page application and a small backend on the same origin. The
backend holds no authority of its own over the data it shows: it forwards each
request to the Kubernetes API server with the signed-in user's credential, so
the API server and the records API authorize every request as they authorize
kubectl.

- **Authentication.** The console supports two modes. In `token` mode, a
  user signs in with a bearer token the API server accepts, such as an OIDC
  ID token or a token from `kubectl create token`; the console validates it
  with a SelfSubjectReview and keeps it in an encrypted, HTTP-only,
  `SameSite=Strict` session cookie, never in the browser's script-accessible
  storage. In `header` mode, an authenticating reverse proxy in front of the
  console, such as oauth2-proxy, sends the user's token in the
  `Authorization` header of every request.
- **Forwarding.** `/api/k8s/` forwards to the API server a fixed set of
  requests: reads of `kap.dev` and `records.kap.dev` resources, of
  namespaces, pods and events; merge patches of agents, which suspend,
  quarantine and stop runs; and SelfSubjectAccessReviews, with which the
  application shows only the actions a user may take. The backend replaces
  the request's credentials with the user's token and removes cookies and
  impersonation headers. Other paths, such as secrets, `exec` and
  `portforward`, are refused, so a stolen session cannot be used beyond the
  console's own operations.
- **Cross-site requests.** Session cookies are `SameSite=Strict`, and API
  requests must carry a custom header that browsers do not send across
  origins without a preflight the console never approves.
- **Audit verification.** The backend verifies audit chains with the same
  code as `kubectl kap audit verify`: it reads the chain with the user's
  credential and the published public keys with its own service account,
  whose only permission is to read the `kap-audit-public-keys` ConfigMap.
- **Application.** The application is written in TypeScript with React and
  built with Vite; its assets are embedded in the backend's binary, so the
  console ships as one image. Data is polled rather than watched, since
  records are not watchable.

## Consequences

- Users see and do in the console exactly what their RBAC permissions allow,
  and the console's compromise does not expose data beyond the sessions it
  holds.
- The console can be removed or scaled without affecting governance; it has no
  storage.
- Users need a credential the API server accepts. Clusters that authenticate
  users only with client certificates must issue tokens, through OIDC or
  service accounts, to use the console.
- Replicas must share the session key. The controller creates it in a Secret,
  as it creates the audit signing key.

## Alternatives considered

- **Impersonation.** A backend with the `impersonate` permission could sign
  users in with its own OIDC flow and impersonate them. It would hold a
  permission equivalent to every user's, and its compromise would expose the
  whole cluster.
- **A console API of its own.** A backend that reads the data itself and
  filters it per user would duplicate the RBAC authorization that the records
  API already performs.
- **Tokens in browser storage.** Keeping the token in local storage and
  calling the API server from the browser would require CORS on the API
  server and expose the token to any script injected into the page.
