# MCP demo: approving a simulated email send

With the bundled policy, mail to an internal domain runs right away and mail to an
external domain waits for approval. The demo simulates the result, so no SMTP server or
external service is needed. It runs on the Python 3.9+ standard library alone.

日本語: [README.md](README.md)

## Connect

Start Kekkai-AI with the bundled policy and get a `kekkai` build that includes
`mcp-gateway` (see the [MCP guide](../../docs/mcp.en.md#usage)). With Compose, the
evaluator key is the `KEKKAI_API_KEY` you set when starting the stack.

```sh
# Run from the repository root
export KEKKAI_EVALUATOR_KEY="$KEKKAI_API_KEY"
env -u KEKKAI_APPROVER_KEY -u KEKKAI_APPROVER_KEYS -u KEKKAI_ADMIN_KEYS \
  kekkai mcp-gateway --review-timeout-ms 120000 -- python3 "$PWD/examples/mcp-mail/server.py"
```

This is the stdio command an MCP client launches. Put the same command and arguments in
the client's config and pass the evaluator key in the environment. For a remote host, the
SSH example in the [MCP guide](../../docs/mcp.en.md) works.

The gateway's child process inherits its environment, so the command above removes the
approver and admin keys with `env -u` before starting. When launching from a client
config, start the client from a shell where those keys are not set.

1. Ask the client to send mail to `demo@example.co.jp` with the subject "Internal test".
   When allowed, the tool returns the simulated result.
2. Ask it to send mail to `demo@external.example` with the subject "External test".
3. Sign in to the [admin UI](http://127.0.0.1:8080/admin/) with the approver key and
   approve the pending operation. The simulated result comes back, and both the review
   and its decision are recorded in the audit log.
4. Ask for the external send again, and reject it this time. The client gets an error and
   the send is never simulated.

## Automated test

Run it against a test instance started with the bundled policy. The test creates review
and decision records.

```sh
# Set KEKKAI_EVALUATOR_KEY and KEKKAI_APPROVER_KEY in the environment first
python3 examples/mcp-mail/smoke.py --kekkai /path/to/kekkai --url http://127.0.0.1:8080
```

It checks the tool list, the internal pass, and the external hold with approval and
rejection, against the real gateway and review API. The IDs of the calls that actually
reached the tool are written to a temporary file, so the test confirms that unapproved
and rejected calls never arrive.
