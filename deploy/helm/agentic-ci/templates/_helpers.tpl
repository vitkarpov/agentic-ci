{{/* Release name, or release-chart if the release name doesn't contain it. */}}
{{- define "agentic-ci.fullname" -}}
{{- if contains .Chart.Name .Release.Name -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-%s" .Release.Name .Chart.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}

{{- define "agentic-ci.controlPlane" -}}{{ include "agentic-ci.fullname" . }}-control-plane{{- end -}}
{{- define "agentic-ci.worker" -}}{{ include "agentic-ci.fullname" . }}-worker{{- end -}}
{{- define "agentic-ci.postgres" -}}{{ include "agentic-ci.fullname" . }}-postgres{{- end -}}
{{- define "agentic-ci.secret" -}}
{{- .Values.secrets.existingSecret | default (include "agentic-ci.fullname" .) -}}
{{- end -}}

{{/* The username of the control plane's service account, as admission sees it. */}}
{{- define "agentic-ci.controlPlaneUser" -}}
system:serviceaccount:{{ .Release.Namespace }}:{{ include "agentic-ci.controlPlane" . }}
{{- end -}}

{{- define "agentic-ci.labels" -}}
app.kubernetes.io/part-of: agentic-ci
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ .Chart.Name }}-{{ .Chart.Version }}
{{- end -}}

{{/* (dict "image" .Values.x.image "default" "tag"): repo@digest or repo:tag. */}}
{{- define "agentic-ci.image" -}}
{{- if .image.digest -}}
{{ .image.repository }}@{{ .image.digest }}
{{- else -}}
{{ .image.repository }}:{{ .image.tag | default .default }}
{{- end -}}
{{- end -}}

{{/*
(dict "ctx" $ "secret" name "key" key "value" value): value if set, else
what the Secret in the cluster already has, else a new random one. Without
the lookup every upgrade would generate new values: a new webhook secret
that GitHub doesn't know, a run token key that invalidates the tokens of
running Jobs, a Postgres password the existing database doesn't accept.
helm template and helm lint have no cluster: always random there.
*/}}
{{- define "agentic-ci.keep" -}}
{{- $existing := lookup "v1" "Secret" .ctx.Release.Namespace .secret -}}
{{- if .value -}}
{{ .value }}
{{- else if and $existing $existing.data (hasKey $existing.data .key) -}}
{{ index $existing.data .key | b64dec }}
{{- else -}}
{{ randAlphaNum 32 }}
{{- end -}}
{{- end -}}

{{/* What Pod Security "restricted" asks of a container, plus a read-only root. */}}
{{- define "agentic-ci.containerSecurity" -}}
allowPrivilegeEscalation: false
readOnlyRootFilesystem: true
capabilities:
  drop: [ALL]
{{- end -}}
