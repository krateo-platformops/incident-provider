# Changelog

## Unreleased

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
