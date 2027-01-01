# Changelog

## Unreleased

- **An admission policy limits what the controller may write into the checks' two read roles.** `incident-provider-read-roles` (a ValidatingAdmissionPolicy with its binding) allows the controller's account `get`, `list` and `watch` on groups and resources given by name, never Secrets, and a pod's log in the tenant role only. What the controller writes from discovery passes unchanged, and nobody else's writes are looked at. A refused write is an error line in the controller's log and a Warning Event `ReadRoleRefused` on the ClusterRole, at every `checks.readerRefresh`; the role keeps the rules it has. **Before you upgrade:** if you gave `incident-provider-check-reader` or `incident-provider-check-reader-ns` an `aggregationRule`, take it out. There is no new value. See `docs/configuration.md`.
- **The right to read login credentials can be given by Secret name.** New value `apply.credentialsRole` (default `true`: as before, a Role for the Secrets of the credentials namespace); `false` renders no Role and no RoleBinding, for a platform where something else, such as authn's `credentialReaders`, gives the controller's account `get` on each user's Secret. A name answered with 403 no longer ends the search: the controller tries the next one, asks again for five seconds, and then rejects the run with "try again in a few minutes; if it stays so, log in again" instead of an error that is retried. Names answered with 404 only still give "log in again". See `docs/configuration.md`.
- **The checks have a namespace of their own.** The chart refuses `checks.namespace` when it is the release namespace, and says what to do. The default, `krateo-incident-checks`, is not affected. **Before you upgrade:** if you set it to the release namespace, name another one.
- **The checks need fewer rights.** The check service account has a role of its own, `incident-provider-check-reader`, which the controller keeps current: every resource but Secrets and subresources. `checks.clusterRoles` is empty by default (before: `[view]`), and the update removes the binding `incident-provider-check-view`. `view`, `edit`, `admin` and `cluster-admin` in `checks.clusterRoles` are refused with a sentence that says what to do: take them out before the update. An upgrade with `--reuse-values` from 0.22.1 or earlier carries the old default `[view]` along, also if you never set it: add `--set-json 'checks.clusterRoles=[]'`. A script that used another right of `view` can be given a role of your own in `checks.clusterRoles`. The README says what a check script may print.
- **Platform checks read pods' logs only in the namespaces you name.** New value `checks.podLogNamespaces`; left out, it is the namespaces of `checks.platformNamespaces` (the release namespace by default), before it was every namespace. **Before you upgrade:** if checks of platform incidents read logs of programs in other namespaces, name those namespaces. After the update, a check that people wrote themselves and that reads logs in any other namespace says "unknown" instead of giving a result, and the reason says so. Once that namespace is in `checks.podLogNamespaces`, the check runs again by itself, also if it had stopped. Checks of tenant incidents are unchanged. A namespace named here that does not exist refuses the upgrade; one that only comes from `checks.platformNamespaces` is left out and reported.
- **What a check prints is no longer stored.** `status.lastChecks.*.output`, the `ChecksUnknown` message and the automatic request for a new analysis hold the script's name, the exit code and a reason in the controller's own words, nothing the script printed. Run the script to see its output. Text that earlier versions stored is removed when the controller first reads each incident after the update, closed incidents included; this cannot be undone. An incident paused with `krateo.io/paused` keeps it until the pause is taken away, unless it is closed. A reason the controller itself had given ("the check was stopped at its 1m0s deadline") stays. What a person wrote is not touched, with one exception: a text in `status.reanalysis` that begins with the controller's own sentence ("verify exited 2 on its first run, so it can never give a verdict (0 or 1): ...") loses what follows that sentence, also where the cause is `Person`, because alert-provider before 0.2.87 recorded the controller's requests that way. This concerns the incident objects only, not copies kept elsewhere, such as backups.
- **The automatic request for a new analysis begins with the script and its exit code,** `verify: exit 2: ...`, the form alert-provider reads. Where the controller ended the run itself, a fixed code says why: `verify: exit 70 (reason: pod-logs-not-allowed): ...`. `docs/api.md` lists the codes; alert-provider passes them on from 0.2.124. **Update alert-provider to 0.2.124 or later first.**
- **Dependencies are updated.** The Go toolchain, golang.org/x/net and the kubectl in the check image (now pinned by checksum).
- **The pod-security labels on the chart's two namespaces can be left to the platform.** `apply.recordsNamespacePodSecurity` and `checks.namespacePodSecurity` (default `restricted`, as before) set the `pod-security.kubernetes.io/enforce` label of the records namespace and of the checks namespace; empty writes no pod-security label. Where the platform labels every namespace itself (a vCluster with `policies.podSecurityStandard`), two writers of one label undo each other and the release is upgraded again and again; with both settings empty that stops. The records namespace also gets a ResourceQuota `pods: 0`, so no pod can run there whichever label is in force. Check pods are built to meet `restricted` whatever their namespace's label says. See `docs/configuration.md`.
- **The checks' network rule no longer renders an empty list, so the release isn't upgraded again without a change.** Where there is nothing to allow (`apiServerEgress: cilium` or `external`, or no apiserver address found), the `<name>-checks` NetworkPolicy used to render `egress: []`. The API server drops an empty list when it saves the object, so the stored policy never matched the rendered one and every reconcile upgraded the release again (a new Helm revision and a new generation of the policy about once a minute). The `egress` key is now left out in that case; `policyTypes` still names Egress, so nothing is allowed, exactly as before.
- **A check that got no answer from the cluster is reported as unknown.** Check pods now run their script through a wrapper with a `kubectl` that notes every call the cluster did not answer (a connection error, `Forbidden`, a server error, an unserved kind, a missing login, anything unrecognised); the run then ends with exit 70, which the controller reads as unknown, whatever the script returned. Scripts that handle failures with `|| exit 2` behave as before (unknown). A script that ends with 0 or 1 without asking the cluster anything is unknown too ("the check asked the cluster nothing"). The check image and the chart are unchanged. See `docs/configuration.md`.

### Before you upgrade

- **List alert-provider's account in `closedReason.writers`, even if nobody uses the self-closing.** Without it every close is recorded
  `user`, `analysis-failed` included. An open incident that still carries the closed-reason annotation (written before the rule that the
  annotation exists only with the close) cannot be closed by anybody until a writer removes it. Restoring a backup with closed, annotated
  incidents needs the restoring account listed for that time.
- **The first switch-on no longer records a writer's close as `user`.** When `closedReason.writers` goes from empty to set, the old pod has
  no fingerprints while the new policy is already live. The guard now reads the policy anyway: found, the annotated close is held; none at
  all, `user` at once. The mirror is held too: fingerprints configured but the policy or binding missing (the new pod up before the policy).
  The hold is five minutes from the first sight of the incident; the incident is requeued for the end of the window
  (the poll-interval hook), so it is looked at then and not a poll later. A restart starts the window again. After it the close is recorded `user`. A comment in values.yaml and in `closedBy` that had gone out of date is corrected.

- **The closed-reason annotation has writers, and without them it is no longer believed.** `observability.krateo.io/closed-reason`
  (what makes `status.resolution.by` `analysis-failed` or `alert-recovered`) can be added, changed or removed only by the users
  in the new value `closedReason.writers`, through a ValidatingAdmissionPolicy and binding the chart renders
  (`<release>-closed-reason`, `failurePolicy: Fail`). The controller believes the annotation only with writers configured and the
  live policy and binding unedited; before, it believed it on the field managers alone, which any client can name.
  **The default is an empty list: no policy is installed, nothing is blocked (the writer's close, `spec.closed` with the annotation
  in one patch, still goes through), and every close is recorded as `user`, `analysis-failed` included.** Set
  `closedReason.writers` to keep `analysis-failed` and to get `alert-recovered`: list the writer's user name, for a service
  account `system:serviceaccount:<namespace>:<name>`. The controller's ClusterRole may read the new policy by name.

- **The closed-reason annotation exists only together with the close.** The policy lets a configured writer add or change it only in the
  request that turns `spec.closed` from false to true, never on its own and never after the close; a close of an incident that already
  carries it is refused (a writer removes it first). Reopening needs no rule, the CRD refuses to turn `spec.closed` off. So annotation plus `spec.closed` always means a writer closed it, whatever field manager anyone used: the
  controller still reads managedFields, but a person who closes with the writer's manager name could be recorded as the writer's only
  where the annotation was already there on its own, and the policy now forbids that state. alert-provider closes (recovered, failed
  analysis, superseded) with one patch that sets both, so nothing changes for it. An incident that holds the annotation without a close
  from before this version must have it removed by a writer before it can be closed.
- **The closed-reason policy also refuses a Critical incident's `alert-recovered` close, for the writers too.** With
  `closedReason.writers` set, the policy refuses to set the annotation to `alert-recovered`, or to turn on `spec.closed` while it is
  there, unless `status.severity` and the label `observability.krateo.io/severity` are both High, Medium or Low. Critical, an
  unknown value and a missing one count as Critical, so an incident without a severity is left to a person. `analysis-failed` and
  a person's close are not affected. The rule is in the policy as well as in the writer, so a writer with a fault cannot close a
  Critical incident that way. The policy changes, so the controller of this version needs this chart's fingerprints: upgrade the
  chart and the image together.
- **A closed-reason policy that cannot be read is retried, not counted as "no".** A time-out or a restarting API server while the
  controller read the policy made it record the close as `user`, and `Closed` is final. The read now fails the reconcile, which is
  retried; only a policy that does not exist, does not deny or was edited means "not believed". While the live policy differs from
  the fingerprints of the controller's own chart (an upgrade that changes the writers, with the old pod still running), an annotated
  close is held for up to five minutes before it is recorded as `user`. An incident closed without the annotation is not affected.
- `status.resolution.by` has a new value, `alert-recovered`. alert-provider closes an incident without an analysis whose Alert has been OK
  for a while with `spec.closed` and the annotation `observability.krateo.io/closed-reason: alert-recovered`; the controller records it
  under the same rule as `analysis-failed`. Any other `spec.closed` stays `user`. Upgrade the CRD chart (incident-provider-crds) before the
  controller: the old enum rejects the new value.
- The chart renders on clusters whose apiserver EndpointSlice is not named `kubernetes`. Where the control plane writes an
  Endpoints object, the slice is a mirrored one named `kubernetes-<random>`; the chart looked it up by name and refused to render
  with "lists no apiserver address right now". It now takes every slice with the label `kubernetes.io/service-name=kubernetes`.
- `checks.networkPolicy.apiServerEgress` (`address`, the default and unchanged, `port` or `external`) says how the check
  NetworkPolicy names the apiserver, for networks where an ipBlock does not select it (a Cilium cluster). `port` needs the new
  `checks.networkPolicy.apiServerPorts` and is wider than an address; `external` leaves the apiserver to a policy applied outside
  the chart. See "What the check pods can do" in docs/configuration.md. Nothing changes for an installation that sets neither.
- `checks.networkPolicy.apiServerEgress: cilium` is a fourth way to name the apiserver, for a Cilium cluster. The NetworkPolicy keeps no
  egress, and the chart renders a `CiliumNetworkPolicy` beside it that allows egress to the entity `kube-apiserver`, on
  `checks.networkPolicy.apiServerPorts` only, and nothing else; it was applied by hand until now. The entity names a machine, not a
  port, so a rule without ports would open every port of the apiserver's machine (the kubelet's 10250, etcd, SSH): the chart
  refuses `cilium` without `apiServerPorts`, which has no default (the port the apiserver itself listens on, often 6443, not the
  Service's 443). The render does not depend on the cluster serving the kind; where it does not, the install fails on that object. Nothing changes for an
  installation that does not set it.
- Third-party images are at their latest stable release, each pinned by version and digest: the Go builder (golang 1.27.5, Debian trixie), the distroless runtime base (static, Debian 13), the check image's alpine (3.25.1) and the end-to-end kind node (Kubernetes 1.37.0).
- Tenant runs now also fail closed on drift: the controller compares the live admission policy and binding with the
  fingerprints the chart rendered (`INCIDENT_PROVIDER_TENANT_POLICY_HASH`, `..._BINDING_HASH`) and refuses tenant
  runs with `ScriptsRefused` reason `AdmissionPolicyDrifted` when they differ. Editing the policy by hand now stops
  tenant checks until `helm upgrade` puts it back.
- `apply.recordsNamespace` may not be the release namespace, the checks namespace, a platform namespace or match
  `checks.tenant.namespacePatterns` (new, default empty): the chart does not render and the controller does not start.
- The end-to-end test runs on Kubernetes 1.36 (kind 0.32), where MutatingAdmissionPolicy is GA, and covers the apply
  output path with a real client certificate.

- Tenant incidents' checks are confined to their own namespace by credentials. An incident outside
  `checks.platformNamespaces` runs only `spec.confinedHowToFix`, as a per-namespace service account bound by
  RoleBinding to a namespaced read role (no Secrets). Legacy scripts in a tenant incident are refused
  (condition `ScriptsRefused`). New values: `checks.platformNamespaces`, `checks.tenant.subjectGroupPrefix`,
  `checks.tenant.identityGrace`. The chart needs Kubernetes 1.30 (ValidatingAdmissionPolicy).
- A tenant incident's legacy `applyAction` is refused like legacy scripts. Tenant checks run only while the
  admission policy and its binding exist (live read; condition reason `AdmissionPolicyMissing`). A changed
  `checks.tenant.subjectGroupPrefix` is rolled into existing RoleBindings by the sweeper. A run that spans a
  swept or recreated identity is dropped and retried, not recorded.
- The output of a tenant IncidentApply moves to a ConfigMap in the release namespace (`status.outputRef`).
- The docs no longer present a text filter on scripts as the confinement.

### Upgrade and rollback

- **Upgrading changes behaviour for existing incidents.** Every incident in a namespace that is not
  in `checks.platformNamespaces` (by default, every namespace but the release namespace) becomes a
  tenant incident. It is refused (condition `ScriptsRefused`) and runs nothing until its scripts are in
  `spec.confinedHowToFix`. Incidents in the release namespace are unchanged.
- **Rolling back reopens the leak.** An older controller does not read `spec.confinedHowToFix`, and
  runs scripts in the legacy `status.howToFix` fields of tenant incidents under the platform identity
  again. It also leaves the per-namespace ServiceAccounts (in the checks namespace) and RoleBindings
  `incident-check` (in tenant namespaces) behind. Clean them up with
  `kubectl delete rolebinding,serviceaccount -A -l observability.krateo.io/check-identity=tenant`.
- New values: `apply.recordsNamespace` (default `krateo-incident-records`) and
  `apply.createRecordsNamespace`. The chart no longer needs ConfigMap rights in the release namespace.
