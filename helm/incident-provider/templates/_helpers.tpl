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

{{- define "incident-provider.checkReaderRole" -}}
{{- printf "%s-check-reader" (include "incident-provider.name" .) }}
{{- end }}

{{- define "incident-provider.tenantReaderRole" -}}
{{- printf "%s-check-reader-ns" (include "incident-provider.name" .) }}
{{- end }}
