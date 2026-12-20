{{/* Labels of every object of the release. */}}
{{- define "kap.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
app.kubernetes.io/name: kap
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/part-of: kube-agent-platform
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/* Selector labels of a component: (dict "root" $ "component" "server"). */}}
{{- define "kap.selectorLabels" -}}
app.kubernetes.io/name: kap
app.kubernetes.io/instance: {{ .root.Release.Name }}
app.kubernetes.io/component: {{ .component }}
{{- end }}

{{/* Labels of a component's objects. */}}
{{- define "kap.componentLabels" -}}
{{ include "kap.labels" .root }}
app.kubernetes.io/component: {{ .component }}
{{- end }}

{{/* Reference of a platform image: (dict "root" $ "image" .Values.server.image). */}}
{{- define "kap.image" -}}
{{- $registry := .root.Values.image.registry -}}
{{- $repository := .image.repository -}}
{{- if $registry }}{{ $repository = printf "%s/%s" (trimSuffix "/" $registry) $repository }}{{ end -}}
{{- if .image.digest -}}
{{ printf "%s@%s" $repository .image.digest }}
{{- else -}}
{{ printf "%s:%s" $repository (.image.tag | default .root.Values.image.tag | default .root.Chart.AppVersion) }}
{{- end -}}
{{- end }}

{{/* Pod settings shared by the platform's Deployments. */}}
{{- define "kap.podSettings" -}}
{{- with .root.Values.imagePullSecrets }}
imagePullSecrets:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with .values.nodeSelector }}
nodeSelector:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with .values.tolerations }}
tolerations:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with .values.affinity }}
affinity:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with .values.priorityClassName }}
priorityClassName: {{ . }}
{{- end }}
{{- end }}

{{/* Security context of the platform's containers. */}}
{{- define "kap.containerSecurityContext" -}}
allowPrivilegeEscalation: false
readOnlyRootFilesystem: true
capabilities:
  drop: ["ALL"]
{{- end }}

{{/*
Renders the documents of a file of the chart, such as generated RBAC roles,
with the release's labels. Namespaced objects move to the release namespace.
Arguments: (list $ "files/rbac/controller-role.yaml").
*/}}
{{- define "kap.renderFile" -}}
{{- $root := index . 0 -}}
{{- $path := index . 1 -}}
{{- range $doc := regexSplit "(?m)^---[ \t]*$" ($root.Files.Get $path) -1 }}
{{- $obj := fromYaml $doc }}
{{- if hasKey $obj "Error" }}
{{- fail (printf "%s: %s" $path $obj.Error) }}
{{- end }}
{{- if $obj.kind }}
{{- $meta := $obj.metadata }}
{{- $_ := set $meta "labels" (merge (dict) (include "kap.labels" $root | fromYaml) ($meta.labels | default dict)) }}
{{- if has $obj.kind (list "Role" "RoleBinding" "PrometheusRule" "ConfigMap") }}
{{- $_ := set $meta "namespace" $root.Release.Namespace }}
{{- end }}
---
{{ toYaml $obj }}
{{- end }}
{{- end }}
{{- end }}

{{/* Name of the Secret with the database connection string, if any. */}}
{{- define "kap.databaseSecret" -}}
{{- if .Values.postgres.enabled -}}
kap-database
{{- else -}}
{{ .Values.server.database.existingSecret }}
{{- end -}}
{{- end }}

{{/* Namespaces that the admission webhooks skip. */}}
{{- define "kap.excludedNamespaces" -}}
{{- toJson (uniq (concat (list "kube-system" .Release.Namespace) .Values.webhooks.excludedNamespaces)) -}}
{{- end }}
