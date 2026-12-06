{{/* Chart name, cut to fit label limits. */}}
{{- define "tarpit.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{/* Release-wide prefix for object names. */}}
{{- define "tarpit.fullname" -}}
{{- if .Values.fullnameOverride -}}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- $name := default .Chart.Name .Values.nameOverride -}}
{{- if contains $name .Release.Name -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/* Labels on every object. */}}
{{- define "tarpit.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
app.kubernetes.io/name: {{ include "tarpit.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/part-of: tarpit
{{- end -}}

{{/* Selector labels for one component. Call with (dict "ctx" $ "component" "proxy"). */}}
{{- define "tarpit.selector" -}}
app.kubernetes.io/name: {{ include "tarpit.name" .ctx }}
app.kubernetes.io/instance: {{ .ctx.Release.Name }}
app.kubernetes.io/component: {{ .component }}
{{- end -}}

{{/* Image for one service. Call with (dict "ctx" $ "service" "tarpit-proxy"). */}}
{{- define "tarpit.image" -}}
{{- $img := .ctx.Values.image -}}
{{- $service := trimPrefix "tarpit-" .service -}}
{{- printf "%s/%s%s:%s" $img.registry $img.prefix $service (default .ctx.Chart.AppVersion $img.tag) -}}
{{- end -}}

{{/* Name of the Secret holding credentials. */}}
{{- define "tarpit.secretName" -}}
{{- if .Values.secrets.existingSecret -}}
{{- .Values.secrets.existingSecret -}}
{{- else -}}
{{- include "tarpit.fullname" . -}}
{{- end -}}
{{- end -}}

{{/* An env var read from the Secret. Call with (dict "ctx" $ "name" "X" "key" "k" "optional" true). */}}
{{- define "tarpit.secretEnv" -}}
- name: {{ .name }}
  valueFrom:
    secretKeyRef:
      name: {{ include "tarpit.secretName" .ctx }}
      key: {{ .key }}
      optional: {{ default false .optional }}
{{- end -}}

{{/* Env vars every service shares. */}}
{{- define "tarpit.commonEnv" -}}
- name: TARPIT_LOG_LEVEL
  value: {{ .Values.logLevel | quote }}
{{- if .Values.redis.addrs }}
- name: TARPIT_REDIS_ADDRS
  value: {{ join "," .Values.redis.addrs | quote }}
- name: TARPIT_REDIS_CLUSTER
  value: {{ .Values.redis.cluster | quote }}
- name: TARPIT_REDIS_TLS
  value: {{ .Values.redis.tls | quote }}
- name: TARPIT_REDIS_PREFIX
  value: {{ .Values.redis.prefix | quote }}
{{ include "tarpit.secretEnv" (dict "ctx" . "name" "TARPIT_REDIS_PASSWORD" "key" "redis-password" "optional" true) }}
{{- end }}
{{- if .Values.tracing.endpoint }}
- name: OTEL_EXPORTER_OTLP_ENDPOINT
  value: {{ .Values.tracing.endpoint | quote }}
- name: OTEL_TRACES_SAMPLER
  value: {{ .Values.tracing.sampler | quote }}
- name: OTEL_TRACES_SAMPLER_ARG
  value: {{ .Values.tracing.samplerArg | quote }}
{{- end }}
{{- end -}}

{{/* Spread one component's pods across zones and nodes. */}}
{{- define "tarpit.topologySpread" -}}
{{- if .ctx.Values.topologySpread.enabled }}
topologySpreadConstraints:
  - maxSkew: {{ .ctx.Values.topologySpread.maxSkew }}
    topologyKey: topology.kubernetes.io/zone
    whenUnsatisfiable: ScheduleAnyway
    labelSelector:
      matchLabels:
        {{- include "tarpit.selector" . | nindent 8 }}
  - maxSkew: {{ .ctx.Values.topologySpread.maxSkew }}
    topologyKey: kubernetes.io/hostname
    whenUnsatisfiable: ScheduleAnyway
    labelSelector:
      matchLabels:
        {{- include "tarpit.selector" . | nindent 8 }}
{{- end }}
{{- end -}}

{{/* Fail early when a required value is missing. */}}
{{- define "tarpit.validate" -}}
{{- if not .Values.redis.addrs -}}
{{- fail "redis.addrs is required" -}}
{{- end -}}
{{- if and .Values.secrets.create (not .Values.secrets.existingSecret) -}}
{{- range $key := list "database-url" "admin-token" "read-token" "deception-secret" "clickhouse-dsn" -}}
{{- if not (index $.Values.secrets.values $key) -}}
{{- fail (printf "secrets.values.%s is required when the chart creates the Secret" $key) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
