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

1. A running Kekkai-AI server (`docker compose up -d --wait`). With Compose, the evaluator key is the value you set as `KEKKAI_API_KEY`.

   To run the server natively from a [GitHub Releases](https://github.com/Shineos/kekkai-ai/releases) binary (v0.3.0 and later), run the following from the extracted directory (port 8080 must be free):

   ```bash
   export KEKKAI_EVALUATOR_KEYS="$(openssl rand -hex 32)"
   export KEKKAI_APPROVER_KEYS="$(openssl rand -hex 32)"
   # Show the generated keys. The evaluator key starts the gateway; the approver key signs in to the admin UI.
   printf 'evaluator: %s\napprover:  %s\n' "$KEKKAI_EVALUATOR_KEYS" "$KEKKAI_APPROVER_KEYS"
   KEKKAI_POLICY_PATH="$PWD/guard_policy.yaml" KEKKAI_DB_PATH="$PWD/kekkai.db" \
     KEKKAI_LISTEN_ADDR=127.0.0.1:8080 ./kekkai serve
   ```

   The server keeps running in this shell, so start the gateway in a separate shell.

2. **The `kekkai` command on the host that runs the gateway.** Tags through v0.2.0 predate the gateway.

   ```bash
   go install github.com/Shineos/kekkai-ai/cmd/kekkai@v0.3.0
   kekkai version
   ```

   The [GitHub Releases](https://github.com/Shineos/kekkai-ai/releases) archives for
   Linux, macOS, and Windows (AMD64 and ARM64) also contain `kekkai`; the Windows
   archive is a zip with `kekkai.exe`. Unpack one if you do not want to install Go.

   Go installs `kekkai` in `GOBIN`, or in `$(go env GOPATH)/bin` when `GOBIN` is unset.
   `kekkai version` shows the version you installed (a `@main` build reports a
   pseudo-version derived from the latest tag and the commit, such as `v0.2.1-0.2026…`).
   v0.3.0 and later, and `@main`, include the gateway (`kekkai help` lists `mcp-gateway`).

   Use a `go install` build as the gateway only. `kekkai serve` also runs, but the admin UI
   assets are not embedded (build artifacts are not part of the repository). Use the admin UI
   from Compose, the published image (`ghcr.io/shineos/kekkai-ai`), or a
   [GitHub Releases](https://github.com/Shineos/kekkai-ai/releases) binary; the image and the
   releases binary embed the admin UI and can serve as both the gateway and the server. On macOS, a
   downloaded binary may be quarantined; if it is refused, run
   `xattr -d com.apple.quarantine ./kekkai`.

The gateway requires an evaluator key and the target command after `--`. With Compose, set
`KEKKAI_EVALUATOR_KEY` to your `KEKKAI_API_KEY`; with a native server, use the evaluator key
printed above. The [MCP mail demo](../examples/mcp-mail/README.en.md) lets you try approvals
with simulated mail.

The gateway does not pass `KEKKAI_*` environment variables to the child process. Neither the
evaluator key nor approver/admin keys are visible to the MCP server, so starting the gateway
from a shell that has the approver key set is fine. Use `--pass-env NAME` for any variable the
child needs, or `--inherit-env` to restore the old full inheritance.

```bash
export KEKKAI_EVALUATOR_KEY="$KEKKAI_API_KEY"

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
      "env": { "KEKKAI_EVALUATOR_KEY": "YOUR_EVALUATOR_KEY" }
    }
  }
}
```

A gateway launched from a client's config also keeps `KEKKAI_*` away from the child process
(unless `--inherit-env` is set).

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
| `--pass-env` | (none) | Environment variable name to pass to the child; repeatable. `KEKKAI_*` is not passed by default |
| `--inherit-env` | off | Pass the gateway's whole environment to the child (takes precedence over `--pass-env`) |

## What goes in each config field

Each field of the `mcpServers` entry and how to choose its value in production:

| Field | What to set | Where the value comes from |
| --- | --- | --- |
| `<server name>` | **A display name of your choice** shown in Claude Code (`kekkai-guarded-tools`, a host name, anything) | You decide |
| `type` | Always `"stdio"` | — |
| `command` | `kekkai` on your PATH for a local gateway, or `ssh` as shown in example 2 for a remote gateway | [Installation steps](#usage) |
| `"mcp-gateway"` and after it in `args` | **The launch command of the MCP server you want guarded.** Move the `command` and `args` you already configured for that server to after `--` (e.g. `npx -y @modelcontextprotocol/server-filesystem /tmp`) | That MCP server's existing config |
| `--kekkai-url` | The review API URL, **reachable from the gateway** (e.g. `http://kekkai.internal.example.com:8080`). For a remote MCP server, **the recommended setup puts the gateway on that host** (example 2) — this flag then only points at the host's loopback address, with no port forwards | Your Kekkai-AI deployment |
| `env.KEKKAI_EVALUATOR_KEY` | An evaluator key accepted by the server. To issue a dedicated key for the gateway, set `KEKKAI_ADMIN_KEYS` and use the Keys tab under `/admin/` | Compose's `KEKKAI_API_KEY`, one of the server's `KEKKAI_EVALUATOR_KEYS`, or a key issued in the admin UI |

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
      "env": { "KEKKAI_EVALUATOR_KEY": "YOUR_EVALUATOR_KEY" }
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

Save an evaluator key accepted by the server to `.evaluator-key` (chmod 600).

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

For a key issued in the admin UI, use the same UI to revoke it or issue a replacement.
After rotating the key, update the key file on the host, where the key is managed.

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
