# Changelog

All notable changes to Kekkai-AI are documented here.
The format loosely follows [Keep a Changelog](https://keepachangelog.com/),
and versions follow [SemVer](https://semver.org/).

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
