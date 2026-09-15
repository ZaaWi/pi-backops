# Security remediation — 2026-09-16

## Completed

- Enabled K3s Secret encryption at rest on the single control-plane server
  (`the-bear`, K3s `v1.35.4+k3s1`). Existing Secret rows were re-encrypted and
  the final status reached `Enabled / reencrypt_finished` with matching hashes.
- Created a root-only pre-change datastore snapshot at
  `/var/backups/k3s-pre-secrets-encryption-20260916/state-db.tgz`.
- Removed `kubectl.kubernetes.io/last-applied-configuration` from all 37 Secret
  objects. No Secret data was changed.
- Closed the legacy Agent UI NodePort. Its Deployment remains internal-only as
  a rollback fallback; LabOps is the supported operator surface.
- Kept LabOps denied all Secret read/create/patch permissions.

## Credential rotation follow-up

A failed metadata-only inventory query caused a Kubernetes client diagnostic to
include raw Secret objects in the operator tool stream. No values were copied
into the repository or the user-facing report, but the affected credentials
must be treated as potentially exposed and rotated deliberately.

Do not rotate all credentials in one blind command. Rotate one dependency at a
time, verify its workload, and record the recovery path:

1. LiteLLM master/salt credentials, with client authentication and gateway
   restart verification.
2. Signal runtime/account credentials, with Signal connectivity verification.
3. Database, MQTT, Trello, Argo, and other integration credentials with their
   service-specific rotation procedures.

The pre-encryption snapshot contains the former unencrypted datastore and must
remain root-only until an off-host encrypted recovery copy exists. Never print,
commit, or attach that archive.

## Guardrails

- LabOps remains port-forward-only and read-only.
- Provider credential editing is not enabled until the durable Sealed Secret or
  external-provider workflow and operator authentication boundary are selected.
