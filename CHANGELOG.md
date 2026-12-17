# Changelog

## Unreleased

- Tenant incidents' checks are confined to their own namespace by credentials. An incident outside
  `checks.platformNamespaces` runs only `spec.confinedHowToFix`, as a per-namespace service account bound by
  RoleBinding to a namespaced read role (no Secrets). Legacy scripts in a tenant incident are refused
  (condition `ScriptsRefused`). New values: `checks.platformNamespaces`, `checks.tenant.subjectGroupPrefix`,
  `checks.tenant.identityGrace`. The chart needs Kubernetes 1.30 (ValidatingAdmissionPolicy).
- The output of a tenant IncidentApply moves to a ConfigMap in the release namespace (`status.outputRef`).
- The docs no longer present a text filter on scripts as the confinement.
