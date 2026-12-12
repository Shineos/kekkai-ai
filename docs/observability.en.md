# Observability (OpenTelemetry)

Kekkai-AI supports OpenTelemetry. **It is disabled by default.** Only when `KEKKAI_OTLP_ENDPOINT` is set does the server export spans and metrics over OTLP/HTTP (same positioning as Slack notifications: with no configuration, the process talks to nothing). Audit event export is a separate, explicit opt-in (section 4).

What gets exported are **operational signals only** — the verdict, the rule IDs behind it, and timings. The raw reviewed text, any detected personal data, and credentials (API keys, headers) never appear in spans or metrics, following the same principle as the audit log.

## 1. Configuration

| Environment variable | Required | Default | Meaning |
| --- | --- | --- | --- |
| `KEKKAI_OTLP_ENDPOINT` | no | unset (disabled) | Base URL of the OTLP/HTTP endpoint (e.g. `http://localhost:4318`). Spans go to `{endpoint}/v1/traces` and metrics to `{endpoint}/v1/metrics`. If the base URL includes a path, the signal path is appended after it (`http://host/otlp` sends to `/otlp/v1/traces` and `/otlp/v1/metrics`, for a reverse proxy prefix). Credentials in the URL (`user:password@`) are not accepted; authenticate with `KEKKAI_OTLP_HEADERS` |
| `KEKKAI_OTLP_HEADERS` | no | unset | Headers attached to export requests (`key=value`, comma-separated, e.g. `Authorization=Bearer xxx`) for monitoring-backend authentication. Values are never logged |
| `KEKKAI_OTLP_TLS_SKIP_VERIFY` | no | unset | Skip server certificate verification for `https` endpoints (`1` / `true` / `yes`) for self-signed on-prem collectors |
| `KEKKAI_OTLP_METRICS_INTERVAL_MS` | no | `60000` | Metric export interval in milliseconds (1000–3600000) |

- The endpoint is deployer-provided trusted configuration, so private and loopback addresses are allowed (a `localhost:4318` sidecar collector is the normal case). The public-address-only restriction that applies to externally derived destinations (Slack, approval callbacks) is intentionally not applied here.
- Resource attributes are `service.name=kekkai` and `service.version` (the build-embedded version).
- On shutdown, after the audit queue is drained, buffered spans and the final metric batch are flushed (best effort).
- A failed export is reported as a `テレメトリを書き出せませんでした` warning log. Failed batches are dropped after the SDK's retry window (up to one minute) and never affect verdicts, approvals, or the audit log.

### Standard OpenTelemetry environment variables

`KEKKAI_OTLP_*` covers the entry point of export and the settings every deployment has to decide (endpoint, authentication, TLS). For everything else, the standard OpenTelemetry environment variables work as they are. Values are read at startup.

| Environment variable | Effect | Default |
| --- | --- | --- |
| `OTEL_TRACES_SAMPLER`, `OTEL_TRACES_SAMPLER_ARG` | Span sampling. For example, to keep 10%: `OTEL_TRACES_SAMPLER=parentbased_traceidratio` and `OTEL_TRACES_SAMPLER_ARG=0.1`. Does not affect metrics or audit events | everything |
| `OTEL_EXPORTER_OTLP_TIMEOUT` | Time to wait for one span or metric export, in milliseconds. Audit event export waits a fixed 5 seconds | `10000` |
| `OTEL_EXPORTER_OTLP_COMPRESSION` | Set to `gzip` to compress export bodies | none |
| `OTEL_RESOURCE_ATTRIBUTES` | Attributes added to the resource of spans, metrics, and audit events (`key=value`, comma-separated, e.g. `deployment.environment=production`). `service.name` is fixed to `kekkai` | none |

For the following export settings `KEKKAI_OTLP_*` takes precedence, so the standard variables cannot change them.

- The endpoint (`OTEL_EXPORTER_OTLP_ENDPOINT`) and headers (`OTEL_EXPORTER_OTLP_HEADERS`).
- Certificate settings for `https` endpoints (`OTEL_EXPORTER_OTLP_CERTIFICATE`, `OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE`, etc.).
- Proxies. The generic `HTTP_PROXY`, `HTTPS_PROXY`, and `NO_PROXY` variables are not read; the server always connects to the collector directly (the same rule as Slack notifications).

When an `https` endpoint is signed by an internal CA, add that CA to the certificate bundle trusted by the OS instead of skipping verification (`KEKKAI_OTLP_TLS_SKIP_VERIFY`). In the published image the bundle is `/etc/ssl/certs/ca-certificates.crt`; mount a file there that combines the public root certificates with your internal CA. Go's `SSL_CERT_FILE` also works, but it replaces the bundle with the given file, which affects every other `https` connection the server makes, such as Slack notifications.

## 2. Spans

When enabled, every `/v1` route gets a server span. Span names are route patterns (e.g. `POST /v1/evaluate`, `GET /v1/reviews/{id}`) — per-record paths (review IDs) never appear in span names, keeping cardinality low. Attributes use the HTTP semantic convention names.

| Attribute | Example | Meaning |
| --- | --- | --- |
| `http.request.method` | `POST` | Method |
| `http.route` | `/v1/evaluate` | Route template (without method) |
| `http.response.status_code` | `200` | Response status code |

`POST /v1/evaluate` additionally gets a child internal span (named `evaluate`) covering the verdict. Its attributes follow the GenAI semantic conventions namespace.

| Attribute | Example | Meaning |
| --- | --- | --- |
| `gen_ai.operation.name` | `evaluate` | Operation name for the guardrail verdict |
| `kekkai.evaluate.phase` | `pre_llm` | Review phase (`pre_llm` / `post_llm`) |
| `kekkai.evaluate.decision` | `BLOCK` | Verdict (`ALLOW` / `BLOCK` / `HUMAN_REVIEW`) |
| `kekkai.evaluate.rule_ids` | `["my_number"]` | Rule IDs behind the verdict |
| `kekkai.evaluate.degraded` | `false` | Whether the verdict fell back to the safe side (semantic timeout, etc.) |
| `kekkai.evaluate.review_id` | `rvw_...` | Review record ID (only when a review was created) |

If the caller sends a `traceparent` header (W3C Trace Context), the route span joins that trace (Baggage is not accepted). Otherwise this is the trace root. Routes outside `/v1` (health probes, `/metrics` scraping) create no spans. Authentication failures (401/403/429) happen before the route span starts and therefore show up in `kekkai_http_requests_total`, not in spans.

## 3. Metrics

The Prometheus metrics the server already aggregates (`kekkai_*`) are bridged into OTLP metrics as-is, so both `/metrics` (Prometheus format) and OTLP carry the same values at the same granularity.

Key series (full list in `internal/metrics/metrics.go` and [benchmarks](benchmarks.en.md)):

| Metric | Meaning |
| --- | --- |
| `kekkai_evaluate_requests_total` (decision / phase) | Verdict counts |
| `kekkai_evaluate_duration_seconds` (phase) | Verdict latency histogram |
| `kekkai_llm_requests_total` (role / result) | Semantic-judgment addon calls (`result=timeout` / `fallback` are the fallback counts) |
| `kekkai_reviews_total` / `kekkai_reviews_pending` | Review record states and pending count |
| `kekkai_audit_write_failures_total` | Audit write failures |
| `kekkai_notify_total` (result) | Slack notification results |
| `kekkai_http_requests_total` (route / status) | Per-route responses (including auth failures) |
| `kekkai_audit_export_events_total` (result) | Audit export outcome (`exported` = records exported, `dropped` = records dropped after a failed export) |

## 4. Audit event export (optional)

Audit events appended to the audit log can be exported as OTLP logs to an external monitoring backend (a SIEM, for example). **Off by default.** Audit events carry executor IDs and approver names, so this is something you opt into.

| Environment variable | Required | Default | Meaning |
| --- | --- | --- | --- |
| `KEKKAI_AUDIT_EXPORT` | no | unset (not exported) | Set `otlp` to export. `KEKKAI_OTLP_ENDPOINT` is required |
| `KEKKAI_AUDIT_EXPORT_INTERVAL_MS` | no | `5000` | Interval for picking up new events, in milliseconds (1000–600000) |

The destination is the same `KEKKAI_OTLP_ENDPOINT` used for spans and metrics (`{endpoint}/v1/logs`), with the same authentication headers and TLS settings.

**Content.** One audit log entry becomes one log record. The body is the same JSON as the `GET /v1/audit` events (`seq`, `occurred_at`, `event_type`, `evaluation_id`, `review_id`, `payload`, `hash`). The event type is `event.name` and `seq` is the `kekkai.audit.seq` attribute. `notify.failed` and `llm.unavailable` are ERROR; everything else is INFO. As with the audit log itself, the raw reviewed text is never included.

**Guarantees.** Export is best effort.

- Only events appended after the process started are exported (the startup `policy.loaded` is not included, and events written before a restart are not exported after it).
- Records are sent in `seq` order, 500 per request (up to 20 requests per check; the rest waits for the next check).
- **Failed batches are not resent.** Failures appear in a `監査イベントを書き出せませんでした（この分は再送しません）` warning log and in the `kekkai_audit_export_events_total{result="dropped"}` metric. The audit log itself (`GET /v1/audit`, `kekkai audit verify`) remains the complete record.
- Export is decoupled from audit log writes, so a destination outage never slows down verdicts, approvals, or audit writes.
- On shutdown, remaining events are exported after the audit queue is drained.

The receiver can detect gaps from the `kekkai.audit.seq` attribute.

## 5. Examples (Grafana / Datadog)

- **Grafana**: run Grafana Alloy or the OpenTelemetry Collector as a sidecar or on the host and point `KEKKAI_OTLP_ENDPOINT` at it; forward to Tempo (traces) and Loki/Prometheus (metrics).
- **Datadog**: point at the Datadog Agent's OTLP intake (default `http://localhost:4318`). Keep `DD_API_KEY` on the Agent side; if the collector itself needs auth, use `KEKKAI_OTLP_HEADERS`.

Minimal OpenTelemetry Collector config (metrics and traces to Grafana Cloud):

```yaml
receivers:
  otlp:
    protocols:
      http:
        endpoint: 0.0.0.0:4318
exporters:
  otlphttp/grafana:
    endpoint: https://otlp-gw-prod-xx.grafana.net/otlp
    headers:
      Authorization: Basic <base64 of instance id:token>
service:
  pipelines:
    metrics:
      receivers: [otlp]
      exporters: [otlphttp/grafana]
    traces:
      receivers: [otlp]
      exporters: [otlphttp/grafana]
```

Server side, point the server at the collector:

```bash
KEKKAI_OTLP_ENDPOINT=http://otelcol:4318
KEKKAI_OTLP_HEADERS="Authorization=Bearer <collector auth>"
```

## 6. When disabled

Unless `KEKKAI_OTLP_ENDPOINT` is set, no OpenTelemetry SDK is assembled at all: with a nil tracer, no span creation or context propagation code runs on any route, so deterministic-path latency is unchanged from before this feature ([benchmarks](benchmarks.en.md)).

## 7. Verification (tests)

- Disabled by default: with no endpoint configured, the export machinery is never assembled (`internal/otelx`).
- Export: a mock collector receives spans and metrics as OTLP/HTTP (protobuf) with the configured auth header (`internal/otelx`).
- Span content: route span names (patterns) and attributes, verdict/rule-ID/review-ID attributes on the verdict span, **absence of raw reviewed text**, and `traceparent` linkage are all covered by tests (`internal/api`).
- Audit event export: events after startup arrive as OTLP logs, pre-start events are not exported, and failed batches are not resent (`internal/audit`, `internal/otelx`, `cmd/kekkai`).
