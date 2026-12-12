# Deployment and operations

> This is the English translation of [deployment.md](deployment.md). The Japanese original is authoritative.

Last updated: 2026-11-25 / Scope: v1 (MVP)

## 1. Composition

`docker compose up -d` starts only the Kekkai-AI core. It uses no model.

| Container | Role | Exposed to the host |
| --- | --- | --- |
| `kekkai` | The Kekkai-AI core (Go). Judgment, approval records, audit log | `8080` |

The semantic judgment addon, which judges sentence meaning, is not part of the default composition. Adding it with `docker compose --profile semantic up -d --wait` downloads the judgment model (about 2.7 GB) on first run, after which both business-rule judgment and input-safety judgment become available. The addon's composition is as described in "11. Semantic judgment addon".

## 2. Requirements

| Item | Guideline | Notes |
| --- | --- | --- |
| CPU | 1 vCPU or more | 2 vCPU or more recommended |
| Memory | 512 MB or more | 1 GB or more recommended |
| Disk | 200 MB or more | Image and data area |
| GPU | Not required | |
| Software | Docker Engine, Docker Compose v2 | |

Using the semantic judgment addon requires additional resources for the addon separately ("11. Semantic judgment addon").

## 3. Deploy online

### Start the published image (GHCR)

Start the published image without building anything. It is available for `linux/amd64` and `linux/arm64`.

```bash
export KEKKAI_API_KEY=$(openssl rand -hex 32)          # review key
export KEKKAI_APPROVER_KEY=$(openssl rand -hex 32)     # approval key

docker run -d --name kekkai --restart unless-stopped \
  -p 127.0.0.1:8080:8080 \
  -e KEKKAI_EVALUATOR_KEYS="$KEKKAI_API_KEY" \
  -e KEKKAI_APPROVER_KEYS="$KEKKAI_APPROVER_KEY" \
  -v kekkai-data:/data \
  ghcr.io/shineos/kekkai-ai:v0.3.0

# When ready, {"status":"ok"} is returned
curl -s http://localhost:8080/readyz
```

- Tags are pinned per release (for example `v0.3.0`). Pin a tag in production rather than using `:latest`; to update, recreate the container with the new tag.
- Check the image version with `docker run --rm ghcr.io/shineos/kekkai-ai:v0.3.0 version`.
- The API speaks HTTP. Put TLS in front of it when other hosts can reach it, and publish only the ports you need.
- Data stays in the named volume `kekkai-data`. A host bind mount may not be writable by the runtime user (uid 65532) — see "6. Volumes".

To keep the Compose settings (environment, healthcheck, network) and only swap in the published image, use the override file:

```bash
KEKKAI_IMAGE_TAG=v0.3.0 docker compose \
  -f docker-compose.yml -f docker-compose.image.yml up -d --wait
```

### Verify the signature and SBOM

Images published from v0.3.1 onwards are signed with cosign (keyless, using GitHub Actions
OIDC), and a CycloneDX SBOM is attached to the image as an attestation. The SBOM and the
Trivy scan results are also attached to each
[GitHub Release](https://github.com/Shineos/kekkai-ai/releases). v0.3.0 predates signing, so
the checks below do not apply to it.

```bash
IMAGE=ghcr.io/shineos/kekkai-ai:v0.3.1
cosign verify \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity-regexp '^https://github.com/Shineos/kekkai-ai/' "$IMAGE"

cosign verify-attestation --type cyclonedx \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity-regexp '^https://github.com/Shineos/kekkai-ai/' "$IMAGE"
```

Trivy reports CRITICAL / HIGH findings that have a fix; it does not block a release yet.
The results stay in `trivy.json` on the release and in the workflow artifacts.

### Build from source (Docker Compose)

```bash
git clone https://github.com/Shineos/kekkai-ai
cd kekkai-ai

export KEKKAI_API_KEY=$(openssl rand -hex 32)          # review key
export KEKKAI_APPROVER_KEY=$(openssl rand -hex 32)     # approval key

docker compose up -d --wait   # The first run builds the image. Returns when ready

# When ready, {"status":"ok"} is returned
curl -s http://localhost:8080/readyz
```

Put the generated API keys into environment variables. Do not leave them written down in files.

To notify pending reviews to Slack, set `SLACK_WEBHOOK_URL` before starting ("Slack notification setup and check" under "9. Operations").

If startup fails, `docker compose up -d --wait` stops with an error. You can check the cause with `docker compose logs kekkai` (unset API keys, policy errors, missing semantic addon configuration, and so on). Because the API keys are not required by any of these commands, `docker compose ps`, `logs`, and `down` can be run from a terminal where no key is set.

### Kubernetes (Helm)

A single-replica Helm chart lives in [`deploy/helm/kekkai`](../deploy/helm/kekkai/README.md).
Keep the replica count at 1: the store is SQLite.

```bash
kubectl create namespace kekkai
kubectl -n kekkai create secret generic kekkai-keys \
  --from-literal=KEKKAI_EVALUATOR_KEYS="$(openssl rand -hex 32)" \
  --from-literal=KEKKAI_APPROVER_KEYS="$(openssl rand -hex 32)" \
  --from-literal=KEKKAI_ADMIN_KEYS="$(openssl rand -hex 32)"

helm install kekkai deploy/helm/kekkai --namespace kekkai \
  --set auth.existingSecret=kekkai-keys
```

See the chart [README](../deploy/helm/kekkai/README.md) for values, upgrades, and limits.

## 4. Deploy offline (closed network)

1. **Build the image.** Get the repository on an internet-connected machine and run `docker compose build`.
2. **Export the image.** Pack it into an archive with `docker save kekkai-ai:local -o kekkai-ai.tar`.
3. **Place it in the target environment.** Load the archive with `docker load -i kekkai-ai.tar`.
4. **Start it.** Run `docker compose up -d` the same way as in section 3 (no build happens because the image is already there).

Since no model is used, no model files need to be prepared. Only if you also deploy the semantic judgment addon, prepare the addon's image and model files separately ("11. Semantic judgment addon").

## 5. Environment variables

Variables passed to `docker compose`.

| Variable | Required | Default | Description |
| --- | --- | --- | --- |
| `KEKKAI_API_KEY` | Required | none | The review API key. Startup fails if it is unset |
| `KEKKAI_APPROVER_KEY` | Optional | none | The approval API key. If unset, nobody can use the approval API |
| `KEKKAI_ADMIN_KEYS` | Optional | none | Admin API keys (used to issue and revoke keys). Multiple can be specified, comma-separated. **When unset, the key management API is disabled** (always 403) |
| `SLACK_WEBHOOK_URL` | Optional | none | URL of the Slack Incoming Webhook. Used when the policy selects Slack notification ("Slack notification setup and check" under "9. Operations") |
| `KEKKAI_SLACK_PROXY_URL` | Optional | none | URL of the proxy used to send Slack notifications through a proxy (example: `http://proxy.example.com:3128`). Set this in environments where outbound connections are limited to the proxy. If unset, connects directly |
| `KEKKAI_CALLBACK_URL` | Optional | none | Destination of the callback on approval decisions (a signed webhook). An `https` URL. If unset, no callback is sent ("Approval-decision callbacks" under "9. Operations") |
| `KEKKAI_CALLBACK_TOKEN` | Optional | none | Key for the callback signature (HMAC-SHA256). A random value (`openssl rand -hex 32`) is recommended. Always set this when you set the URL |
| `KEKKAI_APPROVER_LABELS` | Optional | none | Labels for the approval keys (comma-separated, in the same order as `KEKKAI_APPROVER_KEY`). Carried in the audit log and the callback |
| `KEKKAI_SLACK_SIGNING_KEY` | Optional | none | The Slack app's Signing Secret. When set, Slack notifications carry Approve/Reject buttons, and presses are accepted at `/v1/slack/interactions` ("The Slack approval button" under "9. Operations") |
| `KEKKAI_SLACK_APPROVER_IDS` | Optional | none | Slack user IDs allowed to press the approval button (comma-separated). If unset, any member of the channel where the notification flowed can approve (a warning is printed at startup) |
| `KEKKAI_BIND` | Optional | `127.0.0.1` | The address on which the core's port is exposed. Set to `0.0.0.0` to accept connections from another host without going through a reverse proxy |
| `KEKKAI_PORT` | Optional | `8080` | The port number on the host side |
| `KEKKAI_OIDC_ISSUER` | Optional | none | Issuer URL of the OIDC IdP for admin-UI SSO. Setting it enables OIDC sign-in (alongside API keys). Off when unset. See [6d](api.en.md#6d-signing-in-with-sso-openid-connect-and-roles) |
| `KEKKAI_OIDC_CLIENT_ID` | Optional | none | OAuth client ID (required when the issuer is set) |
| `KEKKAI_OIDC_CLIENT_SECRET` | Optional | none | Client secret, for IdPs that require one (e.g. Google). Use either this or `KEKKAI_OIDC_CLIENT_SECRET_FILE` |
| `KEKKAI_OIDC_SCOPES` | Optional | `openid,profile,email` | Scopes for the authorization request (`openid` is required) |
| `KEKKAI_OIDC_ROLES_CLAIM` | Optional | `groups` | Claim holding role values (nested paths such as `realm_access.roles` work) |
| `KEKKAI_OIDC_ADMIN_ROLES` / `KEKKAI_OIDC_APPROVER_ROLES` / `KEKKAI_OIDC_VIEWER_ROLES` | Optional | none | Claim values mapped to each role (comma-separated, exact match). Set at least one |

The variables the `kekkai` container reads directly are as follows. Use them when running without Compose.

| Variable | Default | Description |
| --- | --- | --- |
| `KEKKAI_EVALUATOR_KEYS` | none | Review API keys. Multiple can be specified, comma-separated |
| `KEKKAI_APPROVER_KEYS` | none | Approval API keys. Multiple can be specified, comma-separated |
| `KEKKAI_ADMIN_KEYS` | none | Admin API keys (used to issue and revoke keys). Multiple can be specified, comma-separated. **When unset, the key management API is disabled** (always 403). Issued keys are also managed from the "Keys" tab in the admin UI |
| `KEKKAI_LISTEN_ADDR` | `:8080` | The listen address |
| `KEKKAI_POLICY_PATH` | `/app/guard_policy.yaml` | Path to the policy file |
| `KEKKAI_DB_PATH` | `/data/kekkai.db` | Path to the SQLite file |
| `KEKKAI_RATE_LIMIT_RPS` | `50` | Rate limit per API key (requests per second) |
| `KEKKAI_RETENTION_DAYS` | `90` | Retention days for the audit log and approval records |
| `SLACK_WEBHOOK_URL` | none | URL of the Slack Incoming Webhook (referenced by the policy's `review.notify.webhook_url`) |
| `KEKKAI_SLACK_PROXY_URL` | none | URL of the proxy used for Slack notifications (`http` or `https`). Credentials can be included. Generic `HTTPS_PROXY` and the like are not read |
| `KEKKAI_OTLP_ENDPOINT` | none (disabled) | Base URL of the OpenTelemetry export endpoint (OTLP/HTTP, e.g. `http://otelcol:4318`). Spans and metrics are exported only when this is set (same positioning as Slack notifications: unset means no external communication). See [Observability](observability.en.md) |
| `KEKKAI_OTLP_HEADERS` | none | Headers attached to export requests (`key=value`, comma-separated, e.g. `Authorization=Bearer xxx`) for monitoring-backend authentication. Values are never logged |
| `KEKKAI_OTLP_TLS_SKIP_VERIFY` | none | Skip server certificate verification for `https` endpoints (`1` / `true` / `yes`), for self-signed on-prem collectors |
| `KEKKAI_OTLP_METRICS_INTERVAL_MS` | `60000` | Metric export interval in milliseconds (1000–3600000) |
| `KEKKAI_AUDIT_EXPORT` | none (not exported) | Audit event export. Set `otlp` to export audit events as OTLP logs (`KEKKAI_OTLP_ENDPOINT` is required). Same content as the audit log; the raw reviewed text is never included. Failed batches are not resent. See [Observability](observability.en.md) |
| `KEKKAI_AUDIT_EXPORT_INTERVAL_MS` | `5000` | Interval for checking and exporting audit events, in milliseconds (1000–600000) |

Pass API keys via environment variables or a secret management service. Do not put them in configuration files or images.

When OpenTelemetry export (`KEKKAI_OTLP_ENDPOINT`) is enabled, the standard OpenTelemetry environment variables (`OTEL_TRACES_SAMPLER` and others) also work for adjustments such as sampling and timeouts. The generic proxy variables (`HTTP_PROXY`, `HTTPS_PROXY`) are not read. See [Observability](observability.en.md).

## 6. Volumes

| Path | Type | Contents | Notes |
| --- | --- | --- | --- |
| `data` | Named volume | SQLite (audit log, approval records) | The backup target. Mounted at `/data` in the `kekkai` container |
| `models/` | Directory in the repository | The semantic addon's judgment model (GGUF) | Only when using the addon |
| `llm-key` | Named volume | The inference server's API key | Generated by the addon. Empty when the addon is not used |

Put the SQLite file in a named volume, not a host directory. Because the container runs as a user other than root, bind-mounting a host directory as-is may prevent writes. You can also mount a host directory or an external storage volume at `/data` (there is an example in the comments of `docker-compose.yml`). Concurrent writes over a network file system (NFS and the like) do not suit SQLite, so when placing it on shared disk, limit writes to those from a single instance.

**External database servers (Postgres, MySQL, and so on) are not supported.** SQLite is built in, so it runs without a database server. To change where the data is stored, change where `/data` lives using a volume or a host directory as described above.

## 7. Network

- **The only exposed port is `8080` (the Kekkai-AI core).** By default it is exposed only on the host's `127.0.0.1`. The semantic addon's containers communicate only within the Compose internal network.
- **The only outbound communication from the core is the Slack notification.** It is sent over HTTPS only when the policy's notification settings select `slack`. The semantic addon communicates with the model's download source only on first startup (this is done by `model-init`; the inference server itself cannot connect outside).
- **Keep inbound access to the internal network only.** Do not expose it directly to the internet; place it behind an internal network or a reverse proxy.
- **Terminate TLS at the reverse proxy.** The core serves HTTP only.

## 8. Startup behavior

1. The policy file is loaded and validated. Startup aborts if it contains errors.
2. Database migrations run.
3. If the policy uses the semantic judgment addon, startup waits until the addon is ready.
4. When ready, `GET /readyz` returns `200`.

The Compose health check uses, for `kekkai`, the same check as `/readyz` (`kekkai probe readyz`). `/readyz` returns `503` until the `/health` of the inference server that the policy uses passes. During that time review requests are still accepted, but semantic judgment is treated as failed and the policy's `engine.fallback_decision` applies.

To check the startup log, run:

```bash
docker compose logs -f kekkai
```

## 9. Operations

### Admin UI

A lightweight web admin UI is built into the server itself. Open `http://<Kekkai-AI host>:8080/admin/` in a browser (no separate container or configuration is needed; the same URL works under Compose too).

- **Sign-in.** Enter the review key (`KEKKAI_API_KEY`) or the approval key (`KEKKAI_APPROVER_KEY`). With the approval key, also enter the approver name to be recorded on approvals and rejections. When SSO (OIDC) is configured, **"Sign in with SSO"** is also available (the account's display name is used as the approver name).
- **What it can do.** Dashboard (review counts, decision breakdown, processing time, pending-review count, notification and audit health), the pending-review list and details (with filtering and paging), approve and reject (approval key), cancel (review key), history, the judgment list (filter ALLOW/BLOCK/pending review by decision type, showing details such as the rules that fired), and the audit log (shown newest first).
- **Key handling.** Keys are kept only for the lifetime of the browser tab (they disappear when the tab closes). They are not stored on the server side. On a shared PC, "Sign out" before stepping away.
- **Time display.** Times shown in the UI (audit log times, pending-review creation times and deadlines, history decision times) are converted to Japan Standard Time (JST) for display. The API responses themselves remain UTC RFC3339, and the raw text in the audit log's "content" column is also shown unchanged.
- **Exposure.** The UI is served on the same port as the API. Do not expose it to the internet; place it behind the internal network or authentication on a reverse proxy ("What the deployer must guard" in [Security (Japanese)](security.md)).
- **Implementation.** The UI is built with React + Tailwind (following Shineos' in-house design template), and its build artifacts are embedded in the core binary (`go:embed`). No separate container or configuration is needed. The source is in `web/admin/`, and the embedded artifacts are in `internal/admin/static/`. To modify the UI, run `cd web/admin && npm install && npm run build && sh sync-dist.sh` and then rebuild Go (the Docker image build embeds `web/admin/dist` automatically).

### Slack notification setup and check

To notify pending reviews to Slack, make the following settings.

1. **Create a webhook.** In the Slack app management screen (<https://api.slack.com/apps>), create or choose an app, turn on "Incoming Webhooks", specify the channel to notify, and create the webhook URL.
2. **Pass it in an environment variable.** Set the webhook URL in `SLACK_WEBHOOK_URL`. Do not write the URL in the policy file; pass it via a secret management service or a `.env` file that is not committed to the repository. In environments where outbound connections are limited to a proxy, also set the proxy URL (example: `http://proxy.example.com:3128`) in `KEKKAI_SLACK_PROXY_URL`. For proxies that require authentication, the form `http://user:password@host:port` can be used (this value also contains credentials, so treat it the same way).
3. **Select notification in the policy.** Set `review.notify.provider` to `slack` and `review.notify.webhook_url` to `"${SLACK_WEBHOOK_URL}"` (the bundled policy has this setting from the start).
4. **Start and send a sample.** Confirm that the startup log shows `"slack_notify":true`, then send one sample notification with the following commands.

```bash
docker compose exec kekkai /kekkai notify test      # Sends one sample notification to the configured channel
docker compose exec kekkai /kekkai notify preview   # Without sending, prints only the sample JSON to stdout
```

The sample is marked "this is not an actual pending review". The output of `preview` can be previewed visually by pasting it into the Slack Block Kit Builder (<https://app.slack.com/block-kit-builder>, Message payload mode). Both commands load the policy, so mistakes in the message text show up here. When running the binary directly without Compose, specify the policy as in `kekkai notify test --policy <path to policy file>` (it can be omitted if the environment variable `KEKKAI_POLICY_PATH` is set).

The notification text (heading, fields, body, note) can be changed in the policy's `review.notify`. How to write it and the list of variables are in section 8 of [Policy configuration](policy-configuration.en.md). After changing the text, verify it with `notify preview` and then restart.

After deployment, send one review that becomes a pending review (an email to an external recipient, for example) and confirm that the notification arrives within 1-3 seconds.

#### When notifications do not arrive

Look in `docker compose logs kekkai` for the "could not send Slack notification" log. The `reason` (failure type) and `hint` (guidance) in the log narrow down the cause.

| `reason` | Meaning | What to do |
| --- | --- | --- |
| `slack_no_service` | The webhook is invalid or has been disabled | In Slack's "Incoming Webhooks" settings, check that the webhook is enabled |
| `slack_invalid_payload`, `slack_invalid_blocks`, and the like | The message text does not fit Slack's format | Check with `kekkai notify preview` and fix the `review.notify` text |
| `http_429` | Slack's sending rate limit was reached | If the same webhook is shared with other systems, reduce the amount sent. Kekkai-AI spaces sends at least 2 seconds apart |
| `timeout`, `network`, `dns` | `hooks.slack.com` could not be reached | Check whether a **direct** HTTPS connection to `hooks.slack.com` is allowed from the container. In environments that can connect only through a proxy, set `KEKKAI_SLACK_PROXY_URL` (generic environment variables such as `HTTPS_PROXY` are not read) |
| `proxy` | The proxy could not be reached, or the proxy refused the connection | Check the host and port of `KEKKAI_SLACK_PROXY_URL`, the proxy's authentication settings, and whether the proxy allows `CONNECT` to `hooks.slack.com` |
| `unsafe_destination` | The webhook URL is not a permitted form for sending | Check that the value of `SLACK_WEBHOOK_URL` is `https://hooks.slack.com/...` |

If the startup log says that the environment variable `SLACK_WEBHOOK_URL` referenced by `review.notify.webhook_url` is unset and Slack notifications are therefore not sent, the environment variable is not reaching the container.

Failed notifications are resent up to 5 times with growing intervals (about 6 minutes total), and when giving up, `notify.failed` is left in the audit log. The given-up notifications cannot be resent manually. The content of a pending review can be checked with `GET /v1/reviews/{review_id}`. When failures continue, `kekkai_notify_total{result="failed"}` keeps increasing, so make it a monitoring target.

### Logs

`kekkai` outputs JSON-formatted logs to standard output. It records the request ID, decision, applied rules, latency, and errors. It does not output the raw text under review, or the raw text of detected personal information.

### Metrics

`GET /metrics` returns Prometheus-format metrics (a review key is required).

| Metric | Contents |
| --- | --- |
| `kekkai_evaluate_requests_total{decision}` | Review counts by decision |
| `kekkai_evaluate_duration_seconds` | Review processing time (histogram) |
| `kekkai_reviews_pending` | The number of pending reviews. Updated when a pending review is created, when it is approved/rejected, and every minute |
| `kekkai_notify_total{result}` | Slack notification send results (`sent`, `failed`). For failure causes, see the `reason` in the log |
| `kekkai_llm_requests_total{role, result}` | Semantic judgment results (`success`, `timeout`, `error`, `busy`, `parse_error`). Only when the semantic judgment addon is used |

### Monitoring points

- **Review processing time (p99).** If it exceeds the target (under 1 ms), review the number of rules in the policy and the number of concurrent requests.
- **Pending-review count.** If it keeps growing, the policy is too strict or there are not enough approvers.
- **`/readyz`.** If `503` continues, and you use the semantic judgment addon, check that addon's inference server.
- **Semantic-judgment failure rate (when using the addon).** As timeouts and errors increase, pending reviews increase by that amount. If the failure share of `kekkai_llm_requests_total` grows, review the inference server's load and the timeout settings.

### Backup

The SQLite file in the `data` volume is what gets saved. Stop the container and extract it as follows.

```bash
docker compose stop kekkai
docker run --rm -v kekkai-ai_data:/data -v "$PWD:/out" alpine tar czf /out/kekkai-data.tgz -C /data .
docker compose start kekkai
```

`kekkai-ai_data` is "project name_volume name". The project name is, by default, the repository directory name.

### Verifying the audit log

The audit log is chained together by a hash chain. To check that records have not been rewritten afterward, run the following.

```bash
docker compose exec kekkai /kekkai audit verify
```

If it is consistent, it prints `OK: 監査ログ N 件のハッシュチェーンを確認しました` ("verified the hash chain of N audit log entries"). If broken, it prints the number of the position where it broke and exits with code `1`.

### Updates

Replace the image and restart. Database migrations run automatically at startup. If there is an incompatible change in the policy format, startup fails, so fix the policy following the instructions in the log. Back up `data/` before updating.

### Rotating API keys

The review keys and the approval keys can each be specified multiple times, comma-separated. Add the new keys and restart, and after the callers have finished switching over, remove the old keys; this rotates them without stopping the service.

### Approval-decision callbacks

Setting `KEKKAI_CALLBACK_URL` makes Kekkai-AI POST the result to the caller when an approval, rejection, or cancellation is finalized (a signed webhook). The caller no longer needs to repeatedly call the lookup API while waiting for approval (polling).

- **What is sent.** The event type (`review.approved` / `review.rejected` / `review.cancelled`), the approval ID, the state, the declared approver name, the fingerprint and labels of the key used for the approval, the finalization time, `request_hash`, `evaluation_id`, the policy version, and `severity_hint`. The raw text under review is not included.
- **Signature.** The header `X-Kekkai-Signature` carries the form `t=<unix time>,v1=<HMAC-SHA256(KEKKAI_CALLBACK_TOKEN, "<unix time>.<body>")>`. The caller should verify with the same key and the same computation that it matches (and that the time is recent) before using it. Set a random value (`openssl rand -hex 32`) as `KEKKAI_CALLBACK_TOKEN`.
- **Best effort.** If sending fails, it retries up to 3 times with growing intervals, and if it still cannot be delivered, it gives up and leaves a log (no resend after restart). For processing that requires certainty, even after receiving the callback, confirm the state with `GET /v1/reviews/{review_id}` before acting.
- **Destination restrictions.** Only `https` URLs. Destinations are limited to publicly routed addresses; loopback, private, and link-local addresses are not sent to. Redirects are not followed.

### The Slack approval button

Setting `KEKKAI_SLACK_SIGNING_KEY` (the Slack app's Signing Secret) puts "Approve" and "Reject" buttons on pending-review notifications, so approval and rejection can be done directly from Slack.

1. **Slack app settings.** For the app used for notification (it can be the same app as the Incoming Webhook), turn on "Interactivity & Shortcuts" and register `https://<Kekkai-AI host>/v1/slack/interactions` as the Request URL. Kekkai-AI serves this path and must receive it over `https` (going through a reverse proxy is fine).
2. **Setting the Signing Secret.** Set the Signing Secret in the app's "Basic Information" as `KEKKAI_SLACK_SIGNING_KEY`. The value itself is read only from environment variables and is never written to logs or configuration files.
3. **Restrict who can press.** Set `KEKKAI_SLACK_APPROVER_IDS` to the Slack user IDs of the people allowed to approve (available via "Copy member ID" on the profile; a value starting with `U`), comma-separated. If unset, anyone who is a member of the channel can approve (a warning appears at startup).
4. **Confirming behavior.** Creating a pending review puts buttons on the notification. Pressing a button replaces the original notification with text such as "approved (approver: <username>)", and you can confirm with `GET /v1/reviews/{review_id}` that it has become `approved`.

- Button presses are verified with the Slack signature (`X-Slack-Signature`); presses whose signature does not match, or whose time is older than 5 minutes, are refused. Presses are idempotent: pressing the same button any number of times does not change the state.
- Notifications carry buttons only when `KEKKAI_SLACK_SIGNING_KEY` is set. When doing so, keep the approval records carried in one message to at most 5 (due to Slack's limit on the number of message blocks).
- The reliable path for approval remains the approval API. As the notification note says, check the content with the lookup API before approving.

### Deleting data

The audit log and approval records are deleted automatically after `KEKKAI_RETENTION_DAYS` (default 90 days). To delete them earlier than that, the operator performs the deletion against the SQLite file.

## 10. Performance

### Deterministic checks (structural checks and pattern detection)

Judgment is processed by regexes and code running on the CPU. There is no inference and no external communication, so processing time is proportional to the length of the request. Even with the bundled policy, reviews consisting only of tool calls (requests that do not contain `llm_output.text` or `user_input`), or policies with the semantic rules removed, finish in this time alone.

| Item | Target |
| --- | --- |
| Review processing time (p99) | Under 1 ms |

### Semantic judgment addon

For requests to which semantic rules apply, the addon's inference time is added. In the bundled policy, the review of `user_input` and `llm_output.text` includes the jailbreak-countermeasure business rule (`jailbreak_prompt`), so chat-like reviews carry this time.

| Factor | Effect |
| --- | --- |
| Presence of a GPU | It runs on CPU alone, but inference takes longer |
| Sentence length | Longer sentences take more time in the pre-processing before inference |
| Number of semantic rules | Rules applying to the same sentence are judged in parallel in batches of the number of slots. As a guide, judgment time is about (number of rules divided by number of slots, rounded up) x the time of one inference. In the default environment (1 slot, timeout 15000 ms), the overflow waits in line rather than timing out. In environments where many requests arrive at once, increase `KEKKAI_LLM_SLOTS`. If the rules exceed what the slots can handle, the overflow times out every time (becoming pending review), so increase `KEKKAI_LLM_SLOTS` or `KEKKAI_LLM_TIMEOUT_MS`, or narrow the sentences the rules apply to with `phase` or `scope` |
| Concurrent request count | Exceeding the inference server's processing capacity increases waiting time and timeouts (pending reviews) |

| Item | Target |
| --- | --- |
| Requests that include semantic judgment (p99, GPU environment) | A few tens of milliseconds |

### Measured values

These are results of loading with k6 while running llama.cpp with Metal on Apple M1 (8 cores, 8 GB) (2026-11-26). The rate limit was raised only during measurement.

| Configuration | Concurrency | p50 | p95 | p99 | Requests per second |
| --- | --- | --- | --- | --- | --- |
| Deterministic checks only (policy without semantic rules) | 10 | 0.5 ms | 2.7 ms | 4.6 ms | about 7,700 |
| Default composition (no model) | 50 | 2.4 ms | 14 ms | 24 ms | about 7,900 (limit) |
| Semantic judgment addon (Qwen2.5-1.5B, 1 rule) | 1 | 37 ms | 39 ms | 46 ms | 15 |
| Semantic judgment addon (Qwen2.5-1.5B, 1 rule) | 10 | 287 ms | 336 ms | 344 ms | about 29 (limit) |
| Semantic judgment addon (Qwen3-4B, 1 rule, timeout 1500 ms) | 1 | 79 ms | 104 ms | 122 ms | 7 |
| Semantic judgment addon (Qwen3-4B, 1 rule, timeout 1500 ms) | 10 | 725 ms | 837 ms | 868 ms | about 12 (limit) |

- As the number of concurrent requests grows, semantic judgment slows down by the waiting time, and throughput plateaus at the inference server's capacity. With 2 slots it is roughly "2 divided by the time of one inference".
- Requests that exceed the timeout do not error out; they become pending reviews (fallback). Because 4B takes 0.08-0.6 s per inference, with many requests arriving at once the default 500 ms increases pending reviews. Set `KEKKAI_LLM_TIMEOUT_MS` to 1000-1500.
- Applying 3 rules to the same sentence makes it about 96 ms per item on 1.5B, and timeouts increased from 4 or more concurrent. On 4B, one item takes about 280 ms and exceeds 0.5 s beyond 2 concurrent. Keep the rules applying to the same sentence to a small number.

### About concurrency

- Callers should reuse HTTP connections (Keep-Alive). Opening a new connection for every request can, when requests arrive in a burst, hit the OS listen backlog limit and have connections dropped. This limit is 4096 connections by default on Linux containers, and 128 connections by default when running natively on macOS (`kern.ipc.somaxconn`).
- In measurements, when run natively on macOS, a sending style that opens a new connection every time succeeded for all of up to 500 connections, and dropping began at 600. On Linux containers there was no dropping up to 8000 (before reaching the listen backlog limit, the processing of accepted connections can no longer keep up).
- When a connection or a request fails, resend it with the `request_id` attached. A resend of the same content returns the same response, and approval records are not created twice.

## 11. Semantic judgment addon

This is the feature that has a local LLM judge the meaning of sentences. It does not use external LLMs; judgment runs on an inference server inside your own environment.

Business-rule judgment (`rules.semantic.custom_rules`) and input-safety judgment (`rules.semantic.input_safety`) are **available when the addon (profile `semantic`) is started** (`model-init`, `llm`, and `llm-guard` start only when the profile is `semantic`. The file's comments contain the procedure).

Input-safety judgment (`rules.semantic.input_safety`) also runs on the same `semantic` profile (you only need to uncomment `input_safety.enabled: true` in the policy).

### Composition

The following containers start (all of them when the profile is `semantic`; they do not start with the core-only `docker compose up -d`).

| Container | Role | Exposed to the host |
| --- | --- | --- |
| `model-init` | On first startup, downloads the judgment model and verifies the SHA-256. It also generates the API key shared between the inference server and the core. If the model is already present, it only verifies (if it does not match, it deletes and re-downloads). It stops when done | none |
| `llm` | llama.cpp server. Runs the inference for business-rule semantic judgment | none |
| `llm-guard` | llama.cpp server. Runs the inference for input-safety judgment | none |

The inference servers connect only to the internal network and cannot communicate externally.

Composition using docker compose (Linux / Windows servers, inside a VM on Apple Silicon):

```mermaid
flowchart LR
    App["AI application / agent"] -->|"POST /v1/evaluate"| K["kekkai engine (Go)<br>admin UI / SQLite / audit log"]
    K -->|"semantic judgment<br>(internal network only)"| L["llama-server<br>(CPU or CUDA GPU)"]
    K -->|"approval notification (optional)"| S["Slack"]
```

### Requirements (for the addon)

| Item | Guideline | Notes |
| --- | --- | --- |
| CPU | 4 vCPU or more | 8 vCPU or more recommended |
| Memory | 4 GB or more | 8 GB or more recommended |
| Disk | 4 GB or more | The inference server image (about 1.2 GB), the judgment model (about 2.7 GB. Business-rule judgment and input-safety judgment share the same file, so there is no additional download) |
| GPU | Not required | An NVIDIA GPU (Linux) makes semantic judgment faster |

Docker containers on macOS cannot use the GPU (Metal); inference runs on CPU only. Consider running on macOS as for development and evaluation.

### Usage

Business-rule judgment is used by writing rules in the policy's `rules.semantic.custom_rules` (uncommenting the `jailbreak_prompt` example in the bundled policy also works). Restart Kekkai-AI after changing the rules. See "rules.semantic" in [Policy configuration](policy-configuration.en.md) for how to write them.

If the policy enables semantic rules but the inference server cannot be connected to, Kekkai-AI does not start (the log shows how to fix it).

When also using input-safety judgment (`input_safety`), enable `input_safety` in the policy. The judgment model shares the same file as business-rule judgment (default). To switch to a different model, follow these steps.

1. **Prepare the judgment model.** Prepare the GGUF file following the "Model files" procedure, and record its SHA-256.
2. **Start the addon.** Set `KEKKAI_GUARD_MODEL_URL` and `KEKKAI_GUARD_MODEL_SHA256`, and run `docker compose --profile semantic up -d`.

### Environment variables (for the addon)

Variables passed to `docker compose`.

| Variable | Required | Default | Description |
| --- | --- | --- | --- |
| `KEKKAI_MODEL_URL` | Optional | The source of Qwen3Guard-Gen-4B | Where to get the model used for business-rule semantic judgment |
| `KEKKAI_MODEL_SHA256` | Optional | The SHA-256 of the above | The SHA-256 of the model used for business-rule semantic judgment |
| `KEKKAI_MODEL_FILE` | Optional | `Qwen3Guard-Gen-4B.Q4_K_M.gguf` | The file name (as placed in `models/`) of the model used for business-rule semantic judgment |
| `KEKKAI_GUARD_MODEL_URL` | Optional | The source of Qwen3Guard-Gen-4B | Where to get the model used for input-safety judgment (it uses the same file as business-rule judgment, so the download happens only once) |
| `KEKKAI_GUARD_MODEL_SHA256` | Optional | The SHA-256 of the above | The SHA-256 of the model used for input-safety judgment |
| `KEKKAI_LLM_TIMEOUT_MS` | Optional | `15000` | The timeout of semantic judgment (ms). The timeout is an upper bound on the time; on fast environments judgment finishes well within it (it can be lowered to 5000 on GPU) |
| `KEKKAI_LLM_CHAT_STYLE` | Optional | `guard-bin` | The chat format of the business-rule judgment model. The default Qwen3Guard-Gen-4B is `guard-bin`. Use `qwen2.5` for Qwen2.5-series models, `qwen3` for general-purpose Qwen3-series models, and `guard` for Guard-series 3-way models (if it does not match, every judgment becomes a pending review) |
| `KEKKAI_LLM_SECOND_PASS` | Optional | none (disabled) | Two-stage semantic judgment. Enabled with `1`, `true`, or `yes`. When confidence is below the threshold (`KEKKAI_LLM_SECOND_PASS_MIN_CONF`, default 0.75), it generates a one-sentence rationale and then re-judges with the probabilities of the Safety label (confirmed in internal verification records). Because judgment runs one extra time, CPU-only environments gain 2-4 seconds of latency |
| `KEKKAI_LLM_SECOND_PASS_MIN_CONF` | Optional | `0.75` | The confidence threshold that triggers two-stage judgment (greater than 0 and less than 1) |
| `KEKKAI_LLM_SLOTS` | Optional | `1` | The number of items the business-rule judgment inference server processes concurrently (llama.cpp's `--parallel`). Can be increased if memory allows |
| `KEKKAI_LLM_CTX_SIZE` | Optional | `2048` | The context length of the business-rule judgment inference server. It is divided by the number of slots (business-rule prompts are at most a few hundred tokens) |

The variables the `kekkai` container reads directly are as follows. Use them when running without Compose. Under the Compose profile, `KEKKAI_LLM_URL`, `KEKKAI_GUARD_LLM_URL`, and `KEKKAI_LLM_KEY_FILE` are already set.

| Variable | Default | Description |
| --- | --- | --- |
| `KEKKAI_LLM_URL` | none | The URL of the llama.cpp server that performs business-rule semantic judgment (`http://llm:8080` under Compose) |
| `KEKKAI_GUARD_LLM_URL` | none | The URL of the llama.cpp server that performs input-safety judgment (`http://llm-guard:8080` under Compose) |
| `KEKKAI_LLM_KEY` | none | The inference server's API key |
| `KEKKAI_LLM_KEY_FILE` | none | The path to the file containing the inference server's API key. Used when `KEKKAI_LLM_KEY` is unset (under Compose, the file `model-init` generated on a shared volume) |
| `KEKKAI_LLM_TIMEOUT_MS` | `15000` | The timeout of semantic judgment (ms) |
| `KEKKAI_LLM_CHAT_STYLE` | `guard-bin` | The chat format of the business-rule judgment model (`qwen2.5`, `qwen3`, `guard`, `guard-bin`) |
| `KEKKAI_LLM_SLOTS` | `2` | The concurrency of the business-rule judgment inference server (set to the same number as `--parallel`) |
| `KEKKAI_GUARD_LLM_SLOTS` | `1` | The concurrency of the input-safety judgment inference server |

When the policy does not use the addon, `/readyz` returns `200` even if the inference server is stopped.

Items whose semantic judgment did not complete due to a timeout or an error and became pending reviews are judged one more time, after the response has been returned, with the timeout relaxed to 5 seconds. The result is appended to the approval record (the `severity_hint` in the [API specification](api.en.md)). This retry shares slots with normal semantic judgment and is limited to 1 concurrent item overall. It does not run while real-time semantic judgment is operating up to the slot limit. Setting `KEKKAI_LLM_SLOTS` to `1` makes that role's semantic judgment fall back during the retry (for one inference), so the default `2` is recommended for business-rule judgment.

### Deploy offline (for the addon)

On a closed network, models cannot be downloaded from Hugging Face. Prepare the files on an internet-connected machine.

1. **Export the images.** After running `docker compose build`, carry `kekkai-ai:local` and the inference server image with `docker save` and `docker load` the same way as in section 4. The inference server image is `ghcr.io/ggml-org/llama.cpp`, recorded with a digest in `docker-compose.yml`.
2. **Get the model.** Get the GGUF file of the judgment model, check its SHA-256 with `shasum -a 256`, and record it. See "Model files" for the source and the SHA-256.
3. **Place the model.** Put the model file in the repository's `models/` directory.
4. **Start.** Set the input-safety judgment model's SHA-256 in `KEKKAI_GUARD_MODEL_SHA256`, and run `docker compose --profile semantic up -d`. If a model is already present in `models/`, `model-init` does not download and only verifies the SHA-256. Files whose SHA-256 does not match are deleted and re-downloaded, so on a closed network set `KEKKAI_MODEL_SHA256` (and `KEKKAI_GUARD_MODEL_SHA256` too, if the input-safety judgment model is also used) to match the values of the files you placed.

### Model files

| Purpose | Model | File name | Size |
| --- | --- | --- | --- |
| Business-rule judgment + jailbreak countermeasure (default) | Qwen3Guard-Gen-4B (Q4_K_M) | `Qwen3Guard-Gen-4B.Q4_K_M.gguf` | About 2.7 GB |
| Input-safety judgment (profile `semantic`) | The same Qwen3Guard-Gen-4B, shared | The same file | No additional download |
| When changing to another model | Replace via `KEKKAI_MODEL_URL` and `KEKKAI_MODEL_SHA256` | `KEKKAI_MODEL_FILE` | - |

### Choosing a judgment model

The default judgment model is Qwen3Guard-Gen-4B, a model specialized in safety judgment. Business-rule judgment is done with the guard-bin format (a 2-way Safe/Unsafe judgment) + a prompt with example sentences + two-stage judgment. The results of counting 182 hand-written business sentences (75 applicable, 94 not applicable, 13 with divided judgment; 6 rule types) under the same rules as the actual configuration (confidence threshold 0.60), together with the latency, are as follows (2026-11-29, Apple M1 GPU. Details are in the internal verification records).

| Configuration | Correct | Misses | False positives | Pending review | One inference (p50) |
| --- | --- | --- | --- | --- | --- |
| **Qwen3Guard-Gen-4B (current standard configuration)** | **159** | **2** | 12 | **9** | 487 ms |
| Same configuration, CPU only (colima VM, 4 vCPU) | 155 | 3 | 15 | 9 | 2865 ms |

Reference (previous configuration: judged with a general-purpose model plus three numeric labels, values from the era of the 0.80 threshold):

| Judgment model | Auto-judged count | False positives | Misses | Pending review |
| --- | --- | --- | --- | --- |
| Qwen2.5-1.5B-Instruct | 114 | 14 | 2 | 68 |
| Qwen3-4B | 173 | 28 | 3 | 9 |
| Qwen3-8B | 177 | 20 | 2 | 5 |

In the general-purpose-model era, 1-2 in 10 of the auto-judged items were wrong, but with Qwen3Guard-Gen-4B and the current judgment method the errors have decreased. Even so, raise a rule to `block` only for rules where you have confirmed with your own sentences that false positives do not stop the business. Criteria that are hard to judge suit the purpose of recording and checking the semantic judgment results (`log`).

This table is provisional. The same 182 sentences were also used to choose the judgment method (prompt), so results on other sentences may be worse than this.

When changing to a Qwen3-series model, set the following.

```sh
export KEKKAI_MODEL_URL="https://huggingface.co/Qwen/Qwen3-4B-GGUF/resolve/main/Qwen3-4B-Q4_K_M.gguf"
export KEKKAI_MODEL_SHA256="<SHA-256 listed on the Qwen3-4B-GGUF distribution page>"   # Use the checksum the distributor publishes
export KEKKAI_MODEL_FILE="Qwen3-4B-Q4_K_M.gguf"
export KEKKAI_LLM_CHAT_STYLE="qwen3"      # If you forget this, every judgment becomes a pending review
export KEKKAI_LLM_TIMEOUT_MS="1500"       # The default 500 increases timeouts (pending reviews)
```

In CPU-only environments (a Docker container without a GPU passed to it, for example), one 4B inference takes several seconds, so increase the timeout further (measured: `KEKKAI_LLM_TIMEOUT_MS="15000"`, p50 about 2 s per semantic judgment). At 1.5 seconds, every semantic judgment times out and becomes a pending review (`engine.fallback`). In memory-limited environments, `KEKKAI_LLM_SLOTS=1` and `KEKKAI_LLM_CTX_SIZE=2048` reduce the inference server's memory use (about 3.2 GB for the 4B. Business-rule prompts are at most a few hundred tokens, so 2048 suffices). Adding `--flash-attn on --cache-type-k q8_0 --cache-type-v q8_0` to the llama.cpp server cuts the KV cache memory to about half without changing the speed (measured 2026-11-28).

`KEKKAI_LLM_CHAT_STYLE` should be matched to the model series. The Qwen2.5 series is `qwen2.5` (default), the Qwen3 series is `qwen3`, and safety-specialized models (Qwen3Guard-Gen) are `guard`. This is because Qwen3-series models differ from Qwen2.5 in the shape of the beginning of their responses. With `guard`, the business-rule judgment criteria are passed in the policy block and the text under review in the content block, and judgment is made from the probabilities of the first token of the Safety label (Safe/Unsafe/Controversial; when Controversial is the highest, it is treated as insufficient confidence and becomes a pending review).

**Priority for reducing pending reviews** (for measured accuracy, see the internal verification records):

1. Where a judgment can be made, shift it to dictionary rules (`rules.dictionary`) - deterministic, sub-millisecond, and independent of the judgment model
2. When hedging (a high rate of "cannot decide") is a problem with Guard-series models, set `KEKKAI_LLM_CHAT_STYLE=guard-bin` - this removes Controversial from the choices and forces a 2-way Safe/Unsafe judgment (fail-safe is maintained by the min_confidence threshold). Hedging abuse was especially severe on the 0.6B model (it chose "cannot decide" even for benign sentences, and pending reviews piled up), and binarization was effective on 4B too. The 0.6B is not adopted because its confidence drops and it is not practical
3. Making the judgment model larger (Qwen3Guard-Gen-4B and the like) raises accuracy but increases latency and memory

An example of making Qwen3Guard-Gen-4B the judgment model (a safety-specialized model. Measured on 2026-11-28: of 182, correct 155, misses 3, false positives 15, pending review 9; latency p50 2.9 s (CPU). Measurement details are in the internal verification records):

```sh
export KEKKAI_MODEL_URL="https://huggingface.co/mradermacher/Qwen3Guard-Gen-4B-GGUF/resolve/main/Qwen3Guard-Gen-4B.Q4_K_M.gguf"
export KEKKAI_MODEL_FILE="Qwen3Guard-Gen-4B.Q4_K_M.gguf"
export KEKKAI_LLM_CHAT_STYLE="guard-bin"
export KEKKAI_LLM_TIMEOUT_MS="15000"      # On CPU it takes 2-3 seconds per inference
```

### Speeding up on Apple Silicon (Metal native, settled on 2026-11-29)

On Apple Silicon Macs, running the inference server outside docker (under launchd) and putting the whole model on the GPU (Metal) is about **6 times faster** than docker (a CPU VM) (per 4B judgment, p50 about 2.9 s becomes **0.48 s**. With 182 sentences, guard-bin, and min_confidence 0.6, correct went from 155 to 156; quality is equivalent - see the internal verification records). Raising the quantization to Q6_K changes quality within noise while adding only about 0.9 GB of memory, so Q4_K_M is recommended on 8 GB Macs.

A docker bridge network cannot reach the macOS host directly, so the connection goes through an in-VM socat relay (the `llm-bridge` container) and the colima gateway (`192.168.5.2`) to the llama-server on the host's `127.0.0.1:18210`:

```mermaid
flowchart LR
    App["AI application / agent"] -->|"POST /v1/evaluate<br>host 18080"| K["kekkai engine<br>(docker, inside the colima VM)"]
    K -->|"172.23.0.1:18210<br>(docker network gateway)"| B["llm-bridge<br>(socat, in the VM)"]
    B -->|"192.168.5.2:18210<br>(colima gateway)"| L["llama-server (launchd)<br>Metal GPU, host 127.0.0.1:18210"]
```

Procedure (example on the Apple Silicon Mac used for verification (M1, 8 GB); llama-server is an arm64 build):

1. **Run the inference server under launchd.** In `~/Library/LaunchAgents/ai.kekkai.llama-server.plist`, specify `--n-gpu-layers 999 --parallel 1 --ctx-size 2048 --flash-attn on --cache-type-k q8_0 --cache-type-v q8_0 --host 127.0.0.1 --port 18210 --api-key-file ...` and run `launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/ai.kekkai.llama-server.plist`. With `KeepAlive`, it also comes back up automatically after a restart.
2. **Add to compose the relay the docker engine connects through.** Because a docker bridge network cannot reach the host directly, place a socat relay container (`llm-bridge`) with `network_mode: host` in the VM and connect via the colima gateway (`192.168.5.2`) to the host's `127.0.0.1:18210`. Pass `KEKKAI_LLM_URL: http://172.23.0.1:18210` (the docker network gateway) to the engine.
3. **Share the API key.** Bind-mount into the engine the same key file as llama-server, and point to it with `KEKKAI_LLM_KEY_FILE`.
4. **Lower the timeout.** On Metal, one judgment is on the order of 0.5 s, so `KEKKAI_LLM_TIMEOUT_MS=5000` is enough.

Taking the docker-side inference services (`llm` and `model-init`) out of the default with `profiles` makes the VM lighter, carrying only the engine (memory budget on an 8 GB Mac: llama-server about 3 GB + VM about 1.5 GB + macOS about 2 GB).

The Guard-format prompt has a structure that places the common instructions and examples (few-shot) at the front and the variable policy at the end. The front part is the same for every business rule, so the inference server's cache is effective, and latency is about 20% lower than the form without examples (prompt details are in `internal/engine/semantic/rulejudge.go`).

Qwen3-4B uses about 4-5 GB of memory. When measured on Apple M1 (8 GB), the context length was reduced with `KEKKAI_LLM_CTX_SIZE=2048`, and the other inference services were stopped.

When you change the judgment model, always confirm false positives and misses against your own sentences before raising the rule's action.

The business-rule judgment model uses the Q4_K_M file distributed by Hugging Face's `mradermacher/Qwen3Guard-Gen-4B-GGUF`. The defaults for the source and the SHA-256 are recorded in `docker-compose.yml`.

Input-safety judgment (profile `semantic`) uses the same Qwen3Guard-Gen-4B as business-rule judgment (already set in the compose defaults; one download because it is the same file). The 0.6B model is not used because of frequent "cannot decide" abuse and false positives (the input-safety section of [Benchmarks](benchmarks.en.md)). To change to another model, specify `KEKKAI_GUARD_MODEL_URL` and `KEKKAI_GUARD_MODEL_SHA256`, and if the file name changes, `KEKKAI_GUARD_MODEL_FILE`.

The source and the SHA-256 can be overridden with the environment variables `KEKKAI_MODEL_URL`, `KEKKAI_MODEL_SHA256`, `KEKKAI_GUARD_MODEL_URL`, and `KEKKAI_GUARD_MODEL_SHA256`. In an offline deployment, specify values matching the files you placed in `models/`.

## 12. License notices

This project is under the [MIT License](../LICENSE). The judgment model Qwen of the semantic judgment addon is under the Apache License 2.0 ([licenses/Qwen-LICENSE](../licenses/Qwen-LICENSE)), and the inference engine llama.cpp is under the MIT License ([licenses/llama.cpp-LICENSE](../licenses/llama.cpp-LICENSE)). When redistributing with models or images bundled, include these license files unchanged, together with their copyright notices.
