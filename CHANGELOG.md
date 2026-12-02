# Changelog

All notable changes to Kekkai-AI are documented here.
The format loosely follows [Keep a Changelog](https://keepachangelog.com/),
and versions follow [SemVer](https://semver.org/).

## Unreleased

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

### Changed
- **Fixed a flaky Slack E2E test** (`TestE2ESlackNotifyViaProxy`): the server
  records notify metrics after the webhook response is processed, so reading
  `/metrics` right after the fake Slack observed the request could lose the
  race under CI load. The test now polls with a deadline instead of asserting
  a single read.
- **PyPI publish workflow hardening**: fails early with a clear error when the
  SDK version in `sdk/python/pyproject.toml` is already on PyPI (forgotten
  version bump), and `gh-action-pypi-publish` is pinned to a commit SHA
  instead of the moving `release/v1` tag.

### Docs
- Both READMEs document the Python SDK with a PyPI badge; the LangChain
  example installs `kekkai-ai` from PyPI; the SDK README documents the
  versioning policy (independent of server Git tags).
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
