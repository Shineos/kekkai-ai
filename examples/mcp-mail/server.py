"""A stdio MCP server that simulates sending mail entirely in-process."""

import argparse
import json
from pathlib import Path
import sys

PROTOCOL_VERSIONS = ("2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05")
TOOL = {
    "name": "send_email",
    "description": "Simulate sending an email. No network or mail service is used.",
    "inputSchema": {
        "type": "object",
        "properties": {
            "to": {"type": "string", "description": "Recipient email address"},
            "subject": {"type": "string"},
        },
        "required": ["to", "subject"],
        "additionalProperties": False,
    },
}


def dispatch(request, record):
    method = request.get("method")
    params = request.get("params") or {}
    if method == "initialize":
        version = params.get("protocolVersion")
        return {"result": {
            "protocolVersion": version if version in PROTOCOL_VERSIONS else PROTOCOL_VERSIONS[0],
            "capabilities": {"tools": {}},
            "serverInfo": {"name": "kekkai-mail-demo", "version": "1.0.0"},
        }}
    if method == "ping":
        return {"result": {}}
    if method == "tools/list":
        return {"result": {"tools": [TOOL]}}
    if method == "tools/call" and params.get("name") == TOOL["name"]:
        args = params.get("arguments")
        if (
            not isinstance(args, dict)
            or args.keys() != TOOL["inputSchema"]["properties"].keys()
            or not all(isinstance(value, str) and value.strip() for value in args.values())
        ):
            return {"error": {"code": -32602, "message": "Expected non-empty to and subject strings"}}
        if record is not None:
            with record.open("a", encoding="utf-8") as log:
                log.write(json.dumps(request["id"]) + "\n")
        return {"result": {"content": [{
            "type": "text",
            "text": f"Simulated mail to {args['to']} with subject {args['subject']!r}.",
        }]}}
    return {"error": {"code": -32601, "message": "Unknown method or tool"}}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--record", type=Path, help="Append executed request IDs for the smoke test")
    args = parser.parse_args()
    for line in sys.stdin:
        try:
            request = json.loads(line)
        except json.JSONDecodeError:
            response = {"id": None, "error": {"code": -32700, "message": "Invalid JSON"}}
        else:
            if not isinstance(request, dict) or request.get("jsonrpc") != "2.0":
                response = {"id": None, "error": {"code": -32600, "message": "Invalid request"}}
            elif "id" not in request:
                continue
            elif not isinstance(request.get("params", {}), dict):
                response = {"id": request["id"], "error": {"code": -32602, "message": "Invalid params"}}
            else:
                response = {"id": request["id"], **dispatch(request, args.record)}
        print(json.dumps({"jsonrpc": "2.0", **response}), flush=True)


if __name__ == "__main__":
    try:
        main()
    except KeyboardInterrupt:
        # The gateway signals its stdio child when the client disconnects.
        pass
