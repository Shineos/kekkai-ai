# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## What this is

Kekkai-AI is an on-premises AI guardrail engine written in Go. It runs as a standalone review API: AI apps/agents call `POST /v1/evaluate` before (phase `pre_llm`) and after (phase `post_llm`) their production LLM calls, and get a verdict — `ALLOW`, `BLOCK`, or `HUMAN_REVIEW`. **Kekkai-AI only returns verdicts; the caller enforces them.** It never holds production LLM API keys.

## Commands

```bash
go test ./...                          # all tests (must pass before any PR)
go test ./internal/engine -run TestX   # single test in one package
go build ./cmd/kekkai                  # build the binary
CGO_ENABLED=0 go build -o kekkai ./cmd/kekkai   # static build (what the Dockerfile does)

docker compose up -d --wait            # core only (fast, no model download); add --profile semantic for the judgment addon (~2.7GB first-run download)
docker compose logs kekkai             # server logs (JSON, Japanese messages)
```

Subcommands of the binary: `serve` (default), `audit verify [--db <path>]` (validates the audit log hash chain), `notify preview|test` (Slack notification sample), `probe readyz|healthz` (container health check; the runtime image has no shell).

Admin UI (`/admin/`): React + Tailwind in `web/admin/`. Build with `npm ci && npm run build`; the `dist/` output is copied into `internal/admin/static/` (build artifacts are not committed — the Docker build regenerates them).

Semantic-judgment accuracy changes (prompts, judgment logic) require re-running the 182-sentence benchmark in `docs/internal/eval/sem/` and reporting misses/false-positives/pending counts in the PR.

## Architecture

Three-layer judgment pipeline in `internal/engine`, merged worst-of:

1. **Structural checks** (`engine/structural`) — deterministic, in-code inspection of `llm_output.tool_calls[]`: tool allowlists, recipient domains, amount limits, roles, SQL read-only checks. Rules come from `rules.tools`.
2. **Pattern detection** (`engine/pattern`) — regex/validation for Japanese PII (My Number, credit card, phone, postal code, bank account). Rules come from `rules/jp_pii`.
3. **Semantic judgment** (`engine/semantic`) — optional local-LLM addon (llama.cpp inference server via `engine/llm`). User-written Japanese business rules plus an input-safety guard (`rules/safety`).

Invariants that must never be broken:
- **Semantic judgment can only raise severity, never relax a deterministic result.**
- **Semantic failure fails safe**: the policy's `engine.fallback_decision` (default `HUMAN_REVIEW`) applies; low confidence also becomes `HUMAN_REVIEW`.
- **Rule IDs and reason strings are a stable contract** — verdicts must stay explainable by rule ID.
- **Semantic rules enabled without the addon must refuse startup.**

### Extension registry

`engine.Registry` is the single extension point. Rule packs (`engine.Pack` — `jp_pii.Pack`, `tools.Pack`, `safety.Pack`) register detectors, structural checks, and semantic judges. Registration happens **only** explicitly in `cmd/kekkai/main.go` (`buildRegistry`) — no `init()`-based implicit registration.

### Package map (`internal/`)

- `api/` — HTTP handlers: `/v1/evaluate`, `/v1/reviews/*`, Slack interactions, admin endpoints
- `hitl/` — human-in-the-loop: approval records, TTL sweeper, Slack notification queue (batched, masked summaries only)
- `audit/` — hash-chained audit log (async queue, drained on shutdown); never stores raw detected PII
- `store/` — SQLite (pure-Go `modernc.org/sqlite`, no CGO) with `migrations/`
- `httpx/` — API key sets, rate limiting, request size limits, outbound URL validation (SSRF protection)
- `callback/` — signed webhook on approval decisions
- `config/` — all env vars (`KEKKAI_*`, see `config/env.go`) and `guard_policy.yaml` loading/validation
- `admin/` — embedded admin UI (serves `internal/admin/static/`)
- `ids/` — evaluation/review ID and request-hash generation

### Wiring

`cmd/kekkai/main.go` (`serve`) assembles everything: config → registry → policy → store → metrics → audit → engine → HITL service → notifier → API server. Background goroutines (audit writer, notifier, sweeper, addon warming) run on a shared context and drain gracefully on SIGTERM/SIGINT. `run()` takes a `getenv` func for testability.

### Policy & config

Everything is configured via env vars plus a single `guard_policy.yaml` (versioned via `version:`). **Breaking changes to existing policy keys require a new policy `version` — existing policies must keep working.** Two key roles: evaluator keys (`KEKKAI_EVALUATOR_KEYS`) can submit/cancel reviews; approver keys (`KEKKAI_APPROVER_KEYS`) can approve/reject. Approval is bound to `request_hash` — changed content requires a new review.

## Conventions

- Code comments and all documentation (`docs/`, README) are written in **Japanese**; keep the existing tone.
- Action rollout policy for new rules: start with `log`, raise to `review`, then `block` only after false positives are proven harmless. New built-in detections must default to `log`.
- Security vulnerabilities are never reported via public Issues — use `.github/SECURITY.md`.
- Runtime is a distroless, non-root container; keep the build CGO-free and the binary static.
