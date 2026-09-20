# LabOps UI repair — 2026-09-16

Scope: repair the read-only dashboard, not add operational privileges or change
authentication, certificate management, DNS, model routing, or provider keys.

## Confirmed cause

The live API returned `warnings: null` when there were no warnings. The UI read
`warnings.length` before rendering its inventory tables, throwing an exception.
This was a frontend/backend contract bug, not a TLS or login failure.

## Changes

- Backend initializes every inventory collection to an empty array, including
  failure paths. UI tolerates null/missing arrays for older responses and rejects
  non-array field types.
- Stopped deployments show `Stopped`, not `Healthy`; rollout state checks updated
  replicas as well as ready/available counts. Summary separates stopped workloads.
- Read failures are labeled partial inventory. Refresh failures retain the last
  view with an explicit stale status and last-success timestamp.
- Requests have a 30-second timeout and cannot overlap. Search remains applied
  after refresh, including warning filtering.
- Table headers use semantic `th` cells.

## Verification

Seven behavioral tests execute the actual inline production JavaScript with a
minimal DOM harness: null/empty data, invalid field types, workload states, warning
filter persistence, partial data, stale/recovery paths, authentication failures,
search input, and overlapping refresh. These are not full browser/layout tests.
Backend contract tests cover both successful empty reads and failed reads;
existing tests still reject mutation methods. Local Go tests and vet passed.
Go race tests also passed. The image's native ARM64 Go tests passed on the Pi.

Run from the repository:

```sh
make test-labops
```

Successfully deployed: `docker.io/mhmdzawi/labops:20260916-ui2`. Previous image:
`docker.io/mhmdzawi/labops:20260916-ui1`. Only the deployment image is to be
updated, with an old-image concurrency check; do not apply the full Kustomization
to roll out this repair, since it includes independent auth and ingress work.

Live verification: rollout completed, all six API collections are arrays, and
inventory contains 2 nodes, 22 deployments (7 stopped), 18 services, 2 CronJobs,
2 runtime ConfigMap summaries, and zero read warnings. HTTPS certificate
validation still passes and unauthenticated access remains 401. The old image
is retained for rollback. No full graphical-browser session was available;
operator visual acceptance is still needed.

## Still not implemented

Provider-key editing, model switching, inference tests, workload actions, and
configuration editing are not features of this build. Navigation links are
in-page inventory sections, not independent operational screens. Those workflows
require a separately reviewed API, narrowly scoped permissions, validation,
confirmation, and auditing. This repair does not claim to complete that product.

Phone access remains a separate DNS/device-trust task: the workstation currently
uses `/etc/hosts`; this does not provision DNS for other devices. Phone OS and
router/local DNS details are needed before selecting a safe shared-DNS change.
