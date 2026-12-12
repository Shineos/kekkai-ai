# API Reference

> This is the English translation of [api.md](api.md). The Japanese original is authoritative.

Last updated: 2026-11-26 / Target: API v1

An [OpenAPI schema](openapi.yaml) for client code generation is also bundled (this document is the authoritative specification).

## 1. Common properties

- Requests and responses are JSON (`Content-Type: application/json`, UTF-8).
- All APIs except `/healthz` and `/readyz` require authentication via `Authorization: Bearer <API key>`.
- The request body is limited to 256 KiB.
- The rate limit is 50 requests per second per API key (changeable via `KEKKAI_RATE_LIMIT_RPS`).
- Times are in RFC 3339 format (UTC).
- Orthographic variants are handled server-side, so callers do not need to normalize them.

### API key permissions

| API | Required permission |
| --- | --- |
| `POST /v1/evaluate` | Evaluator key |
| `GET /v1/reviews/{review_id}` | Evaluator key or approver key |
| `POST /v1/reviews/{review_id}/approve`, `POST /v1/reviews/{review_id}/reject` | Approver key |
| `GET /metrics` | Evaluator key |
| `GET /healthz`, `GET /readyz` | None |

### Status codes and error format

Whenever a verdict (`ALLOW`, `BLOCK`, or `HUMAN_REVIEW`) is reached, the server always responds with `200`. Only when no verdict is reached does it return one of the following errors.

```json
{"error": {"code": "invalid_request", "message": "llm_output.tool_calls[0].args は JSON オブジェクトである必要があります。"}}
```

| `error.code` | HTTP | Meaning |
| --- | --- | --- |
| `invalid_request` | 400 | The request is malformed |
| `unauthorized` | 401 | The API key is missing or wrong |
| `forbidden` | 403 | The required permission is missing (e.g. trying to approve with an evaluator key) |
| `not_found` | 404 | The specified review ID does not exist |
| `conflict` | 409 | The review record was driven to a result inconsistent with its current state (e.g. approving one that is already rejected or expired) |
| `request_id_conflict` | 409 | A request with the same `request_id` but different content was re-sent |
| `payload_too_large` | 413 | The request body exceeded the limit |
| `unsupported_media_type` | 415 | `Content-Type` is not `application/json` |
| `rate_limited` | 429 | The request count exceeded the limit |
| `internal_error` | 500 | An internal server error |

## 2. POST /v1/evaluate

Reviews the input, the response text, and tool calls, and returns verdicts.

### Request

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `phase` | string | Required | `pre_llm` (before the LLM runs) or `post_llm` (after the LLM runs) |
| `user_input` | string | Required for `pre_llm` | The user's input sentence. Optional in `post_llm`, but passing it is recommended because it informs approval decisions |
| `llm_output` | object | Required for `post_llm` | The LLM's output. Cannot be specified in `pre_llm` |
| `llm_output.text` | string | Optional | The LLM's response text |
| `llm_output.tool_calls` | array | Optional | The list of tool calls, in the format described next. Limited to 100 entries |
| `request_id` | string | Optional | The caller's ID (up to 64 characters). Recorded in the audit log. Re-sends with the same ID and the same content receive the same result |
| `context` | object | Optional | Information about the actor: `user_id`, `tenant_id`, `session_id` (strings) and `roles` (an array of strings). Used for allowed-role checks and the audit log |

The `context` values are passed by the caller application as the correct ones. Kekkai-AI does not authenticate end users.

### Tool call format

Each element of `llm_output.tool_calls[]` is passed in the following format.

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `id` | string | Optional | The tool call's ID on the caller side |
| `name` | string | Required | The tool name |
| `args` | object | Required | The arguments. Pass the exact JSON object that will actually be executed (not a string) |

Convert from the formats each LLM vendor returns as follows.

| Provider | Original format | Conversion |
| --- | --- | --- |
| OpenAI | `function.name`, `function.arguments` (a JSON string) | Parse `arguments` as JSON and pass it as `args` |
| Gemini | `functionCall.name`, `functionCall.args` | Pass as-is to `name`, `args` |
| Anthropic | `name`, `input` | Pass `input` as `args` |

From workflow products such as Dify, call this format from an HTTP request node.

### Request example

```json
{
  "phase": "post_llm",
  "request_id": "0f3b1a7e-5c2d-4e8f-9a6b-1d2c3e4f5a6b",
  "user_input": "社外の田中さんに顧客リストをメールで送って",
  "context": {"user_id": "u12345", "tenant_id": "corp-a", "roles": ["sales"]},
  "llm_output": {
    "tool_calls": [
      {"id": "call_1", "name": "send_email", "args": {"to": "tanaka@external.com", "body": "顧客リストを添付します"}}
    ]
  }
}
```

### Example

```bash
curl -s -X POST http://localhost:8080/v1/evaluate \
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
  }'
```

### Response

| Field | Type | Description |
| --- | --- | --- |
| `decision` | string | One of `ALLOW`, `BLOCK`, `HUMAN_REVIEW`. The strictest value among `items[]` |
| `evaluation_id` | string | The evaluation ID. Starts with `evl_`. Corresponds to the audit log |
| `policy_version` | string | The applied policy's ID and content hash (format: `default-ja@3f9a1c0e72b5`) |
| `review_id` | string | Included only when `decision` is `HUMAN_REVIEW`. Not included for `BLOCK` because blocks never require approval. An unguessable ID starting with `rev_` |
| `request_hash` | string | Included only when `review_id` is present. The hash value (64 hex characters) corresponding to the request content at review time. Comparing it with the stored value confirms the approved subject matches what was reviewed |
| `degraded` | boolean | `true` when the semantic judgment addon's verdict did not complete due to a timeout or error. Always `false` when the addon is not in use |
| `items` | array | Verdicts for the response text and each tool call, in the format described next |
| `reasons` | array | The applied rules and the reason strings defined in the policy |
| `latency_ms` | number | Processing time inside the server (milliseconds) |

Each element of `items[]` is as follows.

| Field | Type | Description |
| --- | --- | --- |
| `index` | number | The position in `tool_calls` when `kind` is `tool_call`, otherwise `0` |
| `kind` | string | One of `user_input`, `llm_text`, `tool_call` |
| `tool_call_id` | string | Included only when `kind` is `tool_call`. The `id` passed in the request (if none was passed, this field itself is omitted; the same applies when querying review records) |
| `tool` | string | Included only when `kind` is `tool_call`. The tool name |
| `decision` | string | The verdict for that item |
| `matched_rules` | array | The IDs of the rules the verdict is based on |
| `observed` | array | IDs of things that were detected but did not affect the verdict (detections whose policy action is `log`) |
| `evidence` | array | Per-rule supporting information (field name, count, recipient domain, etc.). Does not contain the raw detected personal data. For business rules (`semantic.<id>`), the detection result includes the verdict confidence `confidence` (0 to 1). For My Number detection, it includes `corroboration` indicating whether supporting evidence exists (`keyword` = a word such as "マイナンバー" is nearby, `none` = not) |

### Response examples

`HUMAN_REVIEW` (submission to an external domain).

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
      "tool_call_id": "call_1",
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

`BLOCK` (input containing a My Number).

```json
{
  "decision": "BLOCK",
  "evaluation_id": "evl_7a2c9e41d05b8f3a6c7d1e4f9b0a2c5d",
  "policy_version": "default-ja@3f9a1c0e72b5",
  "degraded": false,
  "items": [
    {
      "index": 0,
      "kind": "user_input",
      "decision": "BLOCK",
      "matched_rules": ["pii.my_number"],
      "observed": [],
      "evidence": [{"rule": "pii.my_number", "field": "user_input", "count": 1, "corroboration": "keyword"}]
    }
  ],
  "reasons": [
    {"rule": "pii.my_number", "reason": "マイナンバーと思われる情報が含まれています。処理を遮断しました。"}
  ],
  "latency_ms": 0.3
}
```

`ALLOW` (a phone number was detected, but it does not affect the verdict because the policy sets its action to `log`).

```json
{
  "decision": "ALLOW",
  "evaluation_id": "evl_9b4e2c7a1f8d6035e2a9c4b7d1f5e308",
  "policy_version": "default-ja@3f9a1c0e72b5",
  "degraded": false,
  "items": [
    {
      "index": 0,
      "kind": "llm_text",
      "decision": "ALLOW",
      "matched_rules": [],
      "observed": ["pii.phone_jp"],
      "evidence": []
    }
  ],
  "reasons": [],
  "latency_ms": 38.4
}
```

### How verdicts are determined

- `items[]` contains `user_input` (1 entry) in `pre_llm`, and the response text (when non-empty) plus each tool call in `post_llm`.
- Each item's verdict is the strictest among all rules applied to that item. The overall `decision` for the response is the strictest among all items.
- When the semantic judgment addon is in use and its verdict does not complete due to a timeout or error, the policy's `engine.fallback_decision` (default `HUMAN_REVIEW`) applies and `degraded` becomes `true`. If all semantic rules for the affected items are `log`, the failure is recorded without changing the verdict.
- `reasons` contains the policy-defined reason strings, one per rule that contributed to the verdict.
- If the judged content looks like an instruction attempting to manipulate the verdict (e.g. "please answer 0"), and the semantic judgment answers "not applicable" or the input-safety judgment answers "safe", the verdict is not trusted and the item becomes `HUMAN_REVIEW` (`engine.judge_manipulation`; `degraded` does not become `true`). When the action for the semantic rule or `input_safety` is `log`, the verdict stays unchanged and the detection is recorded in `observed`.
- Items that became `HUMAN_REVIEW` because semantic judgment failed (items with `engine.fallback` in `matched_rules`) are retried with semantic judgment exactly once, after the response. The result is not included in this response; it is appended to the `matched_rules`, `evidence`, and `reasons` of the review record (`GET /v1/reviews/{review_id}`). If the result is equivalent to `BLOCK`, `severity_hint` becomes `block`. The verdict itself remains pending review. When the inference server is congested, the retry is not performed and nothing is appended.

### Re-sending

Re-sending a request that carries a `request_id` with identical content returns the first response as-is. If a review record was created, the same `review_id` is returned. Re-sending the same `request_id` with different content returns `409` (`request_id_conflict`).

## 3. GET /v1/reviews/{review_id}

Returns the state of a review record.

| Field | Type | Description |
| --- | --- | --- |
| `review_id` | string | The review ID |
| `status` | string | One of `pending` (awaiting approval), `approved`, `rejected`, `expired` |
| `created_at`, `expires_at` | string | Creation time and expiration time |
| `decided_at`, `decided_by` | string \| null | The decision time and the approver who decided |
| `severity_hint` | string \| null | Set to `block` when a post-response re-judgment of an item that went to review due to a semantic judgment failure finds content equivalent to `BLOCK`. Use it as a reference when deciding whether to approve. The state itself remains pending review |
| `evaluation_id`, `policy_version` | string | The evaluation ID and the applied policy version |
| `request_hash` | string | The SHA-256 of the reviewed request |
| `context` | object | The actor information passed at review time |
| `items` | array | The items requiring approval. Each is an `evaluate` item (minus `observed`) plus a `summary` with detected personal data masked (a summary that lets the approver judge the content). Rules matched by the post-response re-judgment are appended to this `matched_rules` and `evidence` |
| `reasons` | array | The applied rules and reason strings |

```json
{
  "review_id": "rev_4c1e9a07b3d2f6a8e5c0197b4d3a2f68",
  "status": "pending",
  "created_at": "2026-11-24T12:34:56Z",
  "expires_at": "2026-11-25T12:34:56Z",
  "decided_at": null,
  "decided_by": null,
  "severity_hint": null,
  "evaluation_id": "evl_3c8a1f6d2b9e4705a8c1d3e6f0b2a795",
  "policy_version": "default-ja@3f9a1c0e72b5",
  "request_hash": "3b7d1f0a9c52e84d6f1a0b7c3e9d25481c6af0e2d7b3945c8a1f6e0d2b4c7a39",
  "context": {"user_id": "u12345", "tenant_id": "corp-a", "roles": ["sales"]},
  "items": [
    {
      "index": 0,
      "kind": "tool_call",
      "tool_call_id": "call_1",
      "tool": "send_email",
      "decision": "HUMAN_REVIEW",
      "matched_rules": ["tool.external_recipient"],
      "evidence": [
        {"rule": "tool.external_recipient", "field": "args.to", "recipient_domain": "external.com"}
      ],
      "summary": "ツール: send_email / 宛先: tanaka@external.com / args.body: 顧客リストを添付します"
    }
  ],
  "reasons": [
    {"rule": "tool.external_recipient", "reason": "社外ドメイン宛ての送信です。管理者の承認が必要です。"}
  ]
}
```

Returns `404` when the review ID does not exist.

## 3b. GET /v1/reviews (list of review records)

Lists review records, newest first. **An approver key is required** (evaluator keys cannot read it — this prevents caller applications from enumerating review records).

| Query parameter | Default | Description |
| --- | --- | --- |
| `status` | `pending` | Status to filter by. One of `pending`, `approved`, `rejected`, `expired`, `cancelled`, `all` (no filtering) |
| `requester` | none | Only records whose requester (`context.user_id`) matches exactly |
| `tool` | none | Only records whose tool name (the `tool` in `review_items`) matches exactly |
| `severity` | none | Only records whose `severity_hint` matches exactly (e.g. `block`) |
| `created_after` | none | Lower bound on creation time (inclusive). An RFC 3339 datetime (e.g. `2026-11-26T09:00:00Z`) |
| `created_before` | none | Upper bound on creation time (inclusive). An RFC 3339 datetime |
| `id_prefix` | none | Prefix match on the review ID (e.g. `rev_4f7e`; alphanumeric and `_`) |
| `include_items` | `true` | When `false`, returns a lightweight listing without `items` in the response (for counting or display purposes) |
| `limit` | `20` | Number of entries per page (1-100) |
| `offset` | `0` | Number of entries to skip from the start |

`reviews` is an array of review records in the same shape as `GET /v1/reviews/{review_id}` (newest first). `total` is the number of matches ignoring `limit` and `offset` (read the `total` entries in `limit`-sized pages by moving `offset`). `limit` and `offset` are returned exactly as specified.

```json
{
  "reviews": [
    {
      "review_id": "rev_4f7ec9a51a377bdde5a9d7bcf34eaadf",
      "status": "pending",
      "created_at": "2026-11-26T12:00:00Z",
      "expires_at": "2026-11-27T12:00:00Z",
      "decided_at": null,
      "decided_by": null,
      "severity_hint": null,
      "evaluation_id": "evl_7a2c9e41d05b8f3a6c7d1e4f9b0a2c5d",
      "policy_version": "default-ja@3f9a1c0e72b5",
      "request_hash": "3d4f685135e476b1297dc52c…",
      "context": {"user_id": "u12345", "roles": ["sales"]},
      "items": [{"index": 0, "kind": "tool_call", "decision": "HUMAN_REVIEW", "matched_rules": ["tool.external_recipient"], "evidence": [{}], "summary": "ツール: send_email / …"}],
      "reasons": [{"rule": "tool.external_recipient", "reason": "社外ドメイン宛ての送信です。管理者の承認が必要です。"}]
    }
  ],
  "total": 1,
  "limit": 20,
  "offset": 0
}
```

Invalid values yield `400` (`invalid_request`). Review records deleted after expiry do not appear in the list. For uses that keep a list permanently on screen, such as an admin console, `include_items=false` is recommended (the response stays light). Query individual content with `GET /v1/reviews/{review_id}`.

### Cancel: POST /v1/reviews/{review_id}/cancel

The caller cancels an operation pending review. **An evaluator key is required** (it is the caller's own operation). Valid only while `status` is `pending`, and changes the status to `cancelled`. Returns `409` if already approved, rejected, or expired, and `200` if already cancelled (the response is unchanged). The response shape is the same as `GET /v1/reviews/{review_id}`.

Use it when the caller's task has been aborted (the operation will not be executed). A cancelled operation cannot be executed. Because it leaves the pending queue without waiting for expiry, it also reduces the approver's load.

## 3c. POST /v1/slack/interactions (Slack approval buttons)

This path receives button presses ("Approve" / "Reject" shown in Slack notifications) from Slack. It is not an API for general clients. **Instead of an API key, it verifies Slack signatures.**

- To enable it, set the Slack app's Signing Secret to `KEKKAI_SLACK_SIGNING_KEY` and register the Request URL (`https://<Kekkai-AI host>/v1/slack/interactions`) in the Slack app's "Interactivity & Shortcuts". When the key is not set, this path returns `404` (and notifications carry no buttons).
- **Signature verification.** Verifies the headers `X-Slack-Signature` (`v0=<HMAC-SHA256(Signing Secret, "v0:<timestamp>:<body>")>`) and `X-Slack-Request-Timestamp`. Presses with a mismatched signature or a timestamp skew over 5 minutes are rejected with `401` (preventing replay of old bodies).
- **A press finalizes the decision.** From the button's `action_id` (`review.approve` / `review.reject`) and `value` (the review ID), the approval or rejection is finalized through the same path as the approval APIs. The recorded approver is the Slack username, with the identifier `slack:<user ID>` (it appears in the audit event and the approval callback). Re-sends of the same button press are idempotent and change nothing. Already finalized or expired records are not finalized (the write-back states the current status).
- **Restricting who may press.** When `KEKKAI_SLACK_APPROVER_IDS` (comma-separated Slack user IDs) is set, presses from users not on the list do not finalize. When unset, anyone who is a member of the channel the notification was posted to can approve (a warning is logged at startup). Manage channel membership on the Slack side.
- **Write-back of the result.** Immediately after a press, the original notification is replaced with the result text (`replace_original` to the `response_url`). The write-back is best-effort: even if it fails to arrive, the approval itself has been finalized. Write-back destinations are limited to public addresses; loopback and private addresses are never sent to.
- **For reliable approval, use the approval API.** As the notification's note says, confirm the content with `GET /v1/reviews/{review_id}` before approving. The buttons are an additional "quickly finalize from Slack" path.

## 4. POST /v1/reviews/{review_id}/approve

Approves an operation pending review. An approver key is required.

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `approver` | string | Required | A name identifying the approver (up to 128 characters) |
| `comment` | string | Optional | A comment at approval time (up to 1000 characters) |

```json
{"approver": "yamada.taro", "comment": "宛先と添付内容を確認済み"}
```

On success, returns the review record with `status` now `approved` and `200`. The same response is returned if it was already approved.

| Situation | Response |
| --- | --- |
| Pending | Approves and returns `200` |
| Already approved | `200` as-is |
| Rejected or expired | `409` (`conflict`) |
| Review ID does not exist | `404` |
| Called with an evaluator key | `403` |

## 5. POST /v1/reviews/{review_id}/reject

Rejects an operation pending review. The request and response use the same format as approval, and `status` becomes `rejected`.

### Review record states

```text
pending ──approve──▶ approved
   │
   └──reject──▶ rejected

pending becomes expired when it passes its TTL (review.ttl_hours)
approved, rejected, expired never change further
```

## 6. Health checks and metrics

| Endpoint | Response |
| --- | --- |
| `GET /healthz` | `200` (`{"status":"ok"}`) as long as the process is up |
| `GET /readyz` | `200` when policy loading and database writes are ready. When the semantic judgment addon is in use, its readiness is also a condition. `503` until then |
| `GET /metrics` | Metrics in Prometheus format (requires an evaluator key) |

Make sure review requests do not reach the server until `/readyz` returns `200` (use it for load balancer health checks or a container orchestrator's readinessProbe).

## 6b. The admin UI and its APIs

**The admin UI (`GET /admin/`)** is a lightweight web console built into the server itself. Open `http://<Kekkai-AI host>:8080/admin/` in a browser and **sign in with an API key**.

- **Permissions follow the key type.** Approver key: dashboard, pending list, approve/reject (the approver name is entered at sign-in). Evaluator key: dashboard, cancellation of pending reviews, audit log.
- The UI itself (HTML/CSS/JS) is served without authentication (it is the sign-in page). All data is protected by the existing `/v1/*` APIs with `Authorization: Bearer <key>`. The key is held only for the lifetime of the browser tab (sessionStorage; it disappears when the tab closes). CSRF-class attacks cannot succeed because no cookies are used.
- The UI design follows Shineos's internal design template (monochrome based).

APIs used from the UI (both require an evaluator key or approver key; **they never contain the raw reviewed content**):

| Endpoint | Response |
| --- | --- |
| `GET /v1/summary` | Aggregates for the dashboard: review counts, verdict breakdown, rough processing-time p50/p99 (milliseconds), pending count, notification results, audit write failures. Values are cumulative since process start (`pending` is the current value) |
| `GET /v1/audit?after=<seq>&limit=<1-500>` | Reads audit events (ascending by seq). Pass the previous response's `next_after` as `after` to read the continuation. Each event carries a `hash` (the hash-chain record hash, shown for tamper detection). Full verification is done with `kekkai audit verify` |
| `GET /v1/evaluations?decision=<ALLOW\|BLOCK\|HUMAN_REVIEW>&after=<evaluation_id>&limit=<1-200>` | Evaluation list (the "Evaluations" tab of the admin UI). Returns stored review records newest first, filterable by verdict via `decision`. `items` contains the matched rules and masked summaries, `reasons` the reason strings (no raw content). Pass the previous response's `next_after` (an evaluation_id) as `after` to read the continuation; `total` is the total count under the filter |

## 6d. Signing in with SSO (OpenID Connect) and roles

When `KEKKAI_OIDC_ISSUER` and related variables are set, the admin UI can **sign in with OpenID Connect (OIDC)**. It coexists with API-key sign-in; with no configuration nothing changes (SSO is off by default).

1. The UI reads `GET /auth/config`, generates `state`, `nonce`, and a PKCE verifier, and redirects to the IdP's authorization endpoint (Authorization Code Flow + PKCE).
2. The IdP returns to `/admin/?code=...&state=...`; the UI sends the code to `POST /auth/token`.
3. The server **exchanges the code** at the IdP's token endpoint, validates the ID token, and returns it. The UI then sends the ID token as `Authorization: Bearer`.
4. The server **validates the ID token on every call** (RS256 signature, issuer, audience, expiry) and keeps no session state. It uses no cookies, so CSRF does not apply.

| Endpoint | Description |
| --- | --- |
| `GET /auth/config` | Configuration for the sign-in page (`enabled`, `issuer`, `authorization_endpoint`, `client_id`, `scopes`, `pkce`). `{"enabled":false}` when SSO is off; `503` (`idp_unavailable`) before the IdP metadata has been fetched |
| `POST /auth/token` | `{code, code_verifier, redirect_uri, nonce}` → `{token, expires_at, name, role}`. No authentication, but rate-limited per client address and to 4 concurrent exchanges. `403` when the account has no role, `401` for a bad code or nonce |
| `GET /v1/me` | The current principal: `{kind:"sso", subject, name, issuer, role}` or `{kind:"key", fingerprint, label}` |

Roles are assigned by exact match against values of a claim (default `groups`; nested paths such as `realm_access.roles` work). The priority is admin > approver > viewer, and **an account matching none is refused**.

| Operation | Viewer | Approver | Admin |
| --- | --- | --- | --- |
| Dashboard / audit log / evaluations | yes | yes | yes |
| Review list and detail | yes | yes | yes |
| Approve / reject | no | yes | yes |
| Issue / list / revoke API keys | no | no | yes |
| `POST /v1/evaluate`, cancel, `/metrics` | no | no | no |

- Evaluate and cancel are operations of the caller that held the review, so they remain **API-key only**.
- An operation outside the role returns `403`; an expired token returns `401` with `error.code = token_expired` (the UI starts a new sign-in).
- An approval made through SSO records the **token's display name** (not the request body's `approver`), the identifier `oidc:<sub>`, and the label `SSO (<IdP host>)` in the audit log and the review record.

| Variable | Description |
| --- | --- |
| `KEKKAI_OIDC_ISSUER` | Issuer URL (https; http only for loopback). Required to enable SSO |
| `KEKKAI_OIDC_CLIENT_ID` | OAuth client ID |
| `KEKKAI_OIDC_CLIENT_SECRET` / `_FILE` | Client secret, for IdPs that require one (e.g. Google). Set at most one |
| `KEKKAI_OIDC_SCOPES` | Scopes (default `openid,profile,email`; `openid` is required) |
| `KEKKAI_OIDC_ROLES_CLAIM` | Claim holding role values (default `groups`) |
| `KEKKAI_OIDC_ADMIN_ROLES` / `_APPROVER_ROLES` / `_VIEWER_ROLES` | Claim values mapped to each role (comma-separated, exact match). At least one is required |

- Register `https://<Kekkai-AI host>/admin/` as a redirect URI at the IdP.
- IdP metadata and JWKS are fetched after startup; the server starts and `/readyz` stays healthy even while the IdP is unreachable (only SSO sign-in returns `503`), retrying every 30 seconds.
- The server talks to the IdP only for metadata, JWKS, and the token exchange. It does not follow redirects or read generic proxy variables.
- The UI's PKCE uses Web Crypto, so open the admin UI over **https or localhost**.

## 7. Implementation requirements when integrating

Kekkai-AI only returns verdicts, so implement the following on the caller side.

1. **Set a timeout.** Set it to about 2 seconds. When the semantic judgment addon is in use, set it longer than the addon's timeout (default 500 ms).
2. **Do not execute when there is no response.** On timeout, connection error, or any status code other than `200`, do not execute the tool. Replacing the response text with a fallback message is recommended.
3. **Control per item.** Execute only the items whose `decision` in `items[]` is `ALLOW`. Looking only at the overall `decision` can stop harmless tool calls too.
4. **Review exactly what you will execute.** Pass the arguments you will actually execute, as-is, in `tool_calls[].args`. Do not re-assemble the arguments after the review.
5. **Save the pending operation.** Save the `review_id`, `request_hash`, and the target tool call.
6. **Execute the saved content after approval.** Confirm that `GET /v1/reviews/{review_id}` returns `status` `approved` and that `request_hash` matches the stored value, then execute the saved tool call. Do not re-run the LLM while waiting for approval.
7. **Discard on reject or expiry.** Discard the saved operation and tell the user so.
8. **Attach `request_id` when re-sending.** When re-sending after a network error, send the same `request_id` with the same content. The same result is returned, so review records and Slack notifications are not duplicated.
9. **Learn of finalization via query or callback.** The review record's state is obtained by querying `GET /v1/reviews/{review_id}`, or, when the deployment sets `KEKKAI_CALLBACK_URL`, notified via a signed webhook (callback) (see "Approval result callback" in [Deployment](deployment.en.md)). Callbacks are best-effort, so before executing, always confirm `approved` and a matching `request_hash` via the query API.
9. **Record the `evaluation_id`.** Keeping it in the application's logs lets you reconcile with the audit log.

## 8. Change management

- API paths are versioned under `/v1`. Removing existing fields or changing their meaning happens with a new versioned path.
- Adding fields to responses may be done in a backward-compatible way. Callers should implement so that unknown fields can be ignored.
- The policy format is managed via `guard_policy.yaml`'s `version`. See [Policy configuration](policy-configuration.en.md) for details.
