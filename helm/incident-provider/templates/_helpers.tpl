{{/*
Expand the name of the chart.
*/}}
{{- define "incident-provider.name" -}}
{{- .Chart.Name | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels
*/}}
{{- define "incident-provider.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
app.kubernetes.io/name: {{ include "incident-provider.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Selector labels
*/}}
{{- define "incident-provider.selectorLabels" -}}
app.kubernetes.io/name: {{ include "incident-provider.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
Service account name
*/}}
{{- define "incident-provider.credentialsNamespace" -}}
{{- default .Release.Namespace .Values.apply.credentialsNamespace }}
{{- end }}

{{- define "incident-provider.serviceAccountName" -}}
{{- default "incident-provider" .Values.serviceAccount.name }}
{{- end }}

{{/*
The check pod spec template the controller loads. The controller adds the script, the command
and the sandbox settings.
*/}}
{{- define "incident-provider.checkPod" -}}
serviceAccountName: {{ .Values.checks.serviceAccount }}
terminationGracePeriodSeconds: 5
securityContext:
  {{- toYaml .Values.checks.podSecurityContext | nindent 2 }}
{{- with .Values.checks.imagePullSecrets }}
imagePullSecrets:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with .Values.checks.nodeSelector }}
nodeSelector:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with .Values.checks.tolerations }}
tolerations:
  {{- toYaml . | nindent 2 }}
{{- end }}
containers:
  - name: check
    image: "{{ .Values.checks.image.repository }}:{{ .Values.checks.image.tag | default .Chart.AppVersion }}"
    imagePullPolicy: {{ .Values.checks.image.pullPolicy }}
    resources:
      {{- toYaml .Values.checks.resources | nindent 6 }}
{{- end }}

{{/*
Fail early on a cluster without ValidatingAdmissionPolicy (GA in 1.30). It confines what the
controller may write to RoleBindings; without it the chart would give the controller the right to
bind the tenant check role anywhere to anyone, so it is not rendered without it.
*/}}
{{- define "incident-provider.requireAdmissionPolicy" -}}
{{- if semverCompare "<1.30.0-0" .Capabilities.KubeVersion.Version }}
{{- fail (printf "incident-provider needs ValidatingAdmissionPolicy (Kubernetes 1.30 or later) to confine the RoleBindings its controller writes for tenant checks; this cluster is %s. Upgrade the cluster; there is no setting that skips the policy." .Capabilities.KubeVersion.Version) }}
{{- end }}
{{- end }}

{{/*
The namespaces whose incidents run under the platform check identity. Default: the release
namespace, which is where alert-provider runs. Invariant: this list holds nothing but
alert-provider's home namespace until alert-provider has the same list.
*/}}
{{- define "incident-provider.platformNamespaces" -}}
{{- $l := .Values.checks.platformNamespaces | default (list .Release.Namespace) }}
{{- join "," $l }}
{{- end }}

{{/*
Where the platform check service account may read pods' logs, as JSON {"bind": [...], "missing": [...]}.
checks.podLogNamespaces as written, or the platform namespaces when it is left out. A RoleBinding needs its namespace:
one that was named and does not exist refuses the render, before anything changes; one that only came from the default is
left out and reported, because nobody asked for its logs. The checks namespace counts as there when this chart creates it. A render without a cluster (the namespace kube-system is not
found) cannot tell, and binds all.
*/}}
{{- define "incident-provider.podLogNamespaces" -}}
{{- $named := kindIs "slice" .Values.checks.podLogNamespaces }}
{{- $want := ternary .Values.checks.podLogNamespaces (splitList "," (include "incident-provider.platformNamespaces" .)) $named | uniq }}
{{- $cluster := lookup "v1" "Namespace" "" "kube-system" }}
{{- $bind := list }}{{- $missing := list }}
{{- range $want }}
{{- $ns := dict }}{{- if $cluster }}{{- $ns = lookup "v1" "Namespace" "" . }}{{- end }}
{{- $own := and $.Values.checks.createNamespace (eq . $.Values.checks.namespace) }}
{{- if or (not $cluster) (eq . $.Release.Namespace) $own (and $ns (not $ns.metadata.deletionTimestamp)) }}
{{- $bind = append $bind . }}
{{- else if $named }}
{{- fail (printf "checks.podLogNamespaces names %s, and there is no such namespace (or it is being deleted). Create it first, or take it out of the list." .) }}
{{- else }}
{{- $missing = append $missing . }}
{{- end }}
{{- end }}
{{- dict "bind" $bind "missing" $missing | toJson -}}
{{- end }}

{{/*
The checks run in a namespace that holds nothing but them. Only the release namespace can be told apart when the chart renders.
*/}}
{{- define "incident-provider.requireChecksNamespace" -}}
{{- if eq .Values.checks.namespace .Release.Namespace }}
{{- fail "checks.namespace is the release namespace: give the checks a namespace of their own, which holds nothing else. Leave checks.namespace out (krateo-incident-checks) or name another one." }}
{{- end }}
{{- end }}

{{- define "incident-provider.checkReaderRole" -}}
{{- printf "%s-check-reader" (include "incident-provider.name" .) }}
{{- end }}

{{- define "incident-provider.tenantReaderRole" -}}
{{- printf "%s-check-reader-ns" (include "incident-provider.name" .) }}
{{- end }}

{{/*
The spec of the policy that confines the controller's RoleBinding writes, as JSON. Every field that
decides what the policy lets through is set here, explicitly (scope, matchPolicy and the rest), so
that the live object, which the API server defaults, can be fingerprinted field by field
(internal/controllers/incident/policyfingerprint.go computes the same JSON from the live object).
*/}}
{{- define "incident-provider.tenantPolicySpec" -}}
{{- $controller := printf "system:serviceaccount:%s:%s" .Release.Namespace (include "incident-provider.serviceAccountName" .) }}
{{- $platform := splitList "," (include "incident-provider.platformNamespaces" .) }}
{{- $prefix := .Values.checks.tenant.subjectGroupPrefix }}
{{- $saExpr := printf "object.subjects[0].kind == 'ServiceAccount' && has(object.subjects[0].namespace) && object.subjects[0].namespace == '%s' && object.subjects[0].name == variables.saName" .Values.checks.namespace }}
{{- $groupExpr := "" }}
{{- if ne $prefix "" }}
{{- $groupExpr = printf " && object.subjects[1].kind == 'Group' && object.subjects[1].apiGroup == 'rbac.authorization.k8s.io' && object.subjects[1].name == '%s' + object.metadata.namespace" $prefix }}
{{- end }}
{{- $subjects := printf "request.operation == 'DELETE' || (has(object.subjects) && object.subjects.size() == %d && %s%s)" (ternary 1 2 (eq $prefix "") | int) $saExpr $groupExpr }}
{{- $spec := dict
  "failurePolicy" "Fail"
  "matchPolicy" "Equivalent"
  "resourceRules" (list (dict "apiGroups" (list "rbac.authorization.k8s.io") "apiVersions" (list "*") "operations" (list "CREATE" "UPDATE" "DELETE") "resources" (list "rolebindings") "scope" "*"))
  "matchConditions" (list (dict "name" "written-by-the-incident-controller" "expression" (printf "request.userInfo.username == %s" ($controller | quote))))
  "variables" (list
    (dict "name" "rb" "expression" "request.operation == 'DELETE' ? oldObject : object")
    (dict "name" "saName" "expression" "'incident-check-ns-' + variables.rb.metadata.namespace"))
  "validations" (list
    (dict "expression" "variables.rb.metadata.name == 'incident-check'" "message" "the incident controller writes only the RoleBinding incident-check")
    (dict "expression" (printf "!(variables.rb.metadata.namespace in %s)" ($platform | toJson)) "message" "the incident controller binds no check role in a platform namespace")
    (dict "expression" (printf "variables.rb.roleRef.apiGroup == 'rbac.authorization.k8s.io' && variables.rb.roleRef.kind == 'ClusterRole' && variables.rb.roleRef.name == %s" (include "incident-provider.tenantReaderRole" . | quote)) "message" "the RoleBinding must name the tenant check ClusterRole, and no other")
    (dict "expression" $subjects "message" (printf "the subjects must be exactly the namespace's check service account%s" (ternary "" (printf " and the group %s<namespace>" $prefix) (eq $prefix ""))))) }}
{{- $spec | toJson -}}
{{- end }}

{{- define "incident-provider.tenantBindingSpec" -}}
{{- dict "policyName" (printf "%s-tenant-bindings" (include "incident-provider.name" .)) "validationActions" (list "Deny") | toJson -}}
{{- end }}

{{/* The fingerprints the controller compares the live policy and binding with. */}}
{{- define "incident-provider.tenantPolicyHash" -}}
{{- include "incident-provider.tenantPolicySpec" . | sha256sum -}}
{{- end }}
{{- define "incident-provider.tenantBindingHash" -}}
{{- include "incident-provider.tenantBindingSpec" . | sha256sum -}}
{{- end }}

{{- define "incident-provider.readRolesPolicyName" -}}
{{- printf "%s-read-roles" (include "incident-provider.name" .) -}}
{{- end }}

{{/*
The policy on the closed-reason annotation. The controller records resolution.by analysis-failed or
alert-recovered when spec.closed comes with observability.krateo.io/closed-reason, and an annotation
carries no identity, so this policy lets only the users in closedReason.writers add, change or remove
it, on create, update, patch and every subresource. The policy is rendered only with a non-empty list: without
writers nothing is blocked and the controller believes no annotation.
The annotation exists only together with the close: it may be added or changed only in the request that turns
spec.closed from false to true, so annotation plus closed always means a configured writer closed the incident,
whatever field manager anyone used (a field manager is a name a client chooses). A close of an incident that already
carries the annotation from before is refused (a writer removes it first). Reopening needs no rule: the CRD refuses to
turn spec.closed off.
It also refuses, for the writers too, a close with the value alert-recovered (the annotation set to it, or
spec.closed turned on while it is there) unless status.severity and the label observability.krateo.io/severity
are both High, Medium or Low: a Critical incident, one with an unknown severity and one with none are never
closed because their alert recovered; a person closes them. The rule is here and not only in the writer, so a
writer with a fault, or a stolen writer credential, cannot close a Critical incident that way.
The controller trusts the annotation only while the live policy and binding match the fingerprints
below (internal/controllers/incident/closedreason.go) and the list is not empty.
Same rule as the tenant policy: the spec is built once, hashed here, and compared by the controller.
*/}}
{{- define "incident-provider.closedReasonPolicyName" -}}
{{- printf "%s-closed-reason" (include "incident-provider.name" .) -}}
{{- end }}

{{- define "incident-provider.closedReasonPolicySpec" -}}
{{- $key := "observability.krateo.io/closed-reason" }}
{{- $sevKey := "observability.krateo.io/severity" }}
{{- $writers := (.Values.closedReason.writers | default list) }}
{{- $spec := dict
  "failurePolicy" "Fail"
  "matchPolicy" "Equivalent"
  "resourceRules" (list (dict "apiGroups" (list "observability.krateo.io") "apiVersions" (list "*") "operations" (list "CREATE" "UPDATE") "resources" (list "incidents" "incidents/*") "scope" "*"))
  "matchConditions" (list)
  "variables" (list
    (dict "name" "newHas" "expression" (printf "has(object.metadata.annotations) && %s in object.metadata.annotations" ($key | quote)))
    (dict "name" "oldHas" "expression" (printf "request.operation == 'UPDATE' && oldObject != null && has(oldObject.metadata.annotations) && %s in oldObject.metadata.annotations" ($key | quote)))
    (dict "name" "changed" "expression" (printf "variables.newHas != variables.oldHas || (variables.newHas && object.metadata.annotations[%s] != oldObject.metadata.annotations[%s])" ($key | quote) ($key | quote)))
    (dict "name" "sevStatus" "expression" "has(object.status) && has(object.status.severity) ? string(object.status.severity) : ''")
    (dict "name" "sevLabel" "expression" (printf "has(object.metadata.labels) && %s in object.metadata.labels ? string(object.metadata.labels[%s]) : ''" ($sevKey | quote) ($sevKey | quote)))
    (dict "name" "sevKnownBelowCritical" "expression" "variables.sevStatus in ['High', 'Medium', 'Low'] && variables.sevLabel in ['High', 'Medium', 'Low']")
    (dict "name" "oldClosed" "expression" "request.operation == 'UPDATE' && oldObject != null && has(oldObject.spec) && has(oldObject.spec.closed) && oldObject.spec.closed")
    (dict "name" "recovering" "expression" (printf "variables.newHas && object.metadata.annotations[%s] == 'alert-recovered' && (variables.changed || (has(object.spec) && has(object.spec.closed) && object.spec.closed && !variables.oldClosed))" ($key | quote)))
    (dict "name" "newClosed" "expression" "has(object.spec) && has(object.spec.closed) && object.spec.closed")
    (dict "name" "closing" "expression" "variables.newClosed && !variables.oldClosed"))
  "validations" (list
    (dict "expression" (printf "!variables.changed || request.userInfo.username in %s" ($writers | toJson)) "message" "the annotation observability.krateo.io/closed-reason may be added, changed or removed only by the users in closedReason.writers")
    (dict "expression" "!variables.newHas || !variables.changed || variables.closing" "message" "the annotation observability.krateo.io/closed-reason may be added or changed only in the request that closes the incident (spec.closed from false to true), never on its own and never after the close")
    (dict "expression" "!(variables.closing && variables.newHas && !variables.changed)" "message" "this incident already carries the annotation observability.krateo.io/closed-reason from before, so it cannot be closed with it: a user of closedReason.writers removes the annotation first")
    (dict "expression" "!variables.recovering || variables.sevKnownBelowCritical" "message" "an incident is never closed by alert-recovered unless its status.severity and its label observability.krateo.io/severity are both High, Medium or Low: Critical, an unknown value or none leaves the close to a person")) }}
{{- $spec | toJson -}}
{{- end }}

{{- define "incident-provider.closedReasonBindingSpec" -}}
{{- dict "policyName" (include "incident-provider.closedReasonPolicyName" .) "validationActions" (list "Deny") | toJson -}}
{{- end }}

{{- define "incident-provider.closedReasonPolicyHash" -}}
{{- include "incident-provider.closedReasonPolicySpec" . | sha256sum -}}
{{- end }}
{{- define "incident-provider.closedReasonBindingHash" -}}
{{- include "incident-provider.closedReasonBindingSpec" . | sha256sum -}}
{{- end }}

{{/*
The records namespace holds the output of tenant applies. It must be one tenants cannot reach: not the
release namespace, not the checks namespace, not a platform namespace, and matching none of
checks.tenant.namespacePatterns. The controller refuses to start on the same grounds.
*/}}
{{- define "incident-provider.requireRecordsNamespace" -}}
{{- $r := .Values.apply.recordsNamespace }}
{{- if eq $r .Release.Namespace }}{{ fail (printf "apply.recordsNamespace %q is the release namespace: the output of tenant applies needs a namespace of its own" $r) }}{{ end }}
{{- if eq $r .Values.checks.namespace }}{{ fail (printf "apply.recordsNamespace %q is the checks namespace, where tenant check pods run" $r) }}{{ end }}
{{- if has $r (splitList "," (include "incident-provider.platformNamespaces" .)) }}{{ fail (printf "apply.recordsNamespace %q is a platform namespace" $r) }}{{ end }}
{{- range (.Values.checks.tenant.namespacePatterns | default list) }}
{{- if regexMatch . $r }}{{ fail (printf "apply.recordsNamespace %q matches the tenant namespace pattern %q (checks.tenant.namespacePatterns)" $r .) }}{{ end }}
{{- end }}
{{- end }}
