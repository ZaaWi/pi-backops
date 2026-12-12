# LabOps runtime control policy

The `backops` deployment exposes inventory and runtime status in read-only
mode. Where the platform enables operator writes, LabOps restricts them to
catalogued fields and explicitly granted Kubernetes permissions. Manage
workload deployments, network policies, and vault-managed Secrets through
their GitOps sources.

## Inference routes

- Class A covers private lab data. Use local inference and keep fallback off.
- Class B covers internal material. Use local inference by default. Sending
  this data to an approved hosted provider requires an explicit choice and
  an applicable budget.
- Class C covers public or synthetic material. Approved local and hosted
  providers may serve this traffic within configured limits.

Review alias direction, fallback, and limits before activating a change.
Class A aliases stay locked to local routing. Use approved provider
credentials and confirm the resulting route and provider status in LabOps.

## Credentials

Store deployment credentials in the vault. Limit any operator credential
permissions to the named resources needed for the enabled controls.
LabOps returns masked metadata for supported credential settings. Verify
rotation through the relevant status or health view.

## Audit requirements (§7)

Give a reason of at least four characters for every operator write. Review
the resulting entry under **Audit log**. LabOps records the actor, scope,
changed field, before and after values, and reason in the append-only
PostgreSQL audit log. Credential changes use masked metadata.
