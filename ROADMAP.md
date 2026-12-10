# Roadmap

This is a public, high-level roadmap. Dates are not committed; priorities
shift with user feedback — please open a
[discussion](https://github.com/Shineos/kekkai-ai/discussions) if something
here matters to you.

## Done

- Three-layer judgment pipeline (structural tool-call checks, Japanese PII
  patterns, optional semantic judgment addon)
- Human-in-the-loop approvals via API and Slack approve/reject buttons
- Embedded admin UI, hash-chained audit log
- Core-only default startup; semantic addon as a compose profile
- **Python client SDK** — zero-dependency sync client for evaluate / review /
  approve / cancel ([sdk/python](sdk/python))
- **LangChain integration example** — pre/post-LLM gates that hold execution
  until a human approves ([examples/langchain](examples/langchain))
- **MCP gateway** — `kekkai mcp-gateway` reviews every `tools/call` in front of
  MCP servers and holds calls for human approval
  ([docs/mcp.md](docs/mcp.md) / [docs/mcp.en.md](docs/mcp.en.md))
- **API key issuance** — admin keys can issue / list / revoke evaluator and
  approver keys with labels, from the admin UI or the API; revocation is
  instant and every change is written to the audit log
- **MCP mail demo** — a simulated mail tool and a smoke test that exercise
  hold → approve / reject through the real gateway
  ([examples/mcp-mail](examples/mcp-mail))
- **Release binaries** — prebuilt `kekkai` for Linux and macOS (AMD64 / ARM64)
  attached to each [GitHub Release](https://github.com/Shineos/kekkai-ai/releases)
- **Container image** — `ghcr.io/shineos/kekkai-ai` for Linux AMD64 / ARM64,
  published per release with the admin UI and the default policy
- **Three-minute quickstart** — [`examples/quickstart.sh`](examples/quickstart.sh)
  starts the published image and shows ALLOW / HUMAN_REVIEW / BLOCK

## Next

- **MCP over streamable HTTP** — the gateway currently speaks stdio; remote MCP
  servers over HTTP come next
- **Framework integration examples** — LangGraph / Dify

## Considering

- Microsoft Teams approval notifications
- PII detection beyond Japanese
- Batched/better callback delivery (resend API, per-callback URLs)
- Admin UI extensions (audit filters, localization)

Items under "Considering" are not committed. Items under "Next" are
planned for the upcoming minor versions.
