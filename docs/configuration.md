---
type: Configuration
title: incident-provider — configuration
description: The controller's flags and environment variables, the incident-provider chart values, and the check pod's identity, RBAC and network policy.
resource: github.com/krateo-platformops/incident-provider
tags: [configuration, helm, rbac, networkpolicy]
timestamp: 2026-09-25T00:00:00Z
---

# Configuration

## Controller flags

Every flag has an environment variable, `INCIDENT_PROVIDER_<NAME>`, which
sets its default. The chart sets them from its values.

| Flag | Environment | Default | Meaning |
|---|---|---|---|
| `-poll` | `POLL_INTERVAL` | `1m` | time from the end of one check of an incident to the start of the next |
| `-settle-window` | `SETTLE_WINDOW` | `5m` | how long, from entering `Verifying`, a verify exit `1` is retried before the incident goes back to `Open` |
| `-no-verdict-runs` | `NO_VERDICT_RUNS` | `6` | consecutive precondition or verify runs without exit `0` or `1` after which the script stops and the incident gets `ChecksUnknown=True`; `0` disables this bound |
| `-no-verdict-for` | `NO_VERDICT_FOR` | `24h` | how long runs may give no exit `0` or `1` before the script stops, from the end of the first run of the streak; `0` disables this bound |
| `-alert-gone-grace` | `ALERT_GONE_GRACE` | `10m` | how long an `Open` or `Verifying` incident's Alert must stay NotFound before the incident is closed with `resolution.by: alert-gone` |
| `-retention` | `RETENTION` | `720h` | how long a `Closed` or `Resolved` incident is kept after `status.resolution.at` before it is deleted (when `status.resolution.at` plus the retention passes, not at a poll); `0` keeps them for ever. An incident with no `resolution.at` is never deleted |
| `-check-timeout` | `CHECK_TIMEOUT` | `1m` | deadline of one check run, the pod's `activeDeadlineSeconds` |
| `-checks-namespace` | `CHECKS_NAMESPACE` | none, required | namespace the check pods run in |
| `-apply-timeout` | `APPLY_TIMEOUT` | `2m` | deadline of one IncidentApply run, the apply pod's `activeDeadlineSeconds` |
| `-apply-ttl` | `APPLY_TTL` | `720h` | how long a finished IncidentApply is kept before the controller deletes it |
| `-credentials-namespace` | `CREDENTIALS_NAMESPACE` | none, required | namespace of the `<username>-clientconfig` Secrets authn writes at login |
| `-check-pod-template` | `CHECK_POD_TEMPLATE` | `/etc/incident-provider/check-pod.yaml` | the check pod spec template |
| `-debug` | `DEBUG` | `false` | debug logging |
| `-sync` | `SYNC_PERIOD` | `1h` | informer resync period |
| `-max-reconcile-rate` | `MAX_RECONCILE_RATE` | `5` | concurrent reconciles |
| `-leader-election` | `LEADER_ELECTION` | `false` | leader election, Lease `incident-provider.observability.krateo.io` |
| `-closed-reason-policy` | `CLOSED_REASON_POLICY` | none | name of the ValidatingAdmissionPolicy and binding that let only `closedReason.writers` write the closed-reason annotation |
| `-closed-reason-policy-hash`, `-closed-reason-binding-hash` | `CLOSED_REASON_POLICY_HASH`, `CLOSED_REASON_BINDING_HASH` | none | fingerprints of that policy and binding as the chart rendered them. Empty (the chart gives none without writers): the annotation is never believed. The live objects must match |
| `-timeout` | `TIMEOUT` | `1m` | timeout of one reconcile |
| `-global-reconcile-rate` | `GLOBAL_RECONCILE_RATE` | `20` | reconciles per second across all incidents (a token bucket, bursts of 10×); a failed reconcile backs off per incident, 1 s to 60 s |

A pod that has not finished `check-timeout` + 1 minute after its creation, for
example one never scheduled, counts as a timeout.

The controller serves metrics on `:8080` and `/healthz`, `/readyz` on `:8081`.
Logs are JSON in the OTel log model, `service.name: incident-provider`.

## The check pod template

The chart renders a pod spec into the ConfigMap `incident-provider-check-pod`,
which the controller reads at start. It must have one container and a
`serviceAccountName`. The template supplies the service account, image,
resources, pod security context, image pull secrets, node selector and
tolerations. The controller sets the rest, whatever the template says:

- the script, from a ConfigMap owned by the pod, run as `bash /check/check.sh`;
- `restartPolicy: Never`, `activeDeadlineSeconds` from `-check-timeout`;
- `runAsNonRoot`, the `RuntimeDefault` seccomp profile, no privilege
  escalation, all capabilities dropped, a read-only root filesystem, no host
  namespaces, no service links;
- a 16Mi `emptyDir` at `/tmp`, which is `HOME`;
- no DNS: `dnsPolicy: None`, with `127.0.0.1` as the only nameserver.

The pod passes the `restricted` Pod Security Standard, which the checks
namespace enforces.

An apply pod is the same pod with `automountServiceAccountToken: false`, the
requester's kubeconfig mounted read-only at `/kube` from a Secret owned by the
pod, and `KUBECONFIG=/kube/config`; its deadline is `-apply-timeout`.

## Chart values (`helm/incident-provider`)

| Value | Default | Meaning |
|---|---|---|
| `image.repository`, `image.tag`, `image.pullPolicy` | `ghcr.io/krateo-platformops/incident-provider`, appVersion, `IfNotPresent` | the controller image |
| `imagePullSecrets` | `[]` | for the controller pod |
| `serviceAccount.create`, `serviceAccount.name` | `true`, `incident-provider` | the controller's service account |
| `controller.pollInterval`, `controller.settleWindow` | `1m`, `5m` | see the flags |
| `controller.noVerdictRuns`, `noVerdictFor`, `alertGoneGrace` | `6`, `24h`, `10m` | see the flags. With the default poll interval, six runs without a verdict take about six minutes |
| `controller.retention` | `720h` | see `-retention`. The controller's Role gains `delete` on `incidents` for it |
| `controller.debug`, `syncPeriod`, `maxReconcileRate`, `leaderElection` | `false`, `1h`, `5`, `true` | see the flags |
| `resources`, `podSecurityContext`, `securityContext` | small, non-root, read-only | the controller pod |
| `apply.timeoutSeconds` | `120` | the apply deadline |
| `apply.ttl` | `720h` | how long a finished IncidentApply is kept |
| `apply.credentialsNamespace` | `""` (the release namespace) | where authn writes `<username>-clientconfig` |
| `apply.credentialsRole` | `true` | the Role and RoleBinding with which the controller reads the Secrets of that namespace; `false` renders neither, see [below](#the-right-to-read-login-credentials) |
| `checks.namespace` | `krateo-incident-checks` | where check and apply pods run. Give the checks a namespace of their own, which holds nothing else; the release namespace is refused |
| `checks.createNamespace`, `checks.namespacePodSecurity` | `true`, `restricted` | create it, with `pod-security.kubernetes.io/enforce: restricted` (and `enforce-version: latest`); empty `checks.namespacePodSecurity` writes no pod-security label, for a platform that labels every namespace itself (a vCluster with `policies.podSecurityStandard` does, and two writers of one label are redeployed over and over) |
| `checks.timeoutSeconds` | `60` | the check deadline |
| `checks.serviceAccount` | `incident-check` | the check pods' identity |
| `checks.clusterRoles` | `[]` | more cluster roles bound to it besides `incident-provider-check-reader`; `view`, `edit`, `admin` and `cluster-admin` are refused when the chart renders |
| `checks.podLogNamespaces` | left out: the namespaces of `checks.platformNamespaces` | namespaces in which a platform incident's checks may read pods' logs; `[]`: none; see [below](#what-the-check-pods-can-do) |
| `checks.readerRefresh` | `5m` | how often the controller rewrites `incident-provider-check-reader` from discovery |
| `checks.image.*` | `ghcr.io/krateo-platformops/incident-provider-check`, appVersion | bash, kubectl and jq |
| `checks.platformNamespaces` | the release namespace | namespaces whose incidents run under the platform identity; everything else is a tenant. Only alert-provider's home namespace until alert-provider has the same list |
| `apply.recordsNamespace`, `apply.createRecordsNamespace` | `krateo-incident-records`, `true` | namespace holding the output of tenant IncidentApply runs (tenants cannot read it) |
| `apply.recordsNamespacePodSecurity` | `restricted` | the `pod-security.kubernetes.io/enforce` label on the records namespace; empty writes none (see `checks.namespacePodSecurity`). A ResourceQuota `pods: 0` keeps every pod out of that namespace whichever label wins |
| `checks.tenant.subjectGroupPrefix` | empty | adds Group `<prefix><namespace>` to each tenant RoleBinding |
| `checks.tenant.namespacePatterns` | empty | regular expressions of the namespaces tenants get; `apply.recordsNamespace` may match none |
| `checks.tenant.identityGrace` | `24h` | how long a tenant namespace keeps its identity after its last live confined incident |
| `closedReason.writers` | `[]` | user names that may add, change or remove the annotation `observability.krateo.io/closed-reason` on an Incident (a service account is `system:serviceaccount:<namespace>:<name>`). Empty: no policy is installed, nothing is blocked, and `resolution.by` is never `analysis-failed` or `alert-recovered`: set it to keep `analysis-failed` and to get `alert-recovered`. Alert-provider's account must be listed even if nobody uses its self-closing, otherwise `analysis-failed` is recorded as `user`. A backup restore with closed, annotated incidents needs the restoring account listed for that time. See [overview](./overview.md#closed-by-the-writer) |
| `checks.imagePullSecrets`, `resources`, `podSecurityContext`, `nodeSelector`, `tolerations` | | the check pod template |
| `checks.networkPolicy.enabled` | `true` | the check NetworkPolicy |
| `checks.networkPolicy.apiServerEgress` | `address` | how the policy names the apiserver: `address`, `port`, `external` or `cilium` |
| `checks.networkPolicy.apiServer` | `[]` | `address` only: `[{cidr, ports}]`; empty looks the apiserver up at every render |
| `checks.networkPolicy.apiServerPorts` | `[]` | `port` and `cilium` only, and required there, no default: the apiserver's own port, often 6443, not the Service's 443; `port` refuses 443 |

## What the check pods can do

- **Read:** `get`, `list`, `watch` on every resource the API server serves,
  in every group, except Secrets (in any group) and subresources, through
  `incident-provider-check-reader`. RBAC
  cannot subtract, and a wildcard would include Secrets, so the controller
  writes that role's rules from discovery, at start and every
  `checks.readerRefresh`: a resource installed later becomes readable within
  that interval. A group discovery cannot read keeps the rules it had.
  Subresources stay out because they read past the object: a node's, pod's or
  service's `proxy` reaches endpoints other than the apiserver. Nothing grants
  writes. An admission policy limits what the controller may write into the
  role, see [below](#what-the-controller-may-write-into-the-read-roles).
- **Pods' logs: only in a list of namespaces.** `checks.podLogNamespaces`
  names them; left out, they are those of `checks.platformNamespaces`. The role
  `incident-provider-check-logs` (`get` on `pods/log`, nothing else) is bound by
  a RoleBinding in each. A script that reads a log elsewhere ends as unknown,
  never as a verdict, with the reason "the script may not read pods' logs in
  that namespace": write such a check from the pod's status and its events. When
  the list changes, the chart restarts the controller, and a check that had
  stopped for that reason runs again by itself; if it still may not read the
  log, it stops again after `noVerdictRuns` runs. A
  namespace you name must exist, or the install or upgrade is refused before
  anything changes. One that only comes from `checks.platformNamespaces` and does
  not exist is left out, named in the release notes and in the annotation
  `observability.krateo.io/pod-log-namespaces-missing` of that role, and bound by
  the next upgrade after it exists. **If you delete a namespace you named, take
  it out of the list first:** otherwise every later upgrade is refused until it
  is out or the namespace exists again. A role in `checks.clusterRoles` that
  holds `pods/log` grants access to logs in all namespaces; only for
  administrators. Checks of tenant incidents
  read the logs of their own namespace, as before.
- **What a check may print:** names, counts, states and times. What it prints
  is stored nowhere: the Incident, its conditions and the request for a new
  analysis hold the exit code and a reason in the controller's own words. It is
  in the check pod's own log until the controller deletes the pod, and a log
  collector may copy it from there. A pod's log can hold anything the program
  wrote: personal data, addresses, a password or a token. So a script reads a log to
  decide and never prints lines of it: `kubectl logs ... | grep -c <pattern>`
  or `grep -q`, not `kubectl logs ... | tail`. The same goes for ConfigMaps and
  whole objects (`-o yaml`).
- **A check that got no answer from the cluster is reported as unknown.** A check pod does not run the script directly: it runs the
  controller's own `wrapper.sh` (a key of the check's ConfigMap, like the script; no new image), which first asks the API server
  `/version` (a question every identity may ask, so it needs no right) and runs the script with a `kubectl` first in its `PATH`. That
  `kubectl` passes the arguments, input, output, error text and exit code through unchanged and notes every call that got no
  answer. An answer is: exit 0 (an empty result of `--ignore-not-found` included); exit 1 with a `NotFound` from the server
  (kubectl prints it from the status reason: `Error from server (NotFound)`), or a `wait` or `rollout status` that ran out of time or
  found nothing; `diff` or `auth can-i` ending 1 with no error text. Not an answer: no connection, a 401, 403, 429 or 5xx, a request
  that timed out, a kind the server does not know, a missing login, a kubectl that did not run or was killed (126, 127, 137 ...), and
  any text nobody recognised. The few texts it matches are pinned by tests against the kubectl of the check image. If any call got no
  answer, or the first question did not, the run ends with exit 70 and a last line that says why, whatever the script returned; the
  controller reads every code but 0 and 1 as unknown (`ChecksUnknown` after `noVerdict` runs). This holds for every script, whatever it does
  with the exit code; a tenant check that reads outside its rights is unknown, not a verdict. A
  script that ends with 0 or 1 without one question to the cluster (no `kubectl`, or only `config`, `version --client`, `help`) is
  unknown too: "the check asked the cluster nothing". Not covered: a `kubectl` called by its absolute path (a script that uses only
  that is unknown for having asked nothing), and a call still running in the background when the script ends. The error text of a
  call arrives when the call ends, not while it runs. Apply pods are not wrapped. This protects against honest scripts that handle a
  failure wrongly; it is not a boundary against a hostile script. A script that passes `--request-timeout` itself gets kubectl's refusal (with that flag kubectl stops using the pod's in-cluster configuration and dials localhost:8080), so a script bounds its time with `timeout`.
- **Reach:** the apiserver and nothing else; no ingress. kubectl
  finds it from `KUBERNETES_SERVICE_HOST`, so the pods need no DNS, and they
  get none: the controller sets `dnsPolicy: None` with `127.0.0.1` as the only
  nameserver, since a lookup that reaches cluster DNS is forwarded outside and
  would carry data out. `checks.networkPolicy.apiServerEgress` says how the
  policy names the apiserver:
  - `address` (default): by IP. With `checks.networkPolicy.apiServer` empty, the
    chart looks up the `kubernetes` Service and its EndpointSlices at every
    render and allows their addresses and ports. The slices are found by the label
    `kubernetes.io/service-name=kubernetes`, because their name differs between
    clusters. A render without cluster access (`helm template`) finds nothing: the
    policy then allows no egress, and the install notes say so. When the Service
    answers and no slice lists an address (the apiserver is not registered for a
    moment, in a control-plane repair), the render is refused and the live policy
    stays as it is until the next one.
  - `cilium`: for a Cilium cluster, where an ipBlock does not select the apiserver
    when its address is a node's (measured on kind with Cilium 1.20, where the apiserver runs on a
    node of the cluster: an ipBlock with the endpoint address and its port was blocked, before and
    after an apiserver restart; where the endpoint is not a node this was not measured, so `address`
    may work there). The NetworkPolicy allows no egress, as in
    `external`, and the chart renders one more object beside it, a
    `CiliumNetworkPolicy` named `<release>-checks-apiserver` in `checks.namespace`:
    the same pods (`app.kubernetes.io/component: incident-check`), egress only to
    the entity `kube-apiserver` on the ports in `checks.networkPolicy.apiServerPorts`
    only, no other entity, no ingress rule. The entity names a machine, not a port,
    so without `toPorts` every port of the apiserver's machine would be open (the
    kubelet's 10250, etcd, SSH): `apiServerPorts` is required here, with no
    default, and is the port the apiserver itself listens on, often 6443, not the
    Service's 443 (policy sees the address after the Service has been translated).
    It changes
    nothing about ingress: the NetworkPolicy already selects these pods for
    Ingress with no rule, so ingress is denied, and the two policies add up. The
    render never asks the cluster whether it serves `cilium.io/v2`
    `CiliumNetworkPolicy` (helm's capabilities hold that only when helm asks a
    live API server, never under `helm template`): on a cluster without Cilium
    the install or upgrade fails on that object when helm maps it, before any
    object is changed, and the release keeps what it had. Rendered by core-provider as a composition, the refusal is the condition `ChartRenderable=False` with reason `UnservedKind` in the composition's status; the policies already in the cluster are left as they were (same objects, the fence still holds), and the next reconcile renders again once the kind is served, with nothing to do. `checks.networkPolicy.apiServer` must stay empty.
  - `external`: not at all. The policy allows no egress, and a policy you apply
    yourself opens the apiserver, because policies add up.
  - `port`: by its port alone, `checks.networkPolicy.apiServerPorts`, with no
    address. It works on every network, and it is **wider**: a check can then reach any
    host on that port, so a script could send what it reads to one. Use it only
    where `address` has no effect and `external` is not possible.

  **The fence needs a cluster that enforces NetworkPolicy.** On a cluster
  without a policy engine (on GKE: no Dataplane V2 and no Calico network policy;
  only kube-proxy and netd running) the NetworkPolicy object exists but does
  nothing, and check pods can reach whatever the node network allows. The
  read-only RBAC and `dnsPolicy: None` still apply, but scripts are no longer
  kept from the network. Enable enforcement on any cluster that runs checks.
  Nothing in the chart can detect its absence, so verify it per cluster.
  "The policy is present" proves nothing: on an unenforced cluster it lists and
  describes exactly as if it worked, with no status, event or warning. The
  acceptance test is a **negative reachability test** on an enforcing cluster:
  from a check pod, a connection to an address other than the apiserver must
  fail, with a control connection to the apiserver succeeding. GKE clusters are
  unenforced by default, so a throwaway cluster used for that test needs
  `--enable-network-policy` (or Dataplane V2) at create time.

## What the controller can do

| Scope | Resources | Verbs |
|---|---|---|
| cluster | `incidents.observability.krateo.io` | get, list, watch, update, patch |
| cluster | `incidents/status` | get, update, patch |
| cluster | `events` (core and `events.k8s.io`) | create, patch |
| cluster | `incidentapplies.observability.krateo.io` | get, list, watch, update, patch, delete |
| cluster | `incidentapplies/status` | get, update, patch |
| cluster | `subjectaccessreviews` | create |
| cluster | `alerts.observability.krateo.io` | get (whether an incident's Alert still exists; read past the cache, once a poll interval per `Open` or `Verifying` incident) |
| cluster | `mutatingadmissionpolicies`, `mutatingadmissionpolicybindings` named `incidentapply-requested-by` | get |
| cluster | the `clusterroles` named `incident-provider-check-reader` and `incident-provider-check-reader-ns` | get, update, escalate (their rules grant reads the controller does not hold); what it may write into them is limited, see [below](#what-the-controller-may-write-into-the-read-roles) |
| checks namespace | `pods`, `configmaps` | get, list, watch, create, delete |
| checks namespace | `pods/log` | get |
| checks namespace | `secrets` | create |
| credentials namespace | `secrets` | get (not with `apply.credentialsRole: false`) |
| its namespace | `leases` | get, create, update (leader election) |

The controller can create pods only in the checks namespace, where the only
service account with any rights is the read-only check one. It reads Secrets
only in the credentials namespace: every user's login credentials, as snowplow
does, which lets it act as any user who has logged in. It uses them only to run
an apply script someone asked for as that same user, and never as itself.

### The right to read login credentials

With `apply.credentialsRole: false` the chart renders no Role and no RoleBinding for
the Secrets of the credentials namespace. Something else then gives the
controller's service account `get` on each user's `<username>-clientconfig`, by
name, for example authn with its value `credentialReaders`. Set it up before you
switch the Role off.

The controller tries each name the Secret can have. The API server answers 403 for
a name without a right, whether or not the Secret exists, so a 403 means "try the
next name". If no name gave the user's Secret and at least one was answered 403,
the controller asks again for five seconds, because a right given by name follows
the Secret by a moment; then the run is rejected with "the access of <username>
is not ready yet: try again in a few minutes; if it stays so, log in again". A
user who never logged in gets the same answer there. If every name is answered
404, the answer is "log in again", at once. While it waits, the run keeps one of
the controller's `controller.maxReconcileRate` workers for these requests (5 by
default), so many such runs at once queue up.

### What the controller may write into the read roles

The controller writes the rules of `incident-provider-check-reader` and
`incident-provider-check-reader-ns` from discovery. The ValidatingAdmissionPolicy
`incident-provider-read-roles` and its binding limit what it may write there.
They apply to the controller's own account only; what an administrator writes is
not looked at.

| | Allowed |
|---|---|
| verbs | `get`, `list`, `watch` |
| API groups, resources | by name, never `*`; never `secrets`, in any group |
| subresources | `pods/log` with `get`, in a rule of its own, in `incident-provider-check-reader-ns` only |
| `nonResourceURLs`, `resourceNames`, `aggregationRule` | none |
| labels, annotations, owner references, finalizers | unchanged |
| other ClusterRoles | none |

A write outside these limits is refused, and so is one the policy cannot judge
(`failurePolicy: Fail`). The role then keeps the rules it has. You see it in the
controller's log (`check reader role not refreshed`, with the policy's reason)
and as a Warning Event `ReadRoleRefused` on the ClusterRole, again at every
`checks.readerRefresh` until the cause is gone:

```sh
kubectl get events -A --field-selector reason=ReadRoleRefused
```

An `aggregationRule` added to one of the two roles by hand has that effect, and
the Event says so: take it out, and the next renewal writes the role again. To give the checks more than
these reads, name a role of your own in `checks.clusterRoles`. The limits hold
while the policy and its binding are in the cluster.

### With core-provider's RBAC policy set to Deny

core-provider's `cdcRBACPolicy` looks at the roles a composition writes. With its
default, `Warn,Audit`, there is nothing to do. With `Deny` it refuses a role that
carries `escalate` or `bind`. The ClusterRole `incident-provider` carries both, on
roles given by name, so this release needs an exception in core-provider's values,
set before the switch to `Deny`:

```yaml
cdcRBACPolicy:
  exceptions:
    - ClusterRole//incident-provider/<release>
```

`<release>` is the name of the Helm release, which core-provider chooses:

```sh
kubectl get clusterrole incident-provider -o jsonpath='{.metadata.annotations.meta\.helm\.sh/release-name}'
```

Without the exception an install or upgrade of this chart stops at that role, and
the composition's conditions say so.

## Roles for people

The portal's Close, "I applied it", Re-run analysis, Discard and Run apply act with the
clicking user's own token. The chart ships two ClusterRoles for that and binds
neither; bind them to your groups, cluster-wide or per namespace with a
RoleBinding.

| ClusterRole | Verbs | Allows |
|---|---|---|
| `krateo-incident-viewer` | get, list, watch on incidents and incidentapplies | reading incidents and their runs |
| `krateo-incident-responder` | get, list, watch, patch, delete on incidents; get, list, watch, create on incidentapplies | Close (`spec.closed`), "I applied it" (`spec.applied`), Re-run analysis (`spec.reanalysis`), Discard (delete), Run apply (create an IncidentApply) |

Run apply also needs `patch` on the incident, which the controller checks, and
the script can do only what the user's own roles allow.

Neither grants `incidents/status`: only the writer and the controller change
an incident's status. Both carry `helm.sh/resource-policy: keep`, so
uninstalling the chart leaves them and the bindings made to them keep working.

### Tenants

An Alert in a tenant namespace opens its Incident in that namespace (alert-provider), and the
controller moves it through its lifecycle and retires it like any other: it is cluster-wide and
holds no namespace of its own. A tenant reads its own incidents, and only those:

- `krateo-incident-viewer` carries `rbac.krateo.io/aggregate-to-tenant-reader: "true"`, so its
  rules fold into the aggregating ClusterRole `krateo-role-tenant-reader`
  (krateo-capability-roles), which is read-only by design.
- A tenant receives that role through a RoleBinding in **its own namespace**, never a
  ClusterRoleBinding, so it lists and gets the incidents and incidentapplies of that namespace and
  of no other. It cannot close, discard, re-run or run apply: that is the responder, which is not
  aggregated and not bound to tenants.

The portal's lists for a tenant read as the tenant's own token, so they return only what that
RoleBinding allows. `TestATenantReadsItsOwnNamespacesIncidentsOnlyEnvtest` asks a real API
server, as each of two tenants (impersonation), with the rules the chart renders.

#### Tenant incident checks are confined by credentials

An incident is a tenant's when its own `metadata.namespace` is not in `checks.platformNamespaces`
(default: the release namespace). Nothing the incident says about itself decides it.

- A tenant incident runs only the scripts of `spec.confinedHowToFix` (same shape as
  `status.howToFix`). Its check pods run as the service account `incident-check-ns-<namespace>` (the
  whole namespace name, never truncated or hashed, so no crafted namespace name can take another's
  account), in the checks namespace. A RoleBinding `incident-check` in the tenant namespace binds that account to the
  ClusterRole `incident-provider-check-reader-ns`: reads of namespaced resources, no Secrets, no
  subresource but a pod's log. A RoleBinding grants inside its namespace only, so the script reads
  that namespace and no other, and no cluster-scoped object. It is never bound to `view` or to the
  cluster-wide reader. When `checks.tenant.subjectGroupPrefix` is set, the binding also names the
  Group `<prefix><namespace>`.
- The confinement is the credentials. Whatever a script names, the API server answers 403 for
  anything outside the namespace. A text filter that refuses a script naming another namespace is a
  courtesy and is not relied on.
- A tenant incident carrying scripts or an `applyAction` in `status.howToFix` is refused: condition `ScriptsRefused` says
  why and nothing runs. A platform incident carrying `spec.confinedHowToFix` is refused too, because
  no confined identity exists for a platform namespace. A controller older than this feature finds
  nothing it can run in `spec.confinedHowToFix`, so a rollback fails closed.
- A tenant incident's `applyAction` is the portal's alone: the controller never runs it, never
  observes its target and never re-targets it (`ApplyActionStale` is for platform incidents).
- The controller makes no tenant identity and starts no tenant check unless it reads, live, both the
  ValidatingAdmissionPolicy `<release>-tenant-bindings` and its binding of the same name, and the
  binding denies. Without them the incident gets `ScriptsRefused` with reason `AdmissionPolicyMissing`
  and an Event, and runs nothing until they are back.
- The admission policy and its binding must also be the ones the chart rendered. The chart stamps
  both with the annotation `observability.krateo.io/spec-hash` and hands the controller the same
  fingerprints (SHA-256 of the JSON of every field that decides what they let through: failurePolicy,
  matchPolicy, the resource rules and their scope, the match conditions, variables and validations;
  for the binding, the policy name and actions) in `INCIDENT_PROVIDER_TENANT_POLICY_HASH` and
  `INCIDENT_PROVIDER_TENANT_BINDING_HASH`. The controller recomputes them from the live objects, read
  uncached. A policy edited to let more through, a failurePolicy of Ignore, a namespace selector that
  exempts a namespace, a binding that does not deny, a param or an extra match: any difference gives
  `ScriptsRefused` with reason `AdmissionPolicyDrifted`, and nothing tenant runs until it is put back
  (`helm upgrade` does it). The annotation is for operators; the controller trusts the fingerprint it
  was given, not the annotation, which anyone able to edit the policy can edit too.
- A tenant that deletes, or edits, its own RoleBinding `incident-check` (a namespace admin can) only
  breaks its own checks: the running check's pod loses its identity generation, so that run is dropped
  and run again, and the next check recreates the RoleBinding with the right subjects. It gains nothing,
  because binding the tenant check role takes the `bind` right on that ClusterRole, which only the
  controller holds, so a RoleBinding the tenant writes itself cannot name it. The cost is a delayed
  verdict, not a wrong one: a run that spans the deletion is never recorded.
- `apply.recordsNamespace` must be a namespace tenants cannot reach. The chart refuses to render, and
  the controller refuses to start, when it is the release namespace, the checks namespace, a platform
  namespace, or matches a regular expression of `checks.tenant.namespacePatterns` (the namespaces
  tenants are given; empty by default).
- When `checks.tenant.subjectGroupPrefix` changes, the sweeper (every `SweepInterval`) rewrites the subjects
  of every existing RoleBinding to the new form (empty removes the group), and replaces one whose
  roleRef is wrong. Upgrade the chart so the admission policy carries the same prefix.
- A tenant check pod carries the generation of its identity (the UIDs of its service account and
  RoleBinding). If the sweeper deleted or recreated them while the pod ran, the run is dropped
  unrecorded, since its 403s describe the missing identity and not the incident, and the check runs again.
- The controller creates no pod until the service account and RoleBinding exist, and never falls back
  to the platform identity. It deletes both when the namespace is gone, or has had no live incident
  with confined scripts for `checks.tenant.identityGrace`.
- A ValidatingAdmissionPolicy (the chart needs Kubernetes 1.30 and refuses to render below it)
  lets the controller write only the RoleBinding `incident-check`, naming that ClusterRole, with
  exactly the namespace's service account (compared by exact name) (and group, if a prefix is set) as subjects, and never in a
  platform namespace. The controller holds `bind` on that one role and no other. It writes that role's rules from
  discovery, within [these limits](#what-the-controller-may-write-into-the-read-roles).
- Invariant 1: `checks.platformNamespaces` holds nothing but alert-provider's home namespace
  until alert-provider has the same list. Invariant 2: text a tenant can read (an incident's
  `lastChecks` output, the `ChecksUnknown` message, an Event, a reanalysis feedback) is produced only
  by a run under the confined identity. A finished pod of a tenant incident that did not run as its
  namespace's service account is deleted unread.
- IncidentApply in a tenant namespace keeps its exit code and state; **a tenant sees no apply output,
  by design**: the run has a platform administrator's rights and may print what a tenant must not
  read. The output (the end of the log, at most 4096 bytes, cut again to 16 KiB with the marker
  `[output truncated]` before it is written) goes to one ConfigMap in `apply.recordsNamespace` (default
  `krateo-incident-records`, a namespace of its own that tenants cannot read; the controller's
  ConfigMap rights are limited to it), named in `status.outputRef`. The controller deletes the record
  when the IncidentApply is deleted or reaches its TTL; because an owner reference cannot cross
  namespaces, a sweep also deletes any record whose IncidentApply is gone. The script runs as the
  user who asked, with that user's own rights.
- Why the tenant role's rules come from discovery: the role must read every namespaced resource the
  cluster serves, including custom resources installed later, but never Secrets, and RBAC can neither
  subtract nor use a wildcard that excludes Secrets. A static list would go stale with every new CRD.
  So the controller rewrites the rules from API discovery, and RBAC lets it write rules it does not
  itself hold only with `escalate` on that one role. An admission policy limits what it may write
  there ([the limits](#what-the-controller-may-write-into-the-read-roles)). Resources that hold credentials under a name other than `secrets` are readable
  by a tenant check in its own namespace.

```sh
kubectl create clusterrolebinding sre-incident-responder --clusterrole=krateo-incident-responder --group=sre
```
