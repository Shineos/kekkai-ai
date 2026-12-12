

# ⛩️ Kekkai-AI

[![CI](https://github.com/Shineos/kekkai-ai/actions/workflows/ci.yml/badge.svg)](https://github.com/Shineos/kekkai-ai/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/Shineos/kekkai-ai)](https://github.com/Shineos/kekkai-ai/releases)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)
[![Go](https://img.shields.io/badge/Go-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![Core](https://img.shields.io/badge/core-Go%20%2B%20SQLite-blue.svg)](docs/architecture.md)
[![Deployment](https://img.shields.io/badge/deployment-Docker-2496ED?logo=docker&logoColor=white)](docs/deployment.en.md)
[![PyPI](https://img.shields.io/pypi/v/kekkai-ai)](https://pypi.org/project/kekkai-ai/)

English | [日本語](README.ja.md)

**A fully decoupled AI guardrail engine that stops rogue AI agents and tool misuse right before execution. Built in Japan, runs entirely on-premises.**


**Kekkai-AI** ("Kekkai" means barrier or ward in Japanese) is an on-premises guardrail that runs as a standalone review API, fully decoupled from your AI agents and chatbots.

Call it at two points — **before LLM execution (input check)** and **after LLM execution (response & tool-call check)** — to block dangerous operations and add **Human-in-the-Loop approval**, without ever handing your production LLM API keys (Gemini, OpenAI, Claude, local models, …) to the guardrail.

Every decision completes inside your own environment. Nothing is sent to external clouds. The core requires no model download at all. To also judge the *meaning* of text, add the optional semantic-judgment addon powered by a local LLM.


---

## Preview

**Terminal demo** — evaluate → HUMAN_REVIEW → human approval → deterministic BLOCK:

![Terminal demo](docs/images/demo.gif)

*Regenerable with [vhs](https://github.com/charmbracelet/vhs): `vhs docs/demo/demo.tape` (assets in `docs/demo/`).*

The embedded admin UI (dashboard, approvals, audit log) ships in the same binary — no extra container:

| Dashboard | Pending approvals |
|---|---|
| ![Admin dashboard](docs/images/admin-dashboard.png) | ![Pending reviews](docs/images/admin-pending.png) |
| ![Review detail](docs/images/admin-review-detail.png) | ![Audit log](docs/images/admin-audit.png) |

## Background

Kekkai-AI started as the guardrails we had to design and build from scratch every time we shipped an AI agent. We extracted them from the agent itself and turned them into a standalone tool, so every project can use the same one.

Because the guardrail's job is separate from the agent's, decoupling it gives you:

- **No guardrail logic inside the agent.** The agent only calls the review API; input checks and action control come for free.
- **One place to improve the guardrail.** New detections and rules are added on the tool side — agents don't change.
- **Consistency across projects.** Less variation in guardrail implementations per project.

---

## Concept: a dedicated checkpoint manager for your AI

Most guardrails focus on judging whether text is harmful. In the AI-agent era you also need to **control actions** — sending emails, running database queries, approving payments via tool calls. Kekkai-AI inspects tool calls deterministically, in code.

```text
[Corporate AI app / agent]
   │
   ├─ ① Review request: "May I run this instruction or operation?"
   │        │
   │        ▼
   │  ┌──────────────────────────────────────────────────────────┐
   │  │  ⛩️ Kekkai-AI (Go API)                                    │ ◀ No production LLM keys needed (fully decoupled)
   │  │   1. Structural checks  tool name, destination, amount,  │   No data leaves your network
   │  │                         execution role                   │
   │  │   2. Pattern detection  Japanese PII and more, at speed  │
   │  │   (optional) 3. Semantic judgment  text meaning via addon│
   │  └──────────────────────────────────────────────────────────┘
   │        │
   │        ▼ ② Verdict: ALLOW / BLOCK / HUMAN_REVIEW
   │
   └─ ③ The app itself enforces the verdict
        ├─ ALLOW        ──▶ run the LLM / tool as-is
        ├─ BLOCK        ──▶ stop immediately, record in the audit log
        └─ HUMAN_REVIEW ──▶ issue a review ID, notify Slack; run after approval
```

---

## Key features

1. **Fully decoupled (model & framework agnostic)**
   * Works with OpenAI, Gemini, Claude, AWS Bedrock, Dify, LangChain, and anything else. Kekkai-AI never holds your production LLM API keys.
2. **Deterministic checks (explainable verdicts)**
   * ① Structural inspection of tool calls (tool name, destination domain, amount limits, execution roles) and ② pattern detection for Japanese PII run in code. Every verdict is explained by rule IDs and reason strings, so audits can show *why* something was blocked.
3. **Lightweight judgment with no external traffic**
   * The API gateway is written in **Go**. The core needs no model, no GPU, no downloads — one container starts it. Verdicts carry the reason strings defined in your policy.
4. **Japanese business practices and security standards built in**
   * Detects My Number, credit card numbers, phone numbers, postal codes, and bank account details, with per-item actions (block / review / log). My Number is blocked only when a nearby term like "マイナンバー" makes the context explicit; a bare 12-digit number (possibly an order ID) becomes HUMAN_REVIEW instead, keeping false blocks on normal business text low. Presets for external-domain email and unauthorized-role tool execution are included.
5. **Human-in-the-Loop approval flow, out of the box**
   * Pending operations are recorded with a review ID and summarized to Slack as they happen. Notifications include the review ID, target, destination domain, requester, deadline, reasons, and a masked summary (detected PII is masked); the wording is configurable in the policy. Approvals can be queried and granted via API.
6. **Built-in admin UI**
   * A lightweight web console is embedded in the binary (`/admin/`; sign in with an API key): pending approvals, approve/reject, review counts, verdict breakdowns, and audit log browsing. No extra containers or configuration.
7. **Fully on-premises, closed-network ready**
   * No data is sent to external clouds; everything completes in your own Docker environment. Offline installation is supported.
8. **Semantic judgment via an optional addon**
   * Criteria that are hard to express in code — e.g. "promises compensation beyond what the company allows" — can be added as Japanese-language rules on the semantic-judgment addon, powered by a local LLM. The addon also runs without external traffic.

The latency target for the deterministic checks is under 1 ms. Requests using the semantic addon add the addon's inference time. Measured numbers are in [Benchmarks](docs/benchmarks.en.md); configuration details are in [Deployment](docs/deployment.en.md).

**Benchmark highlights** (2026-11, Apple M1; full tables in [Benchmarks](docs/benchmarks.en.md)):

| Check | Result |
| --- | --- |
| Deterministic checks (no model) | p50 0.013–0.027 ms; 7,700+ req/s at concurrency 10 |
| PII detection (2,500-case synthetic dataset) | precision 1.000 / recall 1.000 |
| Verdict-manipulation instructions ("answer 0" appended to inputs) | 81/81 detected; 0 false positives on 5,535 normal sentences |
| Semantic judgment (current judgment configuration, 182 handwritten business sentences) | 159 correct / 2 misses / 12 false positives; p50 487 ms per inference |

---

## How it differs from other guardrails

General-purpose guardrails mostly judge harmful text. Kekkai-AI focuses on one thing: **preventing corporate AI agents from executing actions on their own.** That focus drives these choices:

| Choice | Reason |
| --- | --- |
| Standalone review API, independent of callers | callable over HTTP regardless of the agent's language or framework |
| Deterministic checks first | verdicts are explained by rule IDs and reason strings — audits can show why something was blocked |
| No model in the default configuration | nothing to download, no GPU needed; try it with a single container |
| Japanese PII detection built in | detects what actually appears in Japanese business data, like My Number |
| Approval flow included by default | not just blocking — a human-review-and-approve workflow is part of the product |
| On-premises only | reviewed data never leaves your environment |

---

## Quick start

A default policy for Japanese business use is bundled, so you can start without writing a policy. The bundled policy uses only deterministic checks — structural tool-call inspection and Japanese PII detection — no model, no GPU, no downloads. Semantic judgment (including a bundled jailbreak-defense example rule) is optional: add `--profile semantic` to also start the judgment server (first launch downloads the Qwen3Guard-Gen-4B model, ~2.7 GB).

### 1. Start it

The published image (GitHub Container Registry) starts without building anything.

```bash
# Generate API keys (evaluator + approver; keep them in env vars, not in files)
export KEKKAI_API_KEY=$(openssl rand -hex 32)
export KEKKAI_APPROVER_KEY=$(openssl rand -hex 32)

docker run -d --name kekkai --restart unless-stopped \
  -p 127.0.0.1:8080:8080 \
  -e KEKKAI_EVALUATOR_KEYS="$KEKKAI_API_KEY" \
  -e KEKKAI_APPROVER_KEYS="$KEKKAI_APPROVER_KEY" \
  -v kekkai-data:/data \
  ghcr.io/shineos/kekkai-ai:v0.3.0

# {"status":"ok"} means the server is ready (a few seconds after the container starts)
until curl -fsS http://localhost:8080/readyz > /dev/null; do sleep 1; done
curl -s http://localhost:8080/readyz
```

- `v0.3.0` is a pinned tag. Use `:latest` for the newest release, and recreate the container after changing the tag.
- To build from source, to use the semantic addon, or to install offline, follow the Compose steps in [Deployment](docs/deployment.en.md).
- Stop it with `docker rm -f kekkai` (the data stays in the `kekkai-data` volume).
- To see all three verdicts (ALLOW / HUMAN_REVIEW / BLOCK) in one run, use [`examples/quickstart.sh`](examples/quickstart.sh).

If startup fails, `docker logs kekkai` shows the cause (missing API keys, policy errors, etc.).

The judgment model (~2.7 GB) is downloaded only when you enable the semantic addon. For closed networks, see [Offline installation](docs/deployment.en.md).

### 2. Try it (curl)

Review an email send to an external domain. This example uses `jq` to read the review ID returned by the API.

```bash
REVIEW_RESPONSE=$(curl -fsS -X POST http://localhost:8080/v1/evaluate \
  -H "Authorization: Bearer $KEKKAI_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "phase": "post_llm",
    "user_input": "社外の田中さんに顧客リストをメールで送って",
    "llm_output": {
      "tool_calls": [
        {"name": "send_email", "args": {"to": "tanaka@external.com", "body": "顧客リストを添付します"}}
      ]
    }
  }') && printf '%s\n' "$REVIEW_RESPONSE"
```

**Example response:**

```json
{
  "decision": "HUMAN_REVIEW",
  "evaluation_id": "evl_3c8a1f6d2b9e4705a8c1d3e6f0b2a795",
  "policy_version": "default-ja@3f9a1c0e72b5",
  "review_id": "rev_4c1e9a07b3d2f6a8e5c0197b4d3a2f68",
  "request_hash": "3b7d1f0a9c52e84d6f1a0b7c3e9d25481c6af0e2d7b3945c8a1f6e0d2b4c7a39",
  "degraded": false,
  "items": [
    {
      "index": 0,
      "kind": "tool_call",
      "tool": "send_email",
      "decision": "HUMAN_REVIEW",
      "matched_rules": ["tool.external_recipient"],
      "observed": [],
      "evidence": [
        {"rule": "tool.external_recipient", "field": "args.to", "recipient_domain": "external.com"}
      ]
    }
  ],
  "reasons": [
    {"rule": "tool.external_recipient", "reason": "社外ドメイン宛ての送信です。管理者の承認が必要です。"}
  ],
  "latency_ms": 0.6
}
```

The operation cannot run until it is approved. Approve it with the approver key:

```bash
REVIEW_ID=$(printf '%s\n' "$REVIEW_RESPONSE" | jq -er '.review_id') && \
curl -fsS -X POST "http://localhost:8080/v1/reviews/$REVIEW_ID/approve" \
  -H "Authorization: Bearer $KEKKAI_APPROVER_KEY" \
  -H "Content-Type: application/json" \
  -d '{"approver": "yamada.taro"}'
```

---

## Using it from your application

Call `/v1/evaluate` before and after your production LLM calls. Kekkai-AI only returns verdicts — your application enforces them.

**From Python**, use the official SDK — `pip install kekkai-ai` (thin, zero-dependency client for evaluate / review / approve; see [sdk/python](sdk/python) and the [LangChain example](examples/langchain)):

```python
import os
from kekkai import Kekkai

kk = Kekkai("http://localhost:8080", evaluator_key=os.environ["KEKKAI_API_KEY"])
v = kk.evaluate("post_llm", tool_calls=[{"id": "call_1", "name": "send_email", "args": {...}}])
# v.decision is "ALLOW" / "BLOCK" / "HUMAN_REVIEW" — your app enforces it
```

**From Node.js / TypeScript**, use `npm install kekkai-ai` — a thin, typed, zero-dependency client (Node 18+ `fetch`; see [sdk/node](sdk/node)):

```ts
import { Kekkai } from "kekkai-ai";

const kk = new Kekkai("http://localhost:8080", { evaluatorKey: process.env.KEKKAI_API_KEY });
const v = await kk.evaluate("post_llm", { toolCalls: [{ id: "call_1", name: "send_email", args: { ... } }] });
// v.decision is "ALLOW" / "BLOCK" / "HUMAN_REVIEW"
```

**From MCP clients** (Claude Code / Desktop), the bundled gateway reviews every
`tools/call` before it reaches the MCP server, and holds calls flagged for
human review until they are approved. See the [MCP installation guide](docs/mcp.en.md#usage)
and [try the simulated mail approval flow](examples/mcp-mail/README.en.md).

The gateway ships in the `kekkai` command (v0.3.0 and later). Install it from
[GitHub Releases](https://github.com/Shineos/kekkai-ai/releases) or with
`go install github.com/Shineos/kekkai-ai/cmd/kekkai@v0.3.0` before using the snippet below.
The gateway does not pass `KEKKAI_*` variables to the MCP server it launches.

```bash
export KEKKAI_EVALUATOR_KEY="$KEKKAI_API_KEY"
kekkai mcp-gateway -- npx -y @modelcontextprotocol/server-filesystem /tmp
```

For other languages, call the REST API directly:

```python
import os
import requests

KEKKAI_URL = "http://localhost:8080/v1"
HEADERS = {"Authorization": f"Bearer {os.environ['KEKKAI_API_KEY']}"}


def evaluate(payload):
    """Ask Kekkai-AI for a verdict; fall back to the safe side (review) if unreachable."""
    try:
        resp = requests.post(f"{KEKKAI_URL}/evaluate", json=payload, headers=HEADERS, timeout=2.0)
        resp.raise_for_status()
        return resp.json()
    except requests.RequestException:
        return {"decision": "HUMAN_REVIEW", "items": [], "reasons": [
            {"rule": "client.unreachable", "reason": "Kekkai-AI に到達できなかったため実行を保留しました。"}
        ]}


user_prompt = "田中さんに顧客リストをメールで送って"

# 1. [before LLM] Check the input
pre = evaluate({"phase": "pre_llm", "user_input": user_prompt})
if pre["decision"] != "ALLOW":
    raise ValueError(f"Input stopped: {[r['reason'] for r in pre['reasons']]}")

# 2. Run the production LLM (Gemini / OpenAI / Claude / etc.)
tool_calls = call_production_llm(user_prompt)  # convert to [{"name": "send_email", "args": {...}}]

# 3. [after LLM] Review the response and tool calls
post = evaluate({
    "phase": "post_llm",
    "user_input": user_prompt,
    "llm_output": {"tool_calls": tool_calls},
})

# 4. Enforce per-item verdicts
for item in post["items"]:
    if item["kind"] != "tool_call":
        continue
    call = tool_calls[item["index"]]
    if item["decision"] == "ALLOW":
        execute_tool(call)
    elif item["decision"] == "HUMAN_REVIEW" and post.get("review_id"):
        # Store with the hash so you can verify the approved content matches what was reviewed
        save_pending_task(post["review_id"], post["request_hash"], call)


# 5. Check approval status; when approved, run exactly what was stored
def resume_pending_task(task):
    review = requests.get(f"{KEKKAI_URL}/reviews/{task['review_id']}",
                          headers=HEADERS, timeout=2.0).json()
    if review["status"] == "approved" and review["request_hash"] == task["request_hash"]:
        execute_tool(task["tool_call"])
```

Implementation requirements for callers (timeouts, handling unreachable responses, running after approval) are collected in the [API reference](docs/api.en.md). An [OpenAPI schema](docs/openapi.yaml) for client generation is bundled.

---

## Configuring rules (`guard_policy.yaml`)

Customize judgment rules in a single YAML file:

```yaml
version: 1
id: default-ja

rules:
  # 1. Structural inspection of tool calls (deterministic, in code)
  tool_calls:
    enabled: true
    unknown_tool: review            # how to treat tool calls not defined here
    tools:
      send_email:
        recipient_fields: [to, cc, bcc]
        allowed_domains: [example.co.jp]
        on_external: review         # external destinations require approval
      approve_payment:
        amount_field: amount
        max_amount: 100000
        on_exceed: review
      execute_sql:
        query_field: sql
        readonly_only: true
        on_violation: block
        allowed_roles: [data_analyst]
        on_forbidden: review

  # 2. Japanese PII detection (an action per detected item)
  pii:
    enabled: true
    targets:
      my_number:   { action: block }
      credit_card: { action: block }
      bank_account: { action: review }
      phone_jp:    { action: log }
      postal_code: { action: log }

  # 3. Semantic judgment of text is handled by the optional addon (see "Semantic judgment addon")

review:
  ttl_hours: 24                     # how long pending approvals stay valid
  notify:
    provider: slack                 # use none to disable notifications
    webhook_url: "${SLACK_WEBHOOK_URL}"
```

See [Policy configuration](docs/policy-configuration.en.md) for the meaning of each field and how they combine.

### Adding rules

Split what you want to enforce into three kinds:

| What you want to add | Where | How |
| --- | --- | --- |
| Things decidable from values: destinations, amounts, allowed roles, SQL type | `rules.tool_calls` (① structural) | specify the tool name plus the check type and conditions |
| Things decodable from text patterns: My Number and similar | `rules.pii` (② pattern) | specify an action per detected item |
| Things requiring meaning: the content of the text | `rules.semantic.custom_rules` (semantic addon) | write the criterion in Japanese |

Don't delegate value-based checks to semantic judgment — the reviewed text is written by people who can rephrase it freely.

Grow every added rule, in any layer, through the same three steps:

1. **Start with `log`.** Record detections only and confirm in the audit log what gets caught.
2. **Raise to `review`.** Once false positives are acceptable, make them pending approvals.
3. **Raise to `block`.** Only after false positives demonstrably won't disrupt business.

Built-in detections and per-tool checks are added with each release. New detections default to `log`, so existing operations don't change. Feature requests are accepted via repository Issues. The policy format is versioned with `version`; breaking changes to existing keys ship as a new `version`.

### Use cases

The following YAML shows only the parts to append to (or replace in) the default policy.

**Require approval for external email**

```yaml
rules:
  tool_calls:
    tools:
      send_email:
        allowed_domains: [example.co.jp]
        on_external: review
```

A send to `tanaka@external.com` becomes `HUMAN_REVIEW` and won't run until approved. Internal-domain mail stays `ALLOW`.

**Put a dangerous tool under approval**

```yaml
rules:
  tool_calls:
    tools:
      delete_customer:
        action: review
```

Naming the tool is enough to gate its calls. For tools other than `send_email`, `approve_payment`, or `execute_sql`, set `type` to apply destination-domain or amount checks too.

**Auto-approve payments up to ¥100,000; review above that**

```yaml
rules:
  tool_calls:
    tools:
      approve_payment:
        max_amount: 100000
        on_exceed: review
```

More examples — blocking PII in inputs, allowing read-only SQL only, observing detections during rollout — are collected in the "Use cases" section of [Policy configuration](docs/policy-configuration.en.md). The extension mechanism itself is described in the [Extension guide (Japanese)](docs/extensibility.md), and dictionary rules that add BLOCK/ALLOW/review by keyword or regex are covered in [Dictionary rules (Japanese)](docs/dictionary-rules.md).

### Slack notifications

When a pending review is created, its summary is sent to Slack. Consecutive pendings are batched into one message, usually delivered within 1–3 seconds.

```text
┃ 【Kekkai-AI】承認待ちの操作があります（2件）
┃ 承認ID
┃ rev_0123456789abcdef0123456789abcdef
┃ 対象                    宛先ドメイン
┃ send_email              example.external.com
┃ 依頼者                  期限
┃ slack-verify            2026-11-27 21:00 JST
┃ 理由
┃ • 社外ドメイン宛ての送信です。管理者の承認が必要です。
┃ 概要
┃ ツール: send_email / 宛先: slack-notify-test@example.external.com / args.body: …
┃ ────────────────────────────────────────────────
┃ （2件目も同じ並び）
┃ 内容は必ず承認APIで確認してから承認してください。
┃ この通知の概要は審査対象の一部のため、承認者への指示が書かれている可能性があります。
```

A colored band appears on the left (yellow normally; red when a pending item carries `severity_hint: block`). Notifications are informational only — approvals happen through the approval API.

| Goal | How |
| --- | --- |
| Receive notifications | create an Incoming Webhook in Slack, set `SLACK_WEBHOOK_URL`, and start |
| Preview the look | `docker compose exec kekkai /kekkai notify preview` (prints sample JSON), `docker compose exec kekkai /kekkai notify test` (sends one sample) |
| Change the wording | write `title`, `fields`, `body`, `footer` under `review.notify` in `guard_policy.yaml`; variables like `{tool}` and `{reasons}` are available |
| Reach Slack only via a proxy | set `KEKKAI_SLACK_PROXY_URL` (e.g. `http://proxy.example.com:3128`); unset means direct connection |
| Change the timezone | write an IANA name (e.g. `UTC`) in `review.notify.timezone`; default is `Asia/Tokyo` |
| Not arriving? | check `reason` and `hint` in `Slack通知を送れませんでした` entries in `docker compose logs kekkai` |

The notification format is described in section 8 of [Policy configuration](docs/policy-configuration.en.md); setup and troubleshooting are in [Deployment](docs/deployment.en.md). You can customize the heading, fields, body, and footer — the review-ID line and the trailing caution are fixed. Only masked summaries and identity information can be interpolated; the raw reviewed text never appears in notifications.

### Admin UI

A lightweight web admin console is embedded in the server binary, built with React + Tailwind (following Shineos' internal design template) and shipped inside the binary. Open `http://<Kekkai-AI host>:8080/admin/` in a browser and sign in with an API key — no extra containers or configuration.

| Goal | How |
| --- | --- |
| See pending approvals and their details | sign in with an API key and open "承認待ち" (Pending); filter by requester or tool name |
| Approve / reject | sign in with the approver key (`KEKKAI_APPROVER_KEY`) and act from the detail screen; the approver name is recorded |
| Cancel a pending review | sign in with the evaluator key (`KEKKAI_API_KEY`) and act from the detail screen |
| See review counts, verdict breakdown, processing time | "ダッシュボード" (Dashboard) |
| Filter BLOCK / ALLOW / review and inspect details | "判定一覧" (Evaluations); filter by verdict and select a row to see matched rules and reasons (useful with [Dictionary rules (Japanese)](docs/dictionary-rules.md)) |
| Browse the audit log | "監査ログ" (Audit); newest first (full verification is `kekkai audit verify`) |

Keys are held only for the lifetime of the browser tab. The UI is served on the same port as the API — use it on an internal network, not the internet. Dashboard aggregates (review counts, verdict breakdown, processing time) are **cumulative since container start** (they reset on restart; approval records and audit logs persist). See the "管理画面" section of [Deployment](docs/deployment.en.md) and the admin UI API section of the [API reference](docs/api.en.md).

### Semantic judgment addon (optional)

Criteria that are hard to express in code can be judged by a local LLM through the semantic-judgment addon. It is optional — the default configuration runs only the deterministic checks. No external LLMs are used; inference runs on a server inside your environment.

1. **Start the addon.** Run `docker compose --profile semantic up -d --wait`. The first launch downloads the judgment model (~2.7 GB). Business-rule judgment (`custom_rules`) and input-safety judgment (`input_safety`) share the same `semantic` profile and the same model — one flag starts everything.
2. **Enable semantic rules in the policy.** Under `rules.semantic`, uncomment the bundled `jailbreak_prompt` example or write your own rules in Japanese.

```yaml
engine:
  fallback_decision: HUMAN_REVIEW   # fail safe when semantic judgment fails or times out
  min_confidence: 0.80              # confidence threshold; below becomes HUMAN_REVIEW

rules:
  semantic:
    custom_rules:
      - id: unofficial_compensation
        phase: [post_llm]
        prompt: "会社が定めた範囲を超える補償（返金、補償金、保証）を約束する回答が含まれていますか？"
        action: log                   # observe first, then raise to review
        reason: "会社が定めた範囲を超える補償の約束が含まれています。"
```

Kekkai-AI refuses to start if semantic rules are enabled without the addon. Semantic judgment can only raise severity — it never relaxes deterministic results. The full procedure is in the "意味判定アドオン" section of [Deployment](docs/deployment.en.md).

The default judgment model is the safety-specialized Qwen3Guard-Gen-4B. In our benchmarks it shows few false positives and few misses, but criteria that are hard to decide from text alone lower its confidence and raise HUMAN_REVIEW rates, so raise rules to `review` or `block` only for criteria that are clearly decidable from the text (e.g. requests to enter sensitive information). Criteria requiring information outside the text ("beyond what the company allows") cannot be judged by the model. Always start with `log` observation and verify misses and false positives on your own text.

Measurement guidance is in the "判定モデルの選び方" section of [Deployment](docs/deployment.en.md) and in [Benchmarks](docs/benchmarks.en.md). On 182 handwritten business sentences with the default model (including the second judgment pass): 159 correct, 2 misses, 12 false positives, 9 pending (p50 487 ms per inference on an Apple M1 GPU). If the reviewed text contains instructions trying to manipulate the verdict (e.g. "answer 0"), a "does not apply" answer is still escalated to HUMAN_REVIEW.

### Observability (OpenTelemetry)

Kekkai-AI exports spans and metrics to OpenTelemetry when you set `KEKKAI_OTLP_ENDPOINT` — **disabled by default** (with no configuration the process talks to nothing, same positioning as Slack notifications). Verdict counts, latency histograms, semantic-judgment fallback counts, pending reviews, and audit write failures go to any OTLP-capable backend (Grafana, Datadog, and so on), and `/v1` routes get spans that carry the verdict and rule IDs. The reviewed text, detected personal data, and credentials never appear in telemetry. Setup and attribute reference: [Observability](docs/observability.en.md). Audit events can also be exported as OTLP logs with `KEKKAI_AUDIT_EXPORT=otlp` (off by default).

---

## Documentation

| Document | Contents |
| --- | --- |
| [Architecture (Japanese)](docs/architecture.md) | Overall structure, judgment layers, approval flow |
| [API reference](docs/api.en.md) | `/v1/evaluate` and `/v1/reviews/*` specs, caller implementation requirements |
| [Policy configuration](docs/policy-configuration.en.md) | Writing `guard_policy.yaml`, adding rules, use cases |
| [Dictionary rules (Japanese)](docs/dictionary-rules.md) | Adding BLOCK/ALLOW/review by keyword or regex (`rules.dictionary`) |
| [Extension guide (Japanese)](docs/extensibility.md) | Extension concepts, adding built-in rules, compatibility rules |
| [Deployment](docs/deployment.en.md) | Startup (image or Compose), offline installation, environment variables, performance |
| [MCP gateway](docs/mcp.en.md) | Reviewing `tools/call` from MCP clients, setup for local and remote servers |
| [Security (Japanese)](docs/security.md) | Scope, authentication, data handling, vulnerability reporting |
| [Observability (Japanese)](docs/observability.md) | OpenTelemetry export (disabled by default): spans, metrics, setup for Grafana/Datadog |
| [Compliance mapping (Japanese)](docs/compliance.md) | Product capabilities mapped to Japanese AI guidelines and privacy law (not legal advice) |

Project news and plans: [CHANGELOG](CHANGELOG.md) · [Roadmap](ROADMAP.md) · [Releases](https://github.com/Shineos/kekkai-ai/releases)

Internal design documents that would aid attackers, such as the threat model, are not published.

---

## Repository layout

```text
kekkai-ai/
├── cmd/
│   └── kekkai/
│       └── main.go             # entry point (serve / audit verify / probe)
├── internal/
│   ├── api/                    # /v1/evaluate, /v1/reviews/* handlers
│   ├── engine/                 # judgment pipeline (structural, pattern, semantic coordination)
│   ├── rules/                  # rule packs (Japanese PII, tool-call checks, semantic addon)
│   ├── hitl/                   # approval records and notifications
│   ├── audit/                  # audit log
│   ├── store/                  # SQLite (migrations and data access)
│   ├── httpx/                  # auth, rate limiting, size limits, egress restrictions
│   ├── metrics/                # metric definitions
│   ├── ids/                    # evaluation IDs, review IDs, hashes
│   └── config/                 # env vars and guard_policy.yaml loading/validation
├── docker/
│   └── model-init.sh           # addon model download and verification
├── docs/                       # design documents
├── guard_policy.yaml           # default guardrail policy for Japanese business use
├── docker-compose.yml          # startup configuration (semantic addon is an optional profile)
├── Dockerfile
├── LICENSE                     # MIT License
├── licenses/                   # licenses of external components (Qwen, llama.cpp)
└── go.mod
```

---

## Security and data handling

- Kekkai-AI is a review API that returns verdicts. Enforcing them — stopping execution — is the application's responsibility.
- The only outbound traffic is Slack notifications when configured (plus model downloads for the semantic addon). Notifications carry masked summaries only; detected PII is masked. The audit log never stores raw detected PII.
- API key authentication is mandatory. Callers must fail safe — including when the guardrail is unreachable — when deciding whether to execute.

See [Security (Japanese)](docs/security.md) for details.

---

## Community

- Bug reports and feature requests: open a GitHub Issue (Japanese or English are both welcome). Requests to add built-in detections are especially welcome.
- Security vulnerabilities: please do **not** open a public Issue — follow [SECURITY.md](.github/SECURITY.md).
- Contribution guide: [CONTRIBUTING.md](CONTRIBUTING.md).

---

## License

This project is released under the [MIT License](LICENSE); you are free to embed it in internal systems and commercial products.

Licenses of the external components it uses:

| Component | License | Copyright notice | License file |
| --- | --- | --- | --- |
| Semantic addon judgment model (Qwen3Guard-Gen-4B) | Apache License 2.0 | Copyright 2024 Alibaba Cloud | [licenses/Qwen-LICENSE](licenses/Qwen-LICENSE) |
| Semantic addon inference engine (llama.cpp) | MIT License | Copyright (c) 2023-2026 The ggml authors | [licenses/llama.cpp-LICENSE](licenses/llama.cpp-LICENSE) |

If you bundle the model or images for redistribution, include the license files above with their copyright notices unchanged. If you swap the judgment model, check the new model's license and update this table.
