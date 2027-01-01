---
type: API
title: incident-provider — api
description: The Incident and IncidentApply custom resources (observability.krateo.io/v1alpha1) field by field, who writes each field, and the rules the apiserver enforces.
resource: github.com/krateo-platformops/incident-provider
tags: [crd, incident, observability, api]
timestamp: 2026-09-25T00:00:00Z
---

# API

The contract is the `Incident` custom resource, group `observability.krateo.io`,
version `v1alpha1`, plural `incidents`, short name `inc`, categories `krateo`
and `observability`, namespaced, with a status subresource.

The Go types in [`apis/incident/v1alpha1`](../apis/incident/v1alpha1/types.go)
are the source of truth. `make generate` writes the CRD from them into
[`helm/incident-provider-crds/templates/`](../helm/incident-provider-crds/templates/observability.krateo.io_incidents.yaml).
A sample with every field is [`examples/incident`](../examples/incident/README.md).

## Identity

| Item | Value |
|---|---|
| Name | `‹alert name›-‹yyyymmdd-hhmmss›` of the opening firing, one object per incident |
| Namespace | the Alert's namespace, `spec.alertRef.namespace` |
| Label | `observability.krateo.io/alert: ‹spec.alertRef.name›`, set by the writer at creation |
| Label | `observability.krateo.io/analysis: human`, copied by the writer from the Alert: a person analyzes the incident. The writer drops reanalysis requests on it, so the controller files none |

List one alert's incidents with the label, in the alert's namespace:

```sh
kubectl get incidents -n krateo-system -l observability.krateo.io/alert=compositiondefinitions-not-ready
```

`kubectl get incidents` prints `Alert` (`.spec.alertRef.name`), `State` and
`Age`.

## spec

| Field | Type | Written by | Meaning |
|---|---|---|---|
| `alertRef.name` | string, required, 1-63 chars | writer, at creation | the Alert that opened the incident; also the label value, hence 63 |
| `alertRef.namespace` | string, required | writer, at creation | the Alert's namespace |
| `trigger` | `alert` \| `composition-condition` \| `user-ask` | writer | what started the investigation |
| `prompt` | string | writer | the root-cause-analysis prompt sent to incident-agent |
| `triggeredAt` | date-time | writer | when the opening firing arrived |
| `applied` | bool | human: "I applied it", or the portal's Apply; reset by the controller | the apply script ran. The controller consumes it: it moves Open to Verifying, records an `apply` result and sets `applied` back to `false` |
| `closed` | bool | human: the portal's Close; the writer, closing a failed analysis or an incident whose alert recovered | moves any state to Closed. The writer sets it with the annotation `observability.krateo.io/closed-reason: analysis-failed` or `alert-recovered` in one patch (see `resolution.by`) |
| `reanalysis` | `{cause, feedback}` | human: the portal's Re-run analysis, `cause: Person`; the controller, `cause: ApplyActionStale` (see [ApplyActionStale](#the-applyactionstale-condition)); removed by the writer | asks for a new analysis of an `Open` or `Verifying` incident. `cause` is `Person` (the default: the apiserver sets it on a request without one) or `ApplyActionStale`. The writer consumes it: it records it in `status.reanalysis`, moves the incident back to `Analyzing`, removes the field and runs the analysis again with the previous one, the checks' results and `feedback` (at most 2000 characters). In any other state it is removed unanswered |

## status

Lifecycle and checks:

| Field | Type | Written by | Meaning |
|---|---|---|---|
| `severity` | `Critical` \| `High` \| `Medium` \| `Low`, optional, no default | writer: once, when it opens the incident, copied from the Alert's `spec.severity`; the controller never changes it | how serious the incident is. Absent on an incident whose writer did not set it |
| `state` | `Analyzing` \| `Open` \| `Verifying` \| `Resolved` \| `Closed` | writer: `Analyzing`, then `Open`; controller: every other transition | see [overview](./overview.md#lifecycle) |
| `howToFix.precondition` | string (bash) | writer | exit `1` while the incident holds, `0` once it is gone; tests the root-cause object, never the alert's rows |
| `howToFix.apply` | string (bash) | writer | the fix; a human runs it, or the controller runs it as the user who creates an [IncidentApply](#incidentapply) |
| `howToFix.verify` | string (bash) | writer | exit `0` once the fix worked, `1` if it did not |
| `howToFix.rollback` | string (bash) | writer | undoes apply; a human runs it to revert an applied fix. Never run by the controller, moves no state |
| `lastChecks.precondition`, `.apply`, `.verify` | `{exit, since}` | controller | the latest result of each script. Moving back to `Open` drops the precondition result, entering `Verifying` the verify result: each describes a state that has moved on |
| `lastChecks.*.exit` | int 0-255 | controller | the exit code; absent for a timeout, for a pod that never ran, and for the `apply` result that records a consumed `spec.applied`. An `apply` result from an IncidentApply run carries the run's exit |
| `lastChecks.*.since` | date-time, required | controller | when the script started giving this result. A precondition or verify run with the same result leaves it unchanged, and with the same verdict the whole status too; every apply run sets it |
| `lastChecks.*.output` | string, at most 512 bytes | controller | for an unknown precondition or verify result only: never what the run printed, which is not stored; the field says so, after the controller's own reason where there is no exit code. Kept from the run that started giving the result |
| `lastChecks.*.noVerdict` | `{runs, since, last}` | controller | for an unknown precondition or verify result only: the streak of consecutive runs without a verdict, whatever their exit codes; `runs` ≥ 1, `since` and `last` when its first and latest runs ended. Each unknown run extends it; a verdict ends it. See [the no-verdict bound](./overview.md#no-verdict) |
| `verifyingSince` | date-time | controller | the start of the settle window: when the incident entered `Verifying`, or was applied again while `Verifying`. Set only while `Verifying` |
| `resolution.by` | `verify` \| `user` \| `alert-gone` \| `analysis-failed` \| `alert-recovered`, required | controller | `verify` with `Resolved`; `user`, `alert-gone`, `analysis-failed` or `alert-recovered` with `Closed`. `alert-gone`: the Alert in `spec.alertRef` was deleted. `analysis-failed`: the writer closed the incident because its analysis failed: `spec.closed` carries the annotation `observability.krateo.io/closed-reason: analysis-failed`, and the field managers that own `spec.closed` all own that annotation too, and the annotation counts at all only while only `closedReason.writers` can write it (an admission policy, live and unedited; see [overview](./overview.md#closed-by-the-writer)). `alert-recovered`: the same, with the annotation value `alert-recovered`: the writer closed an incident without an analysis whose Alert had been OK for its grace. Any other `spec.closed`, any other annotation value, or an annotation the controller does not believe (no writers configured, no live policy) is `user` |
| `resolution.at` | date-time, required | controller | when the incident ended |
| `conditions[]` | provider-runtime `Condition` | controller | `Ready` and `Synced` from provider-runtime, plus `Reproduced`, `ChecksUnknown`, `AlertGone` and `ApplyActionStale` and `ReanalysisBudgetExhausted` below |

Any other exit code, and a timeout, is unknown: it is recorded and changes no
state; too many in a row stop the script (`ChecksUnknown`).

The root-cause analysis, written by the writer:

| Field | Type | Meaning |
|---|---|---|
| `report` | string (markdown) | the analysis |
| `rootCause.statement` | string | the root cause |
| `rootCause.confidence` | string | a decimal in [0, 1], e.g. `"0.85"` |
| `rootCause.category` | `config` \| `capacity` \| `image` \| `network` \| `dependency` \| `permission` \| `other` | the failure class; `permission` is a request the cluster denied: RBAC (forbidden) or an admission policy. Any other value is rejected |
| `rootCause.owner` | `customer` \| `krateo` \| `unknown` | who must act on the root cause. Absent: not assessed. `unknown`: assessed, the evidence does not decide; it never leads to a ticket proposal. The controller does not read it |
| `rootCause.ownerEvidence[]` | `{kind, ref, note}`, at most 8 | what `owner` rests on. `kind` (required) is `component` \| `config` \| `trace` \| `log`; `ref` (required, 1-512 chars) is an object reference `group/Kind/namespace/name`, or a trace id; `note` (at most 300 chars) says why it points to the owner. A chart or controller Krateo ships points to `krateo`; the values of a customer's composition, or the customer's own external endpoint, point to `customer` |
| `sources[]` | `{type, ref, excerpt}` | the evidence; `type` is `logs` \| `events` \| `metrics` \| `object` |
| `reasoningTrace[]` | `{step, statement, evidenceRefs[]}` | the reasoning; `evidenceRefs` index `sources` from 0 |
| `analyzedResources[]` | `{gvr, name, namespace, whatWasRead}` | the cluster objects the analysis read |
| `missingContext[]` | string | what the analysis could not see |
| `assumptions[]` | string | what it assumed for lack of it |
| `error` | string | why the analysis failed |
| `completedAt` | date-time | when the analysis finished |
| `reanalysis` | `{at, cause, feedback, count}` | the latest `spec.reanalysis` the writer consumed: when, its cause (`Person`, the default, or `ApplyActionStale`), its feedback, and how many reanalyses the incident has had |

A reanalysis clears every field above, `howToFix`, `lastChecks`,
`verifyingSince` and the `Reproduced` condition before the new analysis runs:
they describe the previous one.

## The Reproduced condition

The controller sets it on the first precondition run:

| Status | Reason | Meaning |
|---|---|---|
| `True` | `PreconditionHolds` | the first run exited `1`: the script sees the incident |
| `False` | `PreconditionPassed` | the first run exited `0`: the problem was gone by the first check. The incident moves to `Verifying` and verify decides |

It is a record: neither status stops a script. It is absent until the first
run with a verdict.

## The ChecksUnknown condition

| Status | Reason | Meaning |
|---|---|---|
| `True` | `PreconditionNoVerdict` | the precondition gave no verdict for `noVerdictRuns` runs in a row or for `noVerdictFor`, so it no longer runs. The message has the run count, the last exit code or that there was none, and the controller's own reason, never what the run printed |
| `True` | `VerifyNoVerdict` | the same for verify, while `Verifying` |
| `False` | `ChecksResumed` | the script it named is no longer current: the state changed, a human applied again, or a reanalysis replaced the scripts; or the script runs again, because its right to read pods' logs can have changed |

It is absent until a script hits the bound.

## The AlertGone condition

| Status | Reason | Meaning |
|---|---|---|
| `True` | `AlertNotFound` | the apiserver answered NotFound for the Alert in `spec.alertRef`. Once `True` for the alert-gone grace, the incident is `Closed` with `resolution.by: alert-gone` |
| `False` | `AlertFound` | the Alert exists again |

It is read only while `Open` or `Verifying`, and is absent while the Alert has
always been found.

### The feedback of a CheckNoVerdict request

When a script's first run in an analysis ends with another exit code than `0` or `1`, the controller sets `spec.reanalysis` with
`cause: CheckNoVerdict` and one line of feedback:

`verify: exit 70 (reason: pod-logs-not-allowed): the first run gave no verdict (0 or 1), so the script can never give one; ...`

It begins with the script (`precondition` or `verify`) and its exit code. The code in brackets says why the controller ended the run with `70`.
It is missing when the exit code is the script's own. A program reads the code; the words after it are for people and can change.

| Code | Meaning |
|---|---|
| `check-not-prepared` | the check could not be prepared in its pod, so the script did not run |
| `api-server-no-answer` | the API server did not answer before the script ran, so the script did not run |
| `call-not-answered` | a `kubectl` call of the script got no answer from the cluster (a connection error, a refusal, a kind that is not served) |
| `cluster-not-asked` | the script asked the cluster nothing |
| `pod-logs-not-allowed` | the script may not read pods' logs in that namespace |

A code keeps its meaning. New ones can be added, so a reader leaves out a code it does not know. alert-provider passes these five on from 0.2.124.

## The ApplyActionStale condition

Whether this cluster serves the `apiVersion` and `resource` that
`howToFix.applyAction` targets, read from API discovery:

| Status | Reason | Meaning |
|---|---|---|
| `True` | `VersionNotServed` | the resource is served, but not at `applyAction.apiVersion`: the portal's Apply would fail |
| `True` | `ResourceNotFound` | the resource is served at no version of its group (or the group is not served, or `apiVersion` does not parse) |
| `False` | `Served` | the target is served |
| `False` | `Retargeted` | the controller moved `applyAction` from a version no longer served to the CRD's storage version (see [Re-targeting](#re-targeting)) |

The `True` message has a fixed format, for agents to match:

```
applyAction targets <apiVersion> <resource>, which this cluster does not serve; served: <versions>
```

When the resource is served at other versions and the controller could not
prove a re-target safe, the message adds why, e.g. `; not re-targeted: spec.x
is not declared in <group>/<version>`.

`<versions>` are the versions of the group that serve the resource, sorted as
strings and joined with `, ` (e.g. `served: v0-1-26, v0-1-28`), or `none` for
`ResourceNotFound`. The `False` message is `applyAction targets <apiVersion>
<resource>, which this cluster serves`.

When the controller's own reanalysis for the episode was answered and the new
analysis still targets an unserved version (see below), the `True` message
gains a suffix, with status and reason unchanged:

```
...; served: <versions>; the reanalysis requested for this episode was answered (consumed <time>) and still targets an unserved version; a person must re-run the analysis (the portal's Re-run analysis, spec.reanalysis)
```

- It is read while `Open` or `Verifying`, the states in which Apply can be
  sent: once a poll interval, and at once when `applyAction` names another
  target. It is read from discovery each time, never from a cache, so a
  version the cluster stops serving is seen at the next read, and a newly
  served one too.
- `lastTransitionTime` changes only when the status flips: a different list
  of served versions changes the message alone.
- A discovery read that fails for another reason than NotFound changes
  nothing; it is retried at the next reconcile.
- It is absent while there is no `applyAction`, and removed when an `Open`
  or `Verifying` incident has none. In the other states it is left as it is:
  a reanalysis (`Analyzing`) clears `howToFix`, and the condition outlives
  it, so the new analysis continues the episode.
- The controller rewrites `applyAction` only to re-target it, below.
  Otherwise a reanalysis replaces it.

### Re-targeting

When `applyAction.apiVersion` is not served but other versions of its
resource are, the controller moves the action itself, with no reanalysis,
when the move is provably version-only:

- the resource is a CRD, and its storage version is served;
- every field the `payload` sets is declared in that version's schema, with a
  matching type: a property, or an `additionalProperties` schema. A field kept
  only by `x-kubernetes-preserve-unknown-fields` is not declared. The
  top-level `apiVersion`, `kind` and `metadata` are not checked. A `delete`
  has no payload; a `create`'s payload must name the old `apiVersion`, which
  moves with it;
- no script of `howToFix` names the old version, as `<group>/<version>` or
  as kubectl's `<resource>.<version>.<group>`.

It then sets `applyAction.apiVersion` (and a `create` payload's `apiVersion`)
to the storage version, and the condition to `False`, reason `Retargeted`:

```
applyAction re-targeted from <old> to <new> <resource>: <old> is not served, and every field it sets is declared in <new>; review and apply it again
```

Nothing was approved in advance: a person reviews and applies the re-targeted
action like any other. The record stays while the new version is served. The
write carries the `resourceVersion` it read, so it never overwrites an
analysis the writer wrote in between. Each re-target is an Event and a log line
with reason `ApplyActionRetargeted`. A CRD read that fails for another reason
than NotFound changes nothing and is retried. It needs `get` on
`customresourcedefinitions`, which the chart grants.

Decided by Diego on 2026-11-16 (#28): re-target, then re-approve.

### The automatic reanalysis

An episode of the condition is the time since it last became `True`
(`lastTransitionTime`). In each episode the controller asks for one
reanalysis itself: it sets

```yaml
spec:
  reanalysis:
    cause: ApplyActionStale
    feedback: applyAction targets a version this cluster no longer serves
```

when `ApplyActionStale` is `True` on an incident the writer would answer a
request on: `Open` or `Verifying`, and not labelled
`observability.krateo.io/analysis: human` (a person analyzes it). This is
alert-provider's own rule (`Writer.Reanalyze`); it drops a request on any
other incident unanswered. It does not ask when

- `spec.reanalysis` is already set: a pending request, a person's, wins and
  is left as it is;
- it has already asked in this episode. In the same patch as its request it
  records the episode on the incident, as the annotation
  `observability.krateo.io/stale-reanalysis: <lastTransitionTime>/<count>`
  (the condition's `lastTransitionTime` in RFC 3339 UTC, and
  `status.reanalysis.count` when it asked), and it decides from that record
  alone. No time the writer stamped is compared with one the controller
  stamped, so the two clocks may disagree: before this change, a writer clock a
  second behind made an answered episode look unanswered.

A new analysis that targets an unserved version again keeps the condition
`True`, with the same `lastTransitionTime`: no second request. Once that
analysis is in (`status.reanalysis.count` grew past the record and no request
is pending), the condition's message says so, and only a person can ask again,
with the portal's Re-run analysis; the controller emits one
`StaleAfterReanalysis` Event when this begins. The target served, then
unserved again, starts a new episode, which asks again. A person's
reanalysis does not answer an episode for the controller: if one runs in an
episode the controller has not asked in, the controller still asks once. Since
the controller asks only where the writer answers, a request can be dropped
unanswered only in a race: the incident changes state between the request and
its consumption. The record still names the episode, so the request is not
filed again.

Upgrading to a release with this change: an incident whose episode is `True` today has
no record, so the controller asks once more for it, then records it.

### The budget

The controller requests at most `StaleReanalysisBudget` (3) reanalyses for
one incident, across all episodes (#28). It counts its own requests in the
annotation `observability.krateo.io/stale-reanalyses: <n>`, written in the same
patch as each request. A person's requests are not counted, and a person can
always ask. An incident without the count that carries the episode record
counts 1. A count that does not parse counts as the budget spent.

With the budget spent, an episode that would call for a request gets none.
The incident instead gets the condition `ReanalysisBudgetExhausted`, `True`,
reason `BudgetSpent`, with one Event when it begins:

```
the controller has requested 3 reanalyses for this incident's stale applyActions, its budget of 3; a person must re-run the analysis (the portal's Re-run analysis, spec.reanalysis)
```

It is read while `Open` or `Verifying`, and removed when the episode ends
(the target is served or re-targeted) or has its request.

It writes the request with a JSON merge patch of `spec.reanalysis` alone that
carries the `resourceVersion` it read; on a conflict it reads the incident
again and checks the conditions above again. Each request is an Event and a
log line with reason `ReanalysisRequested`.

## Rules the apiserver enforces

| Rule | Message |
|---|---|
| `spec.alertRef` does not change | `alertRef is immutable` |
| `spec.closed` stays `true` once set | `closed cannot be unset` |
| `status.resolution` is set exactly when `state` is `Resolved` or `Closed` | `resolution is set exactly when state is Resolved or Closed` |
| `Resolved` goes with `by: verify`, `Closed` with `by: user`, `by: alert-gone`, `by: analysis-failed` or `by: alert-recovered` | `Resolved goes with resolution.by verify, Closed with resolution.by user, alert-gone, analysis-failed or alert-recovered` |
| a `Resolved` incident only becomes `Closed`; a `Closed` one stays `Closed` | `Resolved can only become Closed, and Closed is final` |

A writer's status patch that breaks a rule is rejected whole. In particular, a
writer finishing an analysis on an incident a human already closed cannot move
it to `Open`.

## IncidentApply

One request to run an Incident's apply script as the user who creates it: group
`observability.krateo.io`, version `v1alpha1`, plural `incidentapplies`, short
name `incapply`, namespaced (the incident's namespace), with a status
subresource. A sample: [`examples/incidentapply`](../examples/incidentapply/README.md).

| Field | Type | Written by | Meaning |
|---|---|---|---|
| `spec.incidentRef.name` | string, required | the creator | the Incident, in this object's namespace |
| `spec.requestedBy.username`, `.groups` | string, []string, required | the `incidentapply-requested-by` admission policy | the user the apiserver authenticated for the create, written over anything the client sent. The script runs as this user |
| `status.phase` | `Running` \| `Succeeded` \| `Failed` \| `Rejected` | controller | absent until the controller acts. `Rejected`: the script never ran; `Failed`: it exited non-zero or did not finish in time |
| `status.message` | string | controller | why it was rejected, or how it ended |
| `status.script` | string (bash) | controller | the apply script as it ran |
| `status.exitCode` | int 0-255 | controller | absent when the run produced none |
| `status.output` | string | controller | the end of the run's stdout and stderr, at most 4096 bytes |
| `status.startedAt`, `status.finishedAt` | time | controller | when the pod was created; when the run ended or the request was rejected |

The controller emits one Event per request when it reaches a terminal phase,
reason `ApplyFinished`, its message starting with the phase
(`Succeeded: the apply script exited 0`). It deletes the request its TTL
(`apply.ttl`, 30 days by default) after `finishedAt`.

`spec` is immutable (`spec is immutable`). `kubectl get incidentapplies` prints
`Incident`, `User`, `Phase`, `Exit` and `Age`.

## Go

- `v1alpha1.Incident` satisfies provider-runtime's `resource.Managed`,
  `v1alpha1.IncidentList` its `resource.ManagedList`.
- `v1alpha1.IncidentApply` satisfies `resource.Managed` too.
- Constants: `RequesterPolicy`, `MaxApplyOutput`, `ReasonApplyFinished`, the `Apply*` phases, `LabelAlert`, `LabelAnalysis` and `AnalysisHuman`, the `State*`, `Script*`, `ResolvedBy*`,
  `Trigger*`, `Source*`, `Category*`, `Owner*`, `OwnerEvidence*` and `ReanalysisCause*` values,
  `ReanalysisFeedbackApplyActionStale`, `TypeReproduced`,
  `TypeChecksUnknown`, `TypeAlertGone`, `TypeApplyActionStale`, `TypeReanalysisBudgetExhausted` and their reasons,
  `AnnotationStaleReanalysis`, `AnnotationStaleReanalyses` and `StaleReanalysisBudget`.
- `apis.AddToScheme` registers the group.
