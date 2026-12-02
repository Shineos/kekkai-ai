# MCP gateway (tools/call review proxy)

Kekkai-AI ships a gateway that sits between an MCP (Model Context Protocol)
client and an MCP server and **reviews every `tools/call` through Kekkai-AI
before forwarding it**. `tools/list`, `resources/*` and `prompts/*` pass
through untouched.

```text
MCP client (Claude Code / Desktop, ...)
      │ stdio
      ▼
kekkai mcp-gateway ── review ──> Kekkai-AI (separate process, fully on-prem)
      │ forward                     ▲ ALLOW / BLOCK / HUMAN_REVIEW
      ▼                             └ HUMAN_REVIEW holds the call until a human decides
target MCP server (child process)
```

The Kekkai-AI principle is unchanged — it only returns verdicts. **Enforcement
(not forwarding) happens in this gateway.**

## Usage

Prerequisites:

1. A running Kekkai-AI server (`docker compose up -d --wait`)
2. **The `kekkai` command on the client machine** (the build that includes mcp-gateway):

   ```bash
   # mcp-gateway ships in v0.3.0 and later.
   # Older tags fail with: unknown command: mcp-gateway
   go install github.com/Shineos/kekkai-ai/cmd/kekkai@latest
   ```

   (Until the v0.3.0 tag exists, use `@main` or build from the repository.)

Only `--kekkai-url` (it has a default) and the target command after `--` are required.
The minimal form first:

```bash
export KEKKAI_EVALUATOR_KEY=ek_xxx   # prefer the env var; argv is visible via ps

# When the Kekkai server runs on the same host (the default http://127.0.0.1:8080):
kekkai mcp-gateway -- npx -y @modelcontextprotocol/server-filesystem /tmp
```

Full-flag example (for a remote MCP server, the [one-line setup](#example-2-guarding-an-mcp-server-on-a-remote-host-recommended--the-client-config-is-one-line) is recommended instead):

```bash
kekkai mcp-gateway \
  --kekkai-url http://127.0.0.1:8080 \
  --review-timeout-ms 30000 \
  --max-message-bytes 262144 \
  --max-concurrent-holds 32 \
  --metrics-listen 127.0.0.1:9091 \
  -- npx -y @modelcontextprotocol/server-filesystem /tmp
```

`--kekkai-url` is the address of the Kekkai server **reachable from the host where you
run this command** (the value above is the default for a server on the same host).

Using it from Claude Code (the `claude mcp add` equivalent):

```json
{
  "mcpServers": {
    "kekkai-mcp-server": {
      "type": "stdio",
      "command": "kekkai",
      "args": ["mcp-gateway", "--", "npx", "-y", "@modelcontextprotocol/server-filesystem", "/tmp"],
      "env": { "KEKKAI_EVALUATOR_KEY": "ek_xxx" }
    }
  }
}
```

### Flags

| Flag | Default | Description |
| --- | --- | --- |
| `--kekkai-url` | `http://127.0.0.1:8080` | Review API URL (http/https, no query or credentials) |
| `--kekkai-evaluator-key` | (none) | Evaluator key. **Falls back to the `KEKKAI_EVALUATOR_KEY` env var**; prefer the env var in production |
| `--review-timeout-ms` | 30000 | How long a HUMAN_REVIEW call is held. On timeout the call is refused (fail-closed) |
| `--evaluate-timeout-ms` | 5000 | Per-request review API timeout. Unreachable, non-2xx and timeouts are all refused |
| `--max-message-bytes` | 262144 | Per-message size limit; oversized messages get a JSON-RPC error |
| `--max-concurrent-holds` | 32 | Cap on concurrently held calls; excess is refused immediately |
| `--metrics-listen` | (off) | Address for `/metrics`. **Loopback only** (no auth) |

## What goes in each config field

Each field of the `mcpServers` entry and how to choose its value in production:

| Field | What to set | Where the value comes from |
| --- | --- | --- |
| `<server name>` | **A display name of your choice** shown in Claude Code (`kekkai-guarded-tools`, a host name, anything) | You decide |
| `type` | Always `"stdio"` | — |
| `command` | **The kekkai binary on the client machine.** Install it with `go install github.com/Shineos/kekkai-ai/cmd/kekkai@latest` and use `kekkai` from your PATH | `go install` or the release page |
| `"mcp-gateway"` and after it in `args` | **The launch command of the MCP server you want guarded.** Move the `command` and `args` you already configured for that server to after `--` (e.g. `npx -y @modelcontextprotocol/server-filesystem /tmp`) | That MCP server's existing config |
| `--kekkai-url` | The review API URL, **reachable from the gateway** (e.g. `http://kekkai.internal.example.com:8080`). For a remote MCP server, **the recommended setup puts the gateway on that host** (example 2) — this flag then only points at the host's loopback address, with no port forwards | Your Kekkai-AI deployment |
| `env.KEKKAI_EVALUATOR_KEY` | **An evaluator key issued from the admin UI** (the "Keys" tab under `/admin/`, prefix `ek_`). Give it a label like `mcp-gateway@client-pc`; the plaintext is shown once at issuance — copy it into this field. Revoke / re-issue any time from the same tab | Issued in the admin UI (issuing requires an admin key) |

### Example 1: guarding an MCP server on the same machine (most common)

```json
{
  "mcpServers": {
    "kekkai-mcp-server": {
      "type": "stdio",
      "command": "kekkai",
      "args": [
        "mcp-gateway",
        "--kekkai-url", "http://kekkai.internal.example.com:8080",
        "--", "npx", "-y", "@modelcontextprotocol/server-filesystem", "/tmp"
      ],
      "env": { "KEKKAI_EVALUATOR_KEY": "ek_…" }
    }
  }
}
```

### Example 2: guarding an MCP server on a remote host (recommended — the client config is one line)

When the MCP server runs on a remote host, **put the gateway on that host too**. Prepare
once, on the host:

1. **Run the Kekkai-AI server persistently** (launchd / systemd)
2. **A gateway launcher script** (the evaluator key is read from a file on the host):

   ```sh
   #!/bin/sh
   cd "$(dirname "$0")"
   export KEKKAI_EVALUATOR_KEY=$(cat .evaluator-key)
   exec ./kekkai mcp-gateway --kekkai-url http://127.0.0.1:8080 -- python3 mcp_server.py
   ```

3. The MCP server itself you want guarded (`mcp_server.py` above)

Issue the evaluator key from the admin UI (`/admin/`, "Keys" tab) and save it to
`.evaluator-key` (chmod 600).

The client config is then **a single ssh line**. No kekkai binary on the client, and no
tunnel needed even if the review API listens on loopback — the gateway connects to both
the review API and the MCP server inside the same host:

```json
{
  "mcpServers": {
    "kekkai-mcp-server": {
      "type": "stdio",
      "command": "ssh",
      "args": ["user@server.internal.example.com", "~/kekkai-tools/start-gateway.sh"]
    }
  }
}
```

Revoke / re-issue keys from the admin UI and swap the key file on the host. The key never
lives in the client's config file.

## Behavior per verdict

| Verdict | Gateway behavior |
| --- | --- |
| ALLOW | Forwarded to the target MCP server; the response is passed back |
| BLOCK | Not forwarded. The tool result is `Blocked by Kekkai-AI: <rule ID>` (`isError: true`, `kekkai_blocked: true`) |
| HUMAN_REVIEW | A review record is created and **the call is held until a human decides** via the admin UI `/admin/` or Slack approve buttons. Approve → forwarded; reject / cancel / expiry / timeout → refused without forwarding |

- Unreachable server, rate limiting, other non-2xx responses and review
  timeouts are **all fail-closed** (never forwarded).
- Every path that abandons a hold (timeout, shutdown, cancellation, child
  process death) cancels the review record, so no approval is left pending for
  a request that will never run.
- After approval, the gateway verifies the recorded `request_hash` matches the
  held request before forwarding.

## Policy guidance for gateway users (important)

The bundled policy sets `unknown_tool: review`. **Left as-is, every
`tools/call` for tools not in the policy becomes a HUMAN_REVIEW (a 30-second
hold by default), which makes the agent unusable** and floods approvers with
pending reviews and notifications (the "approver fatigue" in the threat model).

- To explore tools interactively: shorten `--review-timeout-ms`, or set
  `unknown_tool: allow` and define the important tools explicitly.
- To require human approval in production: configure the Slack integration and
  define the tools you want reviewed explicitly (the `tools:` section and
  [docs/policy-configuration.en.md](policy-configuration.en.md)).
- For production agent paths, consider **opaque blocking** (do not show rule
  IDs to the LLM) so it cannot learn to evade detections. Planned for a future
  release.

## Not reviewed (important)

- **`resources/*` and `prompts/*` are not reviewed.** Some MCP servers expose
  the same capabilities through resources, which makes them a **bypass path**.
  Design your policy and resource exposure together (threat model T20).
- Tool execution **results** are not reviewed (out of scope for v1).

## Metrics

Only when `--metrics-listen` is set, Prometheus-format metrics are published at
`http://<addr>/metrics` (loopback only, no auth):

- `kekkai_mcp_calls_total{result="allowed|blocked|held|hold_timeout|cancelled|unreachable|error"}`
- `kekkai_mcp_hold_seconds` (hold duration)
