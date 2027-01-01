# incident-provider

Krateo incident provider: the `Incident` custom resource
(`incidents.observability.krateo.io`) and the controller, built on
[provider-runtime](https://github.com/krateo-platformops/provider-runtime),
that runs each incident's checks and moves it through its lifecycle.

Formerly incident-controller; renamed on 2026-11-01 (see [log](docs/log.md)).

## What is this

An Incident is one occurrence of an Alert's problem. alert-provider opens it
and writes the root-cause analysis with bash scripts (precondition, apply,
verify, rollback); this controller runs precondition and verify in a read-only
sandbox and moves the incident from `Open` through `Verifying` to `Resolved`;
a human runs apply (and rollback to undo it) and can close the incident at any
time. A human can also ask the controller to run apply for them with an
`IncidentApply`: the script then runs with that user's own Kubernetes rights.

This repo holds the API (Go types, the generated CRD and its chart), the
controller, its chart, and the check pod image.

## Install

Two charts, versioned from the git tag at release and published to
`oci://ghcr.io/krateo-platformops/charts`: `incident-provider-crds` (the
CRDs and the admission policy that stamps who created an IncidentApply, which
needs Kubernetes 1.36) and `incident-provider` (the controller). Install the CRD chart first:

```sh
helm install incident-provider-crds oci://ghcr.io/krateo-platformops/charts/incident-provider-crds --version <tag>
helm install incident-provider oci://ghcr.io/krateo-platformops/charts/incident-provider --version <tag> -n krateo-system
```

`helm.sh/resource-policy: keep` leaves both CRDs, both user ClusterRoles, and
the admission policy `incidentapply-requested-by` and its binding in place when
the chart is uninstalled, whether by helm directly or by Krateo deleting the
composition. Deleting a CRD deletes every Incident or IncidentApply, and
deleting a role leaves the bindings made to it dangling. A recreated policy or
binding is newer than every IncidentApply already in the cluster, and the
controller refuses each of those, since nothing vouched for its
`spec.requestedBy`. Delete them by hand to remove them.

## Configure

The CRD chart has no values. The controller's flags, chart values, and the
check pods' RBAC and network policy: [configuration](docs/configuration.md).

## What a check script may print

Names, counts, states and times. What a check prints is not stored in the
Incident, but it is in the check pod's log while the pod exists, and a log
collector may copy it. A check may read pods' logs in the namespaces of
`checks.podLogNamespaces` (the platform's own by default), and a log can hold
personal data or a password: a script counts or matches lines
(`grep -c`, `grep -q`) and never prints them. More in
[configuration](docs/configuration.md#what-the-check-pods-can-do).

## Examples

- [`examples/incident`](examples/incident/README.md): an Incident its verify
  script resolved.
- [`examples/incidentapply`](examples/incidentapply/README.md): one Run apply
  click, run as the user who made it.

## Docs

- [overview](docs/overview.md): the lifecycle, who writes what, the
  provider-runtime mapping.
- [api](docs/api.md): the CRD field by field and the rules the apiserver
  enforces.
- [configuration](docs/configuration.md): flags, chart values, what the check
  pods and the controller may do.

## Develop & release

```sh
make generate        # deepcopy + the CRD, from apis/ into helm/incident-provider-crds/templates
make check-generate  # fail if the committed generated files are stale
make build lint test
make lint-charts     # helm lint and render both charts
make check           # all of the above, as CI runs it
make image image-check
```

Chart versions are the `CHART_VERSION` placeholder, which the release
substitutes with the git tag.
