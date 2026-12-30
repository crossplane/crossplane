{{/* vim: set filetype=mustache: */}}
{{/*
Expand the name of the chart.
*/}}
{{- define "crossplane.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{/*
Create chart name and version as used by the chart label.
*/}}
{{- define "crossplane.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{/*
Find the value of a --namespace or -n flag in a list of command-line arguments.
Empty if the flag isn't set.
*/}}
{{- define "crossplane.namespaceArg" -}}
{{- $namespace := "" -}}
{{- $nextIsNamespace := false -}}
{{- range $value := . -}}
{{- $arg := toString $value -}}
{{- if $nextIsNamespace -}}
{{- $namespace = $arg -}}
{{- $nextIsNamespace = false -}}
{{- else if or (eq $arg "--namespace") (eq $arg "-n") -}}
{{- $nextIsNamespace = true -}}
{{- else if hasPrefix "--namespace=" $arg -}}
{{- $namespace = trimPrefix "--namespace=" $arg -}}
{{- else if hasPrefix "-n=" $arg -}}
{{- $namespace = trimPrefix "-n=" $arg -}}
{{- else if hasPrefix "-n" $arg -}}
{{- $namespace = trimPrefix "-n" $arg -}}
{{- end -}}
{{- end -}}
{{- $namespace -}}
{{- end -}}

{{/*
Resolve the namespace in which core Crossplane creates package runtimes the
way core does: an explicit --namespace argument, then a POD_NAMESPACE override
in extraEnvVarsCrossplane. Empty when core uses its own namespace, which the
RBAC manager also gets from POD_NAMESPACE. References to core's extra
environment variables are expanded here because the RBAC manager doesn't have
them.
*/}}

{{- define "crossplane.packageRuntimeNamespace" -}}
{{- $env := dict -}}
{{- range $key, $value := .Values.extraEnvVarsCrossplane -}}
{{- $_ := set $env ($key | replace "." "_") $value -}}
{{- end -}}

{{- $namespace := include "crossplane.namespaceArg" .Values.args -}}

{{- if and (not $namespace) (hasKey $env "POD_NAMESPACE") -}}
{{- $value := get $env "POD_NAMESPACE" -}}
{{- if kindIs "map" $value -}}
{{- fail "cannot resolve POD_NAMESPACE from valueFrom at template time; configure the RBAC manager namespace explicitly" -}}
{{- end -}}
{{- $namespace = toString $value -}}
{{- end -}}

{{- range $key, $value := $env -}}
{{- if not (kindIs "map" $value) -}}
{{- $namespace = replace (printf "$(%s)" $key) (toString $value) $namespace -}}
{{- end -}}
{{- end -}}

{{- range $key, $value := $env -}}
{{- if and (kindIs "map" $value) (contains (printf "$(%s)" $key) $namespace) -}}
{{- fail (printf "cannot resolve namespace from environment variable %s using valueFrom at template time; configure the RBAC manager namespace explicitly" $key) -}}
{{- end -}}
{{- end -}}

{{- $namespace -}}
{{- end -}}

{{/*
Generate basic labels
*/}}
{{- define "crossplane.labels" }}
helm.sh/chart: {{ include "crossplane.chart" . }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/component: cloud-infrastructure-controller
app.kubernetes.io/part-of: {{ template "crossplane.name" . }}
app.kubernetes.io/name: {{ include "crossplane.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
{{- if .Values.customLabels }}
{{ toYaml .Values.customLabels }}
{{- end }}
{{- end }}



{{/*
Render additional environment variables from literal values or valueFrom
references. Replace dots in environment variable names with underscores.
*/}}
{{- define "crossplane.extraEnvVars" -}}
{{- range $key, $value := . }}
- name: {{ $key | replace "." "_" }}
  {{- if kindIs "map" $value }}
  {{- if not (and (hasKey $value "valueFrom") (eq (len $value) 1)) }}
  {{- fail (printf "extra environment variable %s must contain only valueFrom" $key) }}
  {{- end }}
  {{- if not (kindIs "map" $value.valueFrom) }}
  {{- fail (printf "valueFrom for environment variable %s must be a map" $key) }}
  {{- end }}
  {{- if empty $value.valueFrom }}
  {{- fail (printf "valueFrom for environment variable %s must not be empty" $key) }}
  {{- end }}
  valueFrom:
    {{- toYaml $value.valueFrom | nindent 4 }}
  {{- else }}
  value: {{ $value | quote }}
  {{- end }}
{{- end }}
{{- end }}
