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
