# Changelog

All notable changes to Kekkai-AI are documented here.
The format loosely follows [Keep a Changelog](https://keepachangelog.com/),
and versions follow [SemVer](https://semver.org/).

## Unreleased

### Added
- **Node.js / TypeScript SDK** — `npm install kekkai-ai`, a thin, typed, zero-dependency client
  (Node 18+ `fetch`) with the same surface as the Python SDK: evaluate (pre/post LLM), get/list
  reviews, approve, reject, and cancel. `onUnreachable: "block"` returns a synthetic BLOCK verdict
  like the Python client. Published from `release-npm.yml` with npm provenance; `sdk/node` is tested
  in CI on Node 22.

## v0.5.0 — 2026-12-12

### Added
- **SSO (OpenID Connect) for the admin UI, with roles** — set `KEKKAI_OIDC_ISSUER` and related
  variables to sign in from the admin UI through an OIDC IdP (Google Workspace, Keycloak, ...)
  instead of an API key. The flow is Authorization Code + PKCE: the server exchanges the code at the
  IdP's token endpoint, validates the ID token (RS256, issuer, audience, expiry) and hands it to the
  UI, which sends it as a Bearer token; every API call is validated again, with no server-side
  session and no cookies. Roles come from an IdP claim (default `groups`) and map to viewer,
  approver, and admin; an account matching none is refused, and evaluate/cancel remain API-key only.
  Approvals made through SSO record the token's display name, `oidc:<sub>`, and the label
  `SSO (<IdP host>)`. API-key sign-in keeps working unchanged, and SSO is off unless configured.

## v0.4.1 — 2026-12-12

### Added
- **Audit event export (OTLP logs, opt-in)** — set `KEKKAI_AUDIT_EXPORT=otlp` (with `KEKKAI_OTLP_ENDPOINT`)
  to export each audit event as one OTLP log record, for SIEM and monitoring integration. The body is
  the same JSON as `GET /v1/audit` events; the event type is `event.name` and the audit `seq` is the
  `kekkai.audit.seq` attribute. Export is best effort and never affects verdicts, approvals, or the audit
  log itself: only events written after startup are exported, in `seq` order, and failed batches are
  dropped rather than retried (reported in a warning log and `kekkai_audit_export_events_total`).
  `KEKKAI_AUDIT_EXPORT_INTERVAL_MS` (default 5000) controls how often new events are picked up.
- **OpenTelemetry metrics now carry the resource attributes** (`service.name`, `service.version`),
  matching traces.

### Fixed
- **OTLP endpoint with a path prefix** — when `KEKKAI_OTLP_ENDPOINT` included a path (a reverse
  proxy prefix), spans and metrics were both posted to that path without the signal path, which
  OTLP receivers reject. The signal path is now always appended (`http://host/otlp` sends to
  `/otlp/v1/traces` and `/otlp/v1/metrics`). URLs with embedded credentials (`user:password@`)
  are rejected at startup; authenticate with `KEKKAI_OTLP_HEADERS` instead.
- **OpenTelemetry export failures are logged as JSON** — a failed export was written to stderr
  in Go's default text format. It is now a `テレメトリを書き出せませんでした` warning in the JSON
  log on stdout.
- **OTLP export connects directly to the collector** — when `HTTP_PROXY` / `HTTPS_PROXY` was set in
  the environment, exports to a collector on another host (not `localhost`) were routed through that
  proxy and typically failed. Spans, metrics, and audit events now always connect directly, like
  Slack notifications do.

### Docs
- Corrected typos in the observability docs and code comments, and removed a sentence that
  described a spans-only configuration which does not exist.
- **Standard OpenTelemetry environment variables are documented** — `OTEL_TRACES_SAMPLER` (span
  sampling; by default everything is exported), `OTEL_EXPORTER_OTLP_TIMEOUT`,
  `OTEL_EXPORTER_OTLP_COMPRESSION`, and `OTEL_RESOURCE_ATTRIBUTES` are honored, while the endpoint,
  headers, TLS settings, and proxies are fixed by `KEKKAI_OTLP_*`. Also covers trusting an internal
  CA for an `https` collector without skipping verification.

## v0.4.0 — 2026-12-12

### Added
- **OpenTelemetry export (disabled by default)** — set `KEKKAI_OTLP_ENDPOINT` to export spans and
  metrics over OTLP/HTTP to any OTLP-capable backend (Grafana, Datadog, ...). `/v1` routes get
  server spans named after the route pattern; `POST /v1/evaluate` gets a child span with the verdict,
  matched rule IDs, and the review record ID following the GenAI semantic conventions namespace
  (`gen_ai.operation.name=evaluate`). The Prometheus metrics the server already aggregates
  (`kekkai_*`) are bridged into OTLP as-is, so `/metrics` and OTLP carry the same values. The raw
  reviewed text, detected personal data, and credentials never appear in telemetry. With no
  endpoint configured no SDK is assembled and nothing changes on the request path. Optional
  `KEKKAI_OTLP_HEADERS` (export authentication), `KEKKAI_OTLP_TLS_SKIP_VERIFY` (self-signed
  on-prem collectors), and `KEKKAI_OTLP_METRICS_INTERVAL_MS` (default 60s) are documented in the
  new [Observability guide](docs/observability.en.md).
- **Helm chart** — `deploy/helm/kekkai` deploys the published image with a
  single replica, a SQLite PVC, readiness and liveness probes, a read-only root
  filesystem, and keys read from an existing Secret.

### Fixed
- **Helm chart pods now start with `runAsNonRoot`** — the chart set `runAsNonRoot: true` while the
  image declared a named `USER` (`nonroot`); the kubelet cannot verify non-root against a named
  user and pods stayed Pending forever. The chart now sets numeric `runAsUser` / `runAsGroup`
  (65532, the distroless nonroot user) and the image declares `USER 65532:65532`. Found by
  installing the chart on a real cluster (kind, Kubernetes v1.34.11), where the full install →
  PVC → probe → review → approval → audit-verify flow then passed.

### Docs
- **Compliance mapping** — `docs/compliance.md` maps the engine's controls to
  the AI事業者ガイドライン principles, the PPC generative-AI alert, and the FSA
  AI discussion paper, and states explicitly what the product does not provide.
  It is a capability map, not legal advice.

## v0.3.1 — 2026-12-11

### Added
- **Signed images and SBOM** — images published from this release onwards are
  signed with cosign (keyless, GitHub OIDC), a CycloneDX SBOM is attached as an
  attestation and to the release, and a Trivy scan (CRITICAL/HIGH, fixed only)
  is attached to the release. Verification commands are in the deployment guide.
- **Windows binaries** — the release archives now include `windows/amd64` and
  `windows/arm64` as zips with `kekkai.exe`, the default policy, and the license.
- **Compose with the published image** — `docker-compose.image.yml` swaps the
  locally built image for `ghcr.io/shineos/kekkai-ai` without changing the rest
  of the Compose settings (`KEKKAI_IMAGE_TAG` pins the tag).

### Changed
- **MCP gateway child environment** — the gateway no longer passes `KEKKAI_*`
  environment variables to the MCP server it launches, so the evaluator,
  approver, and admin keys are not visible to the guarded process. Use
  `--pass-env NAME` for variables the server needs, or `--inherit-env` to
  restore the previous full inheritance. The READMEs and the MCP guide no
  longer ask for `env -u`.
- **Image build** — the admin UI is built on Node 22, matching CI and the
  release workflows.

## v0.3.0 — 2026-12-10

### Added
- **API key issuance with an admin role** — set `KEKKAI_ADMIN_KEYS` (comma-separated) to
  enable key management. Admins can issue evaluator / approver keys with labels
  (`POST /v1/admin/keys`), list them, and revoke them instantly
  (`POST /v1/admin/keys/{key_id}/revoke`), from the admin UI (new "Keys" tab) or the API.
  Plaintext keys are returned exactly once; the database stores only SHA-256 hashes and
  issuance / revocation are written to the hash-chained audit log (`key.issued` /
  `key.revoked`). Env-configured keys keep working unchanged, and issued keys can never
  call the admin API (no privilege escalation). When `KEKKAI_ADMIN_KEYS` is unset the
  feature is disabled and existing behavior is unchanged.
- **MCP gateway** — `kekkai mcp-gateway -- <target command...>` sits between
  MCP clients (Claude Code / Desktop) and MCP servers and reviews every
  `tools/call` through Kekkai-AI: ALLOW passes through, BLOCK returns an
  `isError` tool result with the rule IDs, and HUMAN_REVIEW holds the call
  until a human approves via the admin UI or Slack. Timeouts, unreachable
  servers and other review failures are fail-closed; abandoned holds cancel
  their review records. stdio transport; `tools/list`, `resources/*` and
  `prompts/*` pass through untouched. Docs: docs/mcp.md / docs/mcp.en.md.
- **MCP mail demo** — a simulated mail tool shows how internal actions pass and
  external actions wait for approval. The smoke test covers approval, rejection,
  and the resulting audit events without sending mail.
- **Release binaries** — prebuilt `kekkai` for Linux and macOS on AMD64 and
  ARM64, attached to [GitHub Releases](https://github.com/Shineos/kekkai-ai/releases)
  with the embedded admin UI, default policy, and SHA-256 checksums. A new
  `kekkai version` command reports the installed build (the tag for release
  binaries, the module version for `go install`).
- **CI smoke test** — every pull request builds the Compose stack and runs the
  MCP mail demo through a host-built gateway, then checks the audit chain, the
  admin key API, and that the admin UI assets load.
- **Container image** — `ghcr.io/shineos/kekkai-ai` for `linux/amd64` and
  `linux/arm64`, published from each release with the admin UI, the default
  policy, and the release version embedded (`kekkai version`). The publish job
  starts the pushed image and runs the MCP smoke test against it.
- **Three-minute quickstart** — `examples/quickstart.sh` starts the published
  image and shows ALLOW / HUMAN_REVIEW (approved via the API) / BLOCK with only
  Docker, curl, and openssl.
- **Security policy** — `SECURITY.md` documents private reporting, supported
  versions, and response targets.

### Changed
- **Fixed a flaky Slack E2E test** (`TestE2ESlackNotifyViaProxy`): the server
  records notify metrics after the webhook response is processed, so reading
  `/metrics` right after the fake Slack observed the request could lose the
  race under CI load. The test now polls with a deadline instead of asserting
  a single read.
- **Python SDK publishing**: skip publishing when the SDK version is already
  on PyPI, so an engine-only release can leave the SDK unchanged. A skipped
  release carries a visible warning, and a manual run fails instead — the
  forgotten-version-bump guard. `gh-action-pypi-publish` stays pinned to a
  commit SHA instead of the moving `release/v1` tag.

### Fixed
- **Compose**: `KEKKAI_ADMIN_KEYS` is now passed to the container. Previously
  the variable was silently ignored by Compose, so key management could only be
  enabled on a native server.

### Docs
- Both READMEs now start from the published container image instead of building
  from source; the deployment guide (docs/deployment.md / docs/deployment.en.md)
  adds a GHCR section and keeps Compose for source builds, the semantic addon,
  and offline installs. The MCP guide documents the release binaries alongside
  `go install`.
- Both READMEs document the Python SDK with a PyPI badge; the LangChain
  example installs `kekkai-ai` from PyPI; the SDK README documents the
  versioning policy (independent of server Git tags).
- The MCP guide (docs/mcp.md / docs/mcp.en.md) explains where the `kekkai`
  command comes from, how to run the review API natively, and how to keep
  approver and admin keys away from the gateway's child process; the MCP mail
  demo has an English README.
- Internal: the MCP integration design (`docs/internal/plans/2026-12-01-mcp-integration.md`)
  is updated to implementation-ready — open questions resolved with proposals,
  behavior parity with the SDK verified, target release v0.3.0.

## v0.2.0 — 2026-12-02

### Added
- **Python client SDK** (`sdk/python`) — zero-dependency synchronous client for
  evaluate / review / approve / cancel. Unit-tested against a stub server and
  verified end-to-end against the real server (evaluate → HUMAN_REVIEW →
  list → approve → cancel).
- **LangChain integration example** (`examples/langchain`) — guards user input
  (pre_llm) and tool calls (post_llm) in an LCEL chain.
- **CI** now runs the Python SDK unit tests on Python 3.10–3.13, and a
  `release-pypi.yml` workflow publishes the SDK to PyPI via Trusted Publishing
  (manual / on release; requires one-time Trusted Publisher registration on
  PyPI).

### Changed
- **LangChain example now holds execution on HUMAN_REVIEW.** It polls
  `GET /v1/reviews/{id}` until a human approves (default 120 s, configurable
  with `KEKKAI_APPROVAL_TIMEOUT_S`); reject / cancel / expiry / timeout raise
  `KekkaiBlocked` and stop execution. Previously the example continued to tool
  execution while the review was still pending, which invited misuse.

## v0.1.1 — 2026-12-01

### Fixed
- **Module path** is now `github.com/Shineos/kekkai-ai`, matching the published
  repository, so `go install github.com/Shineos/kekkai-ai/cmd/kekkai@latest` resolves.
- **Default startup is core-only.** `docker compose up -d --wait` starts the
  deterministic layers (structural checks + Japanese PII patterns) in seconds with
  no model download; the semantic judgment addon (llama.cpp + Qwen3Guard-Gen-4B,
  ~2.7GB) moved behind the `semantic` compose profile. The bundled policy ships
  deterministic-only and the jailbreak rule is an uncomment-to-enable example.
- Model size references unified at ~2.7GB across compose, docs, and READMEs.

### Added
- CI (GitHub Actions): build / vet / `go test -race` (CGO-free), golangci-lint,
  and an admin UI build check.
- golangci-lint config (standard set, errcheck off) with all findings resolved.
- Community health files: issue templates (bug / feature / detection request),
  PR template, and a Code of Conduct.
- CI and Release badges on both READMEs.
- This changelog and a public roadmap.

## v0.1.0 — 2026-11-30

Initial release.

- `POST /v1/evaluate` with a three-layer judgment pipeline: deterministic
  structural checks on LLM tool calls, Japanese PII pattern detection
  (My Number two-stage detection, credit card, bank account, phone, postal code),
  and an optional local-LLM semantic judgment addon (user-written Japanese
  business rules + prompt-injection guard).
- Verdicts only (`ALLOW` / `BLOCK` / `HUMAN_REVIEW`) — the caller enforces them.
- Human-in-the-loop approvals: review list/cancel APIs, Slack Block Kit
  notifications with approve/reject buttons, signed callback webhooks.
- Embedded admin UI (React + Tailwind, single binary via go:embed):
  dashboard, pending approvals, review detail, audit log viewer.
- Hash-chained audit log that never stores raw detected PII, with
  `kekkai audit verify`.
- Evaluator/approver key separation, rate limiting, request size limits,
  outbound URL validation (SSRF protection).
- OpenAPI 3.1 schema, published benchmarks (p50 0.013–0.027ms deterministic
  checks, 81/81 manipulation detection), 182-sentence semantic benchmark.
