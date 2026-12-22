---
type: Log
title: incident-provider — log
description: Curated chronological history of incident-provider — notable changes and decisions, newest first.
resource: github.com/krateo-platformops/incident-provider
tags: [controller, history]
timestamp: 2026-11-10T00:00:00Z
---

# Log

Curated history — notable changes and decisions, newest first. Full release
notes live in GitHub Releases. Entries record what was true when written.

## 2026-12-18 — tenants read their own incidents (unreleased)

- An Alert in a tenant namespace now opens its Incident in that namespace (alert-provider). Nothing
  in the controller assumed the home namespace: it watches Incidents cluster-wide, the check pods are
  named from the incident's UID, and retention deletes any namespace's `Closed` or `Resolved`
  incident past `status.resolution.at` plus the retention. New envtest
  `TestIncidentsOutsideTheHomeNamespaceEnvtest` pins that for a tenant namespace.
- `krateo-incident-viewer` carries `rbac.krateo.io/aggregate-to-tenant-reader: "true"`, so it folds
  into `krateo-role-tenant-reader`; a tenant gets it by a RoleBinding in its own namespace and reads
  that namespace's incidents and incidentapplies only. The responder is not aggregated. New envtest
  `TestATenantReadsItsOwnNamespacesIncidentsOnlyEnvtest` (impersonation against a real API server)
  and a helm-unittest suite for the labels. No new rights for the controller.

## 2026-12-14 — status.severity (unreleased)

- New optional `status.severity` on the Incident CRD: `Critical`, `High`, `Medium` or `Low`, no default.
  alert-provider writes it once when it opens an incident, copied from the Alert's `spec.severity`; the
  portal reads it for a severity pill. Without the field the API server's structural pruning drops it.
- Purely additive; no other field changes. The controller carries it through its own status writes: it
  updates the whole status from an object read with the field in its Go type, so the value round-trips,
  and a write from a stale read is refused on resourceVersion rather than clearing it.
- New envtest `TestSeverityValidationEnvtest` (each value accepted; `critical`, `Urgent` and the empty
  string refused; absent stays absent) and `TestSeverityPreservedEnvtest` (severity set by another writer
  survives the controller's status writes).

## 2026-12-02 — provider-runtime v1.28.0: the runtime writes the qualified finalizer name (unreleased)

- provider-runtime moves from v1.27.0 to v1.28.0. The runtime now adds `managedresource.krateo.io/finalizer`
  and, on the first live pass, swaps `finalizer.managedresource.krateo.io` for it: one metadata write per
  existing Incident, nothing else differs.
- Closed incidents are not reconciled by the runtime, so they keep the old name. `closed.go` already matches
  every name in `reconciler.FinalizerNames()`, so deleting one still completes with either name. No code change.
- New envtest `TestFinalizerMigrationEnvtest` (build tag `integration`): a live Incident with the old name ends
  with the new one through exactly one write, same UID; a Closed one carrying either name is deleted.
- Do not pin this release on a cluster whose live incident-provider is below 0.17.4 (v1.27.0): a rollback
  below v1.27.0 leaves deletions hanging on a finalizer nothing removes.

## 2026-12-01 — provider-runtime v1.27.0: both finalizer names, and a live read on a status conflict (unreleased)

- provider-runtime moves from v1.23.0 to v1.27.0. v1.27.0 is the first of two releases that move the
  runtime finalizer from `finalizer.managedresource.krateo.io` to `managedresource.krateo.io/finalizer`:
  it still adds only the old name, treats either as present and removes both. v1.28.0 will write the new one.
- The Closed-incident controller (`closed.go`) acts on the runtime's finalizer itself, on objects the
  runtime does not reconcile. It now matches every name in `reconciler.FinalizerNames()`, both for the
  "is there anything to finalize" check and for the list it strips. Before, a Closed incident that carried only
  the new name would have kept its finalizer and hung on delete once v1.28.0 is taken.
- `reconciler.FinalizerName` is deprecated in v1.27.0; no code here uses it any more.
- The Incident reconciler is built with `reconciler.WithAPIReader(mgr.GetAPIReader())`
  (`newReconciler`). A status-write conflict error now carries the live resourceVersion and generation,
  the status keys that differ and the newest managedFields entry. Nothing is decided from that read.
- Checked and unchanged: this module has no `ratelimit.Sink` implementation (v1.26.0's `Observe(ctx, Signal)`
  change); v1.24.0's error hook and v1.25.0's `ErrCreateWithheldByPolicy` are opt-in and unused here.

## 2026-11-30 — provider-runtime v1.23.0: conflicts requeue quietly (0.17.3, unreleased)

- provider-runtime moves from v1.22.0 to v1.23.0. A conflict at Update or Delete of the managed
  resource now gives a rate-limited requeue with a nil error: no ReconcileError, no Warning event,
  and the line is logged at Debug. The seven reconciler sites that can meet a conflict log it at Debug.
- Not changed: a conflict on a status write is still an error, by design in provider-runtime.
- `conflict_envtest_test.go` is a new regression test (build tag `integration`, envtest). It injects
  conflicts at each site and reads the manager's log lines, the events and the reconcile results.
  The test needs the OpenTelemetry SDK, now a direct requirement in go.mod.

## 2026-11-29 — provider-runtime v1.22.0: a deletion is not an error (unreleased)

- provider-runtime moves from v1.8.2 to v1.22.0 (controller-runtime v0.25, Kubernetes libraries
  v0.37). No incident-provider code changed: the module built and every test passed as it was.
- One ERROR line went away. A retention deletion or the Closed transition removes the incident the
  managed reconciler was just asked about; v1.8.2 logged that as `Cannot get managed resource` with
  a NotFound, and v1.22.0 ends the reconcile at Debug (`Managed resource is gone`).
- Not changed: a write that races another writer still logs a conflict (`object has been modified`)
  at ERROR in some provider-runtime paths (adding the finalizer, updating the external resource).
  That is provider-runtime behaviour.
- `main_envtest_test.go` now also reads every line the process' manager logs while a Resolved
  incident passes its retention: no ERROR, the object deleted, and the Debug line naming that incident
  as the planted control. Both checks share one manager, as a controller name registers once per process.
- The envtest control plane in the Makefile moves to Kubernetes 1.37 (controller-runtime release-0.25).

## 2026-11-22 — a check that cannot answer is sent back at once (unreleased)

- A precondition or verify whose **first** run in an analysis exits with neither 0 nor 1 is a
  broken script (a jq program indexing a string, a resource type the cluster does not serve), not a
  slow problem. The controller now requests a reanalysis at once, `cause: CheckNoVerdict`, with the
  script, its exit code and its output as feedback, instead of running it `NO_VERDICT_RUNS` times
  into ChecksUnknown. Once per analysis, at most `NoVerdictReanalysisBudget` (3) times per
  incident; past that, the old path applies. A run without an exit code (a timeout) is left to the
  streak.
- verify first ran only once an incident was Verifying, after the fix. An Open incident's first
  pass now runs it once, read-only, through the same check-pod path (the probe), so a verify that
  cannot answer is caught before anyone applies the fix. The probe's exit 0 or 1 is discarded and
  never moves the incident.
- Requires alert-provider >= 0.2.87, which knows the new cause.

## 2026-11-21 — retention deletes without an error per incident (unreleased)

- The Incident controller deleted a `Resolved` incident past its retention from its own
  `Update`, and provider-runtime then wrote the status onto the deleted object: every retention
  delete logged a status conflict and a not-found error (99 errors for 49 deletions in one sweep).
  Nothing was deleted wrongly; the errors were noise that alerting on controller errors would read
  as a fault.
- A `resolved-incident` controller now retains `Resolved` incidents, as the `closed-incident`
  controller does `Closed` ones; the Incident controller never deletes an incident. Both use one
  rule (`retain`): read the incident past the cache, delete it once `status.resolution.at` plus the
  retention has passed, pinned to the UID **and resourceVersion** read, so an incident recreated or
  changed (reopened) since the read is read again rather than deleted.
- Retention is now exact: a `Resolved` incident is deleted at `resolution.at` plus the retention,
  not at its next poll (up to one poll interval late).

## 2026-11-17 — Closed incidents are no longer held in memory (unreleased)

The controller cached every Incident, Closed ones included, so its memory grew with history. On a
long-lived cluster with 2,548 Closed incidents (about 48 MB of objects, growing by about 130 a day)
it was OOMKilled at its 128Mi limit and crashlooped. Retention could not help: none had been
resolved for 7 days.

- The Incident CRD declares `status.state` as a **selectable field**, so the API server can filter
  on it (Kubernetes 1.32 or later).
- The manager caches every Incident **except Closed ones** (`status.state!=Closed`). Closed is the
  one state nothing leaves. An incident that turns Closed leaves the cache.
- A **Closed controller** watches Closed incidents' **metadata only**, through a cache of its own
  with managedFields stripped. When one is deleted, it removes the incident's check pods and
  ConfigMaps, then the finalizer. For retention it reads the one incident past the cache and
  deletes it, pinned to its UID, once its retention has passed.
- A request to run apply on an incident reads it past the cache, so a Closed one is refused as
  Closed, not as missing.

Memory now follows the open incidents, not the history. Upgrade order: the CRD chart first (the
field selector needs `selectableFields` on the served CRD), then the controller.

## 2026-11-16 — an answered stale episode says so, and is tracked by the controller's own record (unreleased)

On krateo-057, `sre-job-failed-20261113-093517` had been `ApplyActionStale=True` since 2026-11-13
(it targets `installers` at v0-3-618; served v0-3-667). The controller's one reanalysis for that
episode was answered by a new analysis that targets the same unserved version, so nothing would ask
again and nothing on the incident said a person must (#27). The episode also counted as answered by
comparing `status.reanalysis.at`, stamped by the writer, with the condition's `lastTransitionTime`,
stamped by the controller, to the second: a writer clock one second behind would make every answered
episode look unanswered and file a request after each new stale analysis. Changed:
- **The controller records the episode it asked for**, in the annotation
  `observability.krateo.io/stale-reanalysis`, written in the same patch as `spec.reanalysis`, and
  decides "already asked" from it alone. No cross-writer time comparison is left.
- **An answered episode that is still stale says so**: the `True` message gains a suffix telling a
  person to re-run the analysis, status and reason unchanged, and one `StaleAfterReanalysis` Event.
- A person's reanalysis no longer counts as the controller's for the episode.

Upgrading asks once more for every incident whose episode is `True` today (on 057: 1).

## 2026-11-12 — Closed and Resolved incidents are deleted after 30 days (unreleased)

Incidents were never deleted. On demo, 1953 of 1957 were `Closed`, about 150 more a day, each
carrying its analysis prompt (about 20 KB, 37.8 MB of JSON in all). The backlog OOMKilled
alert-provider, which cached them whole (fixed there in 0.2.80), and it grows etcd, every
consumer's cache and the portal's Incidents page without bound. Decided (Diego): keep a
`Closed` or `Resolved` incident 30 days after it ended. Changed:
- **`-retention` / `controller.retention`, default `720h`.** The controller deletes a `Closed` or
  `Resolved` incident once `status.resolution.at` plus the retention has passed, within one poll
  interval, last in its pass and pinned to its UID; its check pods and ConfigMaps go as for any
  deletion. `0` keeps them for ever. `Open`, `Analyzing` and `Verifying` incidents are never
  deleted, nor one with no `resolution.at` (when it ended is unknown).
- **The controller's Role gains `delete` on `incidents`.**
- An incident closed in a pass starts its retention then: `resolution.at` is that pass's time.

Upgrading deletes, within one poll interval, every incident that ended more than 30 days ago.
On demo, today, that is none: every `resolution.at` is from 2026-11-11 or later.

## 2026-11-13 — the check fence accepted on demo (negative reachability)

Accepted on demo (Calico enforces) with the test the configuration page prescribes. Two
throwaway pods in `krateo-incident-checks`, with the check image, ServiceAccount and security
settings: one labelled `app.kubernetes.io/component: incident-check` (selected by
`incident-provider-checks`), one not (the control). From the fenced pod the apiserver answered
(`Unauthorized`: TLS and HTTP completed), while `1.1.1.1:443` and an in-cluster Service both timed
out. From the control pod the same two targets answered (refused, and an HTTP reply), so the
timeouts are the policy's. Both pods were deleted afterwards. 057 stays unenforced by decision.

## 2026-11-12 — the check fence needs NetworkPolicy enforcement (docs)

Found on krateo-057, which runs no NetworkPolicy engine: the check
NetworkPolicy exists there but does nothing, so check pods are not kept from
the network, while demo (Calico) enforces it. The docs now say the fence needs
enforcement and that nothing in the chart detects its absence. Read-only RBAC
and `dnsPolicy: None` are unaffected. No code change.

## 2026-12-22 — closed-reason: unreadable policy is retried; Critical never closes by alert-recovered

An independent review found two faults in the closed-reason change.
- **A policy that could not be read counted as "no".** The guard answered "not believed" for a
  time-out or a restarting API server too, so the close was recorded as `user` for good (Closed is final). Now
  the guard returns an error for an unreadable policy and the reconcile is retried; only "does not exist",
  "does not deny", "binds another policy" and "was edited" mean "not believed". A policy that differs from this
  chart's fingerprints holds an annotated close for five minutes (an upgrade that changes the writers: the old pod
  sees the new policy), then it is recorded as `user`. A close with no annotation reads nothing.
- **"A Critical incident never closes by itself" was checked only in alert-provider.** The policy now refuses the
  `alert-recovered` close of an incident unless `status.severity` and the label `observability.krateo.io/severity`
  are both High, Medium or Low, for the writers too.
- **A person could look like the writer.** The controller tells who closed an incident by the field managers that own `spec.closed`
  and the annotation, and a client chooses its manager name: with the writer's name a person closing an incident the writer had
  annotated on its own is recorded as the writer's. The policy now lets the annotation exist only in the request that closes
  (by a writer), so that state cannot arise; old objects that hold it are refused a close until a writer removes it.
- Tests: planted faults for both in the unit tests (unreadable policy, held then user, control believed), a chart
  test for the rendered CEL and the end-to-end script (Critical, unknown, missing severity refused; the same patch on a
  Medium incident accepted, and `analysis-failed` on a Critical one accepted).

## 2026-12-22 — closed-reason annotation: only the configured writers

An annotation says nothing about who wrote it, and field managers are names a
client chooses, so anyone who may edit an incident could record a close as
`analysis-failed` or `alert-recovered`. Now:
- **A ValidatingAdmissionPolicy** (`<release>-closed-reason`, `failurePolicy:
  Fail`, rendered only with writers) lets only `closedReason.writers` add, change or remove the annotation,
  on create, update and every subresource of incidents.
- **The controller believes the annotation only** with writers configured and
  the live policy and binding equal to the rendered ones (fingerprints, as for
  the tenant policy). Otherwise `resolution.by` is `user`. This closes the
  older `analysis-failed` hole too.
- **Upgrade:** with `closedReason.writers` empty (the default) no policy is
  installed and nothing is blocked; closes are recorded as `user` until the
  writer's service account is listed.

## 2026-12-22 — `resolution.by: alert-recovered`

alert-provider closes an incident that has no analysis to verify once its
Alert has been OK for a while (critical incidents stay for a person): it sets
`spec.closed: true` and the annotation
`observability.krateo.io/closed-reason: alert-recovered` in one patch. The
controller records `resolution.by: alert-recovered` under the same rule as
`analysis-failed` (the field managers that own `spec.closed` all own the
annotation); any other value or a missing annotation stays `user`.
- Additive enum value; the CRD chart must be upgraded before the controller,
  as for `analysis-failed`.
- Field managers are names clients choose, so the record can be written by
  anyone who may edit the incident: a record, not a grant. See the overview.

## 2026-11-10 — `resolution.by: analysis-failed` (unreleased)

alert-provider now closes an incident whose analysis finally failed:
`spec.closed: true` and the annotation
`observability.krateo.io/closed-reason: analysis-failed`, in one patch.
incident-provider recorded every `spec.closed` as `resolution.by: user`, and
the portal shows that as closed by a person. Changed:
- **New `resolution.by: analysis-failed`** (additive enum value), with
  `Closed`. The controller sets it when the annotation is present with that
  value and the field managers that own `spec.closed` all own the annotation
  too; any other `spec.closed` stays `user`.
- **Why managedFields.** The annotation alone would turn a person's Close
  into `analysis-failed` whenever the incident carries it: a Close racing the
  writer's patch (the writer's patch of an unchanged `closed` takes no
  ownership, so the person keeps it), or a copied manifest. Field managers are
  client-chosen names, not identities; a person who writes both fields in one
  write is recorded as `analysis-failed`. Accepted: `resolution.by` is a
  record, and whoever may write `spec.closed` may close anyway. With no
  owner of `spec.closed` in `managedFields`, the answer is `user`.

As with `alert-gone`, the CRD chart must be upgraded before the controller:
the old enum rejects a status write with `analysis-failed`.

## 2026-11-09 — bounds for incidents that get no verdict (unreleased)

On one cluster, incidents sat `Open` or `Verifying` for weeks. Three causes,
all at 0.7.0: an unknown result (an exit other than `0`/`1`, or a timeout)
moved nothing, ever, so a broken script parked its incident for good, in
`Open` and in `Verifying`; a first precondition exit `0` flagged the incident
and stopped the precondition until a human acted; and a precondition reading
a deleted Alert exited `2` forever. Changed:
- **No-verdict bound.** Each unknown run extends
  `lastChecks.<script>.noVerdict`; a verdict ends it. At `noVerdictRuns` (6)
  runs or after `noVerdictFor` (24h) the script stops and
  `ChecksUnknown=True` carries the last exit code and output. Applies to the
  precondition in `Open` and verify in `Verifying`. Apply stays human-only.
- **Alert deleted.** While `Open` or `Verifying` the controller reads the
  Alert in `spec.alertRef` once a poll interval. NotFound sets
  `AlertGone=True`; after `alertGoneGrace` (10m) the incident is `Closed`
  with the new `resolution.by: alert-gone`. `Closed`, not `Resolved`, since
  nothing proved the problem gone. The controller needs `get` on `alerts`.
- **First run exits `0`.** The incident moves to `Verifying` and verify
  decides; `Reproduced=False` stays as a record. Incidents flagged by 0.7.0
  run their precondition again.
- **Signals.** `StateChanged` log lines carry `from`, `to`, `why`; new
  `ChecksUnknown` and `AlertGone` Events and log lines.

The CRD change is additive (`noVerdict`, the `alert-gone` enum value), but
the CRD chart must be upgraded before the controller: the old enum rejects a
status write with `alert-gone`, and the old schema prunes `noVerdict`.

Not changed: the check-reader ClusterRole. The `nodes` failure seen on that
cluster was a script calling `kubectl get nodes.core …`: kubectl does not
resolve a `core` group suffix (`the server doesn't have a resource type
"nodes"`), while the role, written from discovery, already grants
`nodes`. Static rules in the chart would also be replaced wholesale on every
helm upgrade, dropping the discovered ones until the next refresh.

## 2026-11-04 — provider-runtime v1.8.2: the Ready contract (unreleased)

provider-runtime v1.8.0 (taken at v1.8.2) sets `Ready` to
`Unknown/NotObserved` when Connect or Observe fails, and expects every
Observe that succeeds to set `Ready` again; one that doesn't gets a
`ReadyNotSetAfterObserve` Warning. On a resource being deleted the runtime
answers `Ready=Deleting` itself: after a successful Observe since v1.8.1, and
after a failed one since v1.8.2. Both controllers already set `Available` on
their main paths. Changed:
- The deletion paths of both Observes set `Deleting`. The runtime doesn't
  require it there; it keeps every successful Observe answering `Ready`.
- The IncidentApply's errors after it set `Available` (reading the run's
  ConfigMap, admission's reads) are wrapped with `reconciler.ReadyAssessed`,
  so the runtime keeps `Available` next to the error.
- The example precondition treats only `Ready=True` as gone. It held only
  on `Ready=False`, so a `NotObserved` CompositionDefinition read as fixed.

Not to be released before core-provider 2.13.56, whose rollup maps
`NotObserved` (core-provider#310), is live on the target cluster.

## 2026-11-03 — 0.6.1: keep the requested-by admission policy

The CRD chart's MutatingAdmissionPolicy `incidentapply-requested-by` and its
binding now carry `helm.sh/resource-policy: keep`, like the two CRDs. Without
it, uninstalling the CRD chart, or swapping it for another chart, deleted them
with no ownership check. Recreated, they are newer than every IncidentApply
already in the cluster, and the controller's `vouched` check refuses each of
those requests. The 0.5.x line gets the same change.

## 2026-11-01 — renamed from incident-controller (unreleased)

The component is now incident-provider, the name the other Krateo providers
use. Releases up to 0.5.2 were published as incident-controller.

Renamed:
- Go module `github.com/krateo-platformops/incident-controller` →
  `github.com/krateo-platformops/incident-provider`. Nothing else imports it.
- Images `ghcr.io/krateo-platformops/incident-controller` and
  `…/incident-controller-check` → `…/incident-provider` and
  `…/incident-provider-check`. The old packages stay in ghcr with their
  history; the new ones start empty.
- Charts `helm/incident-controller` and `helm/incident-controller-crds` →
  `helm/incident-provider` and `helm/incident-provider-crds`: directories,
  Chart `name`, `description` and `sources`, the `_helpers.tpl` template
  names, schema titles, NOTES.txt. Every object name the controller chart
  derives from the chart name follows: the Deployment, the ServiceAccount
  default, the ClusterRoles and bindings (`incident-provider`,
  `-checks`, `-check-reader`, `-credentials`, `-leader-election`) and the
  ConfigMap `incident-provider-check-pod`.
- `service.name` `incident-controller` → `incident-provider`. The log alert
  exclusions in observability and alert-provider match on it and must move
  in the same release, or the "Reconciler error" alert loop returns.
- Env var prefix `INCIDENT_CONTROLLER_` → `INCIDENT_PROVIDER_`. The chart sets
  the new names; a deployment that sets the old ones by hand loses them.
- Leader election Lease `incident-controller.observability.krateo.io` →
  `incident-provider.observability.krateo.io`. The old and new controllers
  don't see each other's lease, so the old one must be stopped before the
  new one starts.
- Check pod template path `/etc/incident-controller/check-pod.yaml` →
  `/etc/incident-provider/check-pod.yaml`, in the flag default and the chart
  mount.
- The `app.kubernetes.io/managed-by` label on check and apply pods
  `incident-controller` → `incident-provider`. Nothing selects on it: the
  controller finds pods by incident or apply UID, the NetworkPolicy by
  `app.kubernetes.io/component: incident-check`, so pods started by the old
  controller are still picked up.
- README, docs and examples.

Kept, deliberately:
- The API: group `observability.krateo.io`, version `v1alpha1`, kinds
  `Incident` and `IncidentApply`. The generated CRDs are byte-identical to
  before; only their directory moved. Clusters hold live Incidents (633 across
  two clusters on 2026-11-01), and deleting a CRD deletes every object of it.
  Both CRDs and both user ClusterRoles still carry `helm.sh/resource-policy: keep`
  (since 0.5.2) in their new location.
- The CRD side's installer identity (composition `incident-controller-crd`,
  kind `IncidentControllerCrds`) is outside this repo. Installer keeps it so
  the CRD release is upgraded in place to the renamed chart, never
  uninstalled. The charts derive names from the chart name, not the release
  name, so any release name works.
- The ClusterRoles `krateo-incident-viewer` and `krateo-incident-responder`:
  portal's `sre-incident-responder` binding points at the responder role by
  name.
- Label and annotation keys under `observability.krateo.io/`, the component
  label `incident-check`, and the admission policy `incidentapply-requested-by`.
- Past release notes and tags (0.2.0 … 0.5.2) as published.

Corrected: the 0.5.2 README said that deleting a Krateo composition that
installed the CRD chart still deleted the CRDs, because core-provider deleted
every release object with finalizers before uninstalling. It doesn't:
core-provider's teardown reads each object and skips it when it has no
finalizers, and the installed CRDs have none at rest. So keep protects the
CRDs and the user ClusterRoles on composition deletion as well as on
`helm uninstall`.
