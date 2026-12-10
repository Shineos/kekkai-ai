# Security policy

Kekkai-AI is a guardrail that sits in front of AI agents and reviews tool calls.
We take reports about the engine, the MCP gateway, the admin UI, the Python SDK,
and the published container image and binaries seriously.

## Supported versions

Before 1.0, only the latest release receives security fixes.

| Version | Supported |
| --- | --- |
| latest release (0.3.x) | Yes |
| older releases | No (upgrade to the latest) |

## Reporting a vulnerability

Use GitHub's private vulnerability reporting:

1. Open <https://github.com/Shineos/kekkai-ai/security/advisories/new>.
2. Describe the issue with the affected version or commit, the platform, and the
   steps to reproduce.

Please do not open a public issue for a suspected vulnerability, and do not
include real API keys, personal data, or production payloads in the report.
Synthetic reproductions are enough.

## What to expect

These are targets for a small maintainer team, not a contractual SLA:

| Stage | Target |
| --- | --- |
| Acknowledge the report | within 72 hours |
| Initial assessment | within 7 days |
| Fix for high-severity issues | within 30 days |

We will tell you if a target cannot be met. When a fix ships, we publish a
GitHub Security Advisory and credit the reporter unless you ask otherwise.
There is no bug bounty.

## Scope

In scope:

- The review engine and policy evaluation (`internal/`)
- The MCP gateway (`kekkai mcp-gateway`)
- The admin UI and its API (`/admin/`, `/v1/`)
- The Python SDK (`sdk/python`)
- The container image and release binaries published from this repository

Out of scope:

- Vulnerabilities in third-party dependencies. Report them upstream; we will
  update the dependency when a fixed version is available.
- Findings that require a misconfiguration already documented as unsupported
  (for example, exposing the HTTP API directly to the internet without TLS).
- Automated scanner output without a demonstrated impact.

## Hardening notes

- Put TLS in front of the API when it is reachable from other hosts. The server
  speaks HTTP.
- Keep approver and admin keys out of the environment of the MCP child process
  (see [docs/mcp.md](docs/mcp.md)).
- Bind the published port to loopback unless you intend to expose the API:
  `-p 127.0.0.1:8080:8080`.
