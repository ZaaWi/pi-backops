# LabOps authentication checkpoint — 2026-09-16

**Superseded status:** private-CA HTTPS is now deployed with operator approval.
See [current access, verification, and renewal instructions](LABOPS-HTTPS.md).
The remainder of this file preserves the pre-deployment investigation.

## Normal browser access — follow-up

The operator requires regular browser access, not a tunnel-based workflow.
Prepared locally: an HTTPS-only Traefik router using `labops-tls`, plus a
NetworkPolicy allowance restricted to the verified Traefik instance in
`kube-system` on TCP 8080. No global Traefik changes are needed.

The current hostname is still `labops.pi`; certificate provisioning and live
rollout are pending the domain/trust decision. Prefer an owned domain with local
DNS pointing at the LAN ingress and automated ACME DNS-01 certificate renewal.
DNS-01 does not require exposing LabOps to the Internet. Use narrowly scoped DNS
credentials; do not request them in chat. Public certificates disclose their
names in certificate-transparency logs. If no owned domain is available, use a
private CA with explicit device trust and a documented renewal/recovery process.
Do not use K3s' cluster CA or exposed historical private keys for browser trust.

An HTTP-to-HTTPS redirect should be added for the final chosen hostname only;
the HTTP router must never carry BasicAuth. Until then, the staged application
router only binds `websecure`. Never treat Traefik's fallback certificate or a
browser warning bypass as successful TLS verification.

The historical notes below describe the initial audit, not the staged manifests.

Scope: repair the user's LabOps authentication setup only. No provider-key,
gateway, sealing-key, or other cluster changes are authorized by this task.

## Confirmed

- Live Ingress `labops/labops` routes `labops.pi` through Traefik and references
  `labops-labops-auth@kubernetescrd`.
- Middleware `labops/labops-auth` references `labops-auth-secret`; the previous
  Secret inventory located that Secret in `default`, not `labops`.
- The local Kustomization lacked a namespace for its generated Secret.
- The live Ingress has no TLS configuration. Traefik has a `websecure`
  entrypoint, but no cert-manager resources are available.
- The repository NetworkPolicy denies all ingress to LabOps pods. HTTPS ingress
  will also need a narrowly scoped Traefik allowance, after verifying live policy
  and Traefik pod labels. Do not remove the policy or allow all callers.
- `labops/users` is ignored by Git; its contents were not displayed or changed.

## Local changes only

- Set the Kustomization namespace to `labops`.
- Set BasicAuth `removeHeader: true` so the upstream application does not receive
  the login Authorization header.
- `git diff --check` passed. YAML parser validation could not run because local
  PyYAML is absent; no local kubectl/kustomize was found. Cluster validation is
  still required before applying.

No live resources were changed during this authentication repair pass. Do not
apply the entire Kustomization yet: fixing authentication without securing the
transport would enable password use over HTTP.

## Pending access decision and verification

Choose SSH-tunnel-only access (disable only the LabOps Ingress), an existing
trusted TLS certificate, or a new lab certificate explicitly trusted on operator
devices. Do not install trust roots, issue certificates, or alter shared Traefik
settings without that decision.

For HTTPS: restrict this router to TLS, establish certificate trust, reconcile
the auth Secret into `labops` without printing it or copying its last-applied
annotation, and allow only verified Traefik pods through NetworkPolicy. Preserve
the original Secret until its other consumers are checked; do not delete it.

Verify anonymous and incorrect-password requests cannot access either `/` or
`/api/overview`, HTTP does not offer a password challenge, and HTTPS certificate
validation succeeds. The operator must test successful login with their existing
password; do not request passwords in chat or weaken auth to manufacture a test.

The application remains read-only with no Secret RBAC. Ingress authentication
does not authenticate direct ClusterIP or authorized kubectl port-forward access.

References: [Traefik BasicAuth](https://doc.traefik.io/traefik/v3.0/middlewares/http/basicauth/)
and [Ingress configuration](https://doc.traefik.io/traefik/master/reference/routing-configuration/kubernetes/ingress/).
