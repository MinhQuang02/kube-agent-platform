# Security Policy

Kube Agent Platform governs what AI agents are allowed to do, so we treat
vulnerabilities that let an agent bypass its controls as critical.

## Supported versions

Security fixes are applied to the `main` branch and included in the next
release. Only the latest release is supported. Release notes list fixed
vulnerabilities under *Security*.

## Reporting a vulnerability

Please **do not** open a public issue. Report vulnerabilities privately through
[GitHub private vulnerability reporting](https://github.com/MinhQuang02/kube-agent-platform/security/advisories/new).

Include as much of the following as you can:

- the affected component (controller, data plane, server, CLI, manifests) and version or commit;
- a description of the issue and its impact;
- steps or manifests to reproduce it;
- any known mitigations.

We aim to acknowledge reports within three business days and to agree on a
disclosure timeline with the reporter. We will credit reporters in the advisory
unless they prefer to remain anonymous.

## Scope

Examples of issues we consider vulnerabilities:

- an agent reaching a model, tool or host that it was not granted;
- an agent reading provider or tool credentials held by the platform;
- an agent exceeding run limits or budgets by circumventing enforcement;
- tampering with recorded runs or audit records without detection;
- privilege escalation through the controller's or server's permissions.
