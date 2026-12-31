{{/*
The platform services as compose.yml defines them: Compose profile, HTTP
port, binary, resources and environment. Resources and environment values
are [setting, default] pairs, resolved by wp.setting; an empty setting name
means a fixed value.
*/}}
{{- define "wp.services" -}}
{{- $db := "postgres://webhooks:webhooks@postgres:5432/webhooks?sslmode=disable" -}}
commerce-api:
  profile: core
  port: 8080
  cpus: [API_CPUS, "1"]
  memory: [API_MEMORY, 256m]
  env:
    DATABASE_URL: ["", {{ $db | quote }}]
    DB_MAX_CONNS: [API_DB_MAX_CONNS, "20"]
    NATS_URL: ["", "nats://nats:4222"]
    PIPELINE_MODE: [PIPELINE_MODE, sync]
    WEBHOOK_TIMEOUT: [WEBHOOK_TIMEOUT, 10s]
    PUBLISH_TIMEOUT: [PUBLISH_TIMEOUT, 5s]
    OUTBOX_NOTIFY: [OUTBOX_NOTIFY, "false"]
    WEBHOOK_ALLOWED_HOSTS: [WEBHOOK_ALLOWED_HOSTS, merchant-simulator]
    FAULT_CRASH_AT: [API_FAULT_CRASH_AT, ""]
    FAULT_CRASH_PROBABILITY: [API_FAULT_CRASH_PROBABILITY, "1"]
    WEBHOOK_PROPAGATE_TRACE: [WEBHOOK_PROPAGATE_TRACE, "true"]
    LOG_LEVEL: [LOG_LEVEL, info]
webhook-dispatcher:
  profile: async
  port: 8081
  cpus: [DISPATCHER_CPUS, "1"]
  memory: [DISPATCHER_MEMORY, 256m]
  env:
    DATABASE_URL: ["", {{ $db | quote }}]
    DB_MAX_CONNS: [DISPATCHER_DB_MAX_CONNS, "20"]
    NATS_URL: ["", "nats://nats:4222"]
    PIPELINE_MODE: [PIPELINE_MODE, sync]
    DISPATCHER_CONCURRENCY: [DISPATCHER_CONCURRENCY, "32"]
    WEBHOOK_TIMEOUT: [WEBHOOK_TIMEOUT, 10s]
    INBOX_RETENTION: [INBOX_RETENTION, 24h]
    WEBHOOK_ALLOWED_HOSTS: [WEBHOOK_ALLOWED_HOSTS, merchant-simulator]
    FAULT_CRASH_AT: [DISPATCHER_FAULT_CRASH_AT, ""]
    FAULT_CRASH_PROBABILITY: [DISPATCHER_FAULT_CRASH_PROBABILITY, "1"]
    WEBHOOK_PROPAGATE_TRACE: [WEBHOOK_PROPAGATE_TRACE, "true"]
    LOG_LEVEL: [LOG_LEVEL, info]
outbox-relay:
  profile: outbox
  port: 8082
  cpus: [RELAY_CPUS, "1"]
  memory: [RELAY_MEMORY, 256m]
  env:
    DATABASE_URL: ["", {{ $db | quote }}]
    DB_MAX_CONNS: [RELAY_DB_MAX_CONNS, "5"]
    NATS_URL: ["", "nats://nats:4222"]
    PIPELINE_MODE: [PIPELINE_MODE, outbox]
    OUTBOX_BATCH_SIZE: [OUTBOX_BATCH_SIZE, "100"]
    OUTBOX_POLL_INTERVAL: [OUTBOX_POLL_INTERVAL, 100ms]
    OUTBOX_NOTIFY: [OUTBOX_NOTIFY, "false"]
    OUTBOX_RETENTION: [OUTBOX_RETENTION, 1h]
    FAULT_CRASH_AT: [RELAY_FAULT_CRASH_AT, ""]
    FAULT_CRASH_PROBABILITY: [RELAY_FAULT_CRASH_PROBABILITY, "1"]
    LOG_LEVEL: [LOG_LEVEL, info]
delivery-worker:
  profile: jobs
  port: 8083
  cpus: [WORKER_CPUS, "1"]
  memory: [WORKER_MEMORY, 256m]
  env:
    DATABASE_URL: ["", {{ $db | quote }}]
    DB_MAX_CONNS: [WORKER_DB_MAX_CONNS, "10"]
    PIPELINE_MODE: [PIPELINE_MODE, durable-jobs]
    WORKER_CONCURRENCY: [WORKER_CONCURRENCY, "32"]
    WORKER_POLL_INTERVAL: [WORKER_POLL_INTERVAL, 100ms]
    WORKER_LEASE: [WORKER_LEASE, 30s]
    WEBHOOK_TIMEOUT: [WEBHOOK_TIMEOUT, 10s]
    WEBHOOK_PROPAGATE_TRACE: [WEBHOOK_PROPAGATE_TRACE, "true"]
    RETRY_STRATEGY: [RETRY_STRATEGY, exponential-jitter]
    RETRY_BASE: [RETRY_BASE, 1s]
    RETRY_MAX: [RETRY_MAX, 1m]
    DELIVERY_MAX_ATTEMPTS: [DELIVERY_MAX_ATTEMPTS, "8"]
    RETRY_HONOR_RETRY_AFTER: [RETRY_HONOR_RETRY_AFTER, "true"]
    DELIVERY_RETENTION: [DELIVERY_RETENTION, 168h]
    INBOX_RETENTION: [INBOX_RETENTION, 24h]
    ISOLATION_MODE: [ISOLATION_MODE, none]
    MERCHANT_MAX_IN_FLIGHT: [MERCHANT_MAX_IN_FLIGHT, "4"]
    METRICS_PER_MERCHANT: [METRICS_PER_MERCHANT, "false"]
    WORKER_WAKE_ON_FREE: [WORKER_WAKE_ON_FREE, "true"]
    WORKER_LOG_CLAIMS: [WORKER_LOG_CLAIMS, "false"]
    ENDPOINT_RECOVERY_RATE: [ENDPOINT_RECOVERY_RATE, "0"]
    ENDPOINT_RECOVERY_WINDOW: [ENDPOINT_RECOVERY_WINDOW, "30s"]
    WEBHOOK_ALLOWED_HOSTS: [WEBHOOK_ALLOWED_HOSTS, merchant-simulator]
    FAULT_CRASH_AT: [WORKER_FAULT_CRASH_AT, ""]
    FAULT_CRASH_PROBABILITY: [WORKER_FAULT_CRASH_PROBABILITY, "1"]
    LOG_LEVEL: [LOG_LEVEL, info]
{{- end -}}

{{/* OpenTelemetry environment shared by the services (x-otel-env in compose.yml). */}}
{{- define "wp.otelEnv" -}}
OTEL_EXPORTER_OTLP_ENDPOINT: ["", "http://otel-collector:4318"]
OTEL_METRIC_EXPORT_INTERVAL: [OTEL_METRIC_EXPORT_INTERVAL, "5000"]
OTEL_TRACES_SAMPLER: [TRACE_SAMPLER, parentbased_traceidratio]
OTEL_TRACES_SAMPLER_ARG: [TRACE_SAMPLE_RATIO, "1"]
OTEL_SDK_DISABLED: [OTEL_SDK_DISABLED, "false"]
{{- end -}}

{{/*
wp.setting (dict "root" $ "service" name "ref" [setting, default]): the
service's override, else the deployment's setting, else the default.
*/}}
{{- define "wp.setting" -}}
{{- $name := index .ref 0 -}}
{{- $default := index .ref 1 -}}
{{- $own := index .root.Values.serviceSettings .service | default (dict) -}}
{{- if not $name -}}{{ $default }}
{{- else if hasKey $own $name -}}{{ index $own $name }}
{{- else if hasKey .root.Values.settings $name -}}{{ index .root.Values.settings $name }}
{{- else -}}{{ $default }}
{{- end -}}
{{- end -}}

{{/* Compose memory sizes (512m, 1g) as Kubernetes quantities (512Mi, 1Gi). */}}
{{- define "wp.memory" -}}
{{- . | lower | replace "k" "Ki" | replace "m" "Mi" | replace "g" "Gi" -}}
{{- end -}}

{{/* wp.enabled (dict "root" $ "profile" p): "true" when the stage has the profile. */}}
{{- define "wp.enabled" -}}
{{- $profiles := splitList "," (.root.Values.settings.COMPOSE_PROFILES | default "core") -}}
{{- if has .profile $profiles }}true{{ end -}}
{{- end -}}

{{- define "wp.labels" -}}
app.kubernetes.io/name: {{ . }}
app.kubernetes.io/part-of: webhook-platform
{{- end -}}

{{/*
Node affinity: benchmark nodes only, optionally a subset (nodes, label
values), preferring one node (prefer) that the pod leaves when it is drained.
*/}}
{{- define "wp.nodeAffinity" -}}
nodeAffinity:
  requiredDuringSchedulingIgnoredDuringExecution:
    nodeSelectorTerms:
      - matchExpressions:
          - key: {{ .root.Values.nodeLabel }}
{{- if .nodes }}
            operator: In
            values: {{ .nodes | toJson }}
{{- else }}
            operator: Exists
{{- end }}
{{- with .prefer }}
  preferredDuringSchedulingIgnoredDuringExecution:
    - weight: 100
      preference:
        matchExpressions:
          - key: {{ $.root.Values.nodeLabel }}
            operator: In
            values: [{{ . | quote }}]
{{- end }}
{{- end -}}

{{/* Pods of unreachable or not-ready nodes move after evictionSeconds. */}}
{{- define "wp.tolerations" -}}
tolerations:
  - key: node.kubernetes.io/unreachable
    operator: Exists
    effect: NoExecute
    tolerationSeconds: {{ .Values.evictionSeconds }}
  - key: node.kubernetes.io/not-ready
    operator: Exists
    effect: NoExecute
    tolerationSeconds: {{ .Values.evictionSeconds }}
{{- end -}}

{{- define "wp.image" -}}
{{ .Values.image.repository }}:{{ .Values.image.tag }}
{{- end -}}

{{/* Ownership metadata, for resources applied before the release exists. */}}
{{- define "wp.helmOwned" -}}
annotations:
  meta.helm.sh/release-name: {{ .Release.Name }}
  meta.helm.sh/release-namespace: {{ .Release.Namespace }}
labels:
  app.kubernetes.io/managed-by: Helm
{{- end -}}
