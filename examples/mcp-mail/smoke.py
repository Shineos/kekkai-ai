"""Exercise Kekkai-AI and the simulated mail tool through the real MCP gateway."""

import argparse
from http.client import HTTPConnection, HTTPSConnection
import json
import os
from pathlib import Path
from queue import Empty, Queue
import secrets
import subprocess
import sys
import tempfile
from threading import Thread
from time import monotonic, sleep
from urllib.parse import urlsplit


class CheckFailed(Exception):
    pass


def check(condition, message):
    if not condition:
        raise CheckFailed(message)


def request(base, path, key, data=None):
    headers = {"Authorization": f"Bearer {key}"}
    body = None
    if data is not None:
        headers["Content-Type"] = "application/json"
        body = json.dumps(data)
    connection = HTTPSConnection if base.scheme == "https" else HTTPConnection
    api = connection(base.hostname, base.port, timeout=4)
    try:
        api.request("POST" if data is not None else "GET", path, body, headers)
        response = api.getresponse()
        check(response.status == 200, f"{path} returned HTTP {response.status}")
        return json.load(response)
    finally:
        api.close()


class MCPClient:
    def __init__(self, gateway):
        self.gateway = gateway
        self.responses = Queue()
        self.reader = Thread(target=self.read, daemon=True)
        self.reader.start()

    def read(self):
        for line in self.gateway.stdout:
            self.responses.put(line)
        self.responses.put(None)

    def send(self, method, msg_id=None, params=None):
        message = {"jsonrpc": "2.0", "method": method}
        if msg_id is not None:
            message["id"] = msg_id
        if params is not None:
            message["params"] = params
        self.gateway.stdin.write(json.dumps(message) + "\n")
        self.gateway.stdin.flush()

    def result(self, msg_id):
        try:
            raw = self.responses.get(timeout=10)
        except Empty:
            raise CheckFailed(f"No MCP response for request {msg_id}") from None
        check(raw is not None, "The gateway exited before responding")
        response = json.loads(raw)
        check(response.get("id") == msg_id and "result" in response, f"Unexpected MCP response for {msg_id}")
        return response["result"]


def pending_review(base, key, call_id):
    deadline = monotonic() + 8
    while monotonic() < deadline:
        response = request(base, "/v1/reviews?status=pending&tool=send_email&limit=100", key)
        for review in response["reviews"]:
            for item in review.get("items", ()):
                # The gateway records the JSON-RPC id as raw JSON, so a string id keeps its quotes.
                if item.get("tool_call_id") == json.dumps(call_id):
                    check(
                        "tool.external_recipient" in item["matched_rules"],
                        "The pending review did not match the external recipient rule",
                    )
                    return review["review_id"]
        sleep(0.2)
    raise CheckFailed("No pending review for the demo call. Verify the bundled policy is active.")


def recorded_ids(record):
    if not record.exists():
        return []
    return [json.loads(line) for line in record.read_text(encoding="utf-8").splitlines()]


def check_audit(base, key, review_status):
    created = set()
    decided = set()
    cursor = 0
    deadline = monotonic() + 10
    while monotonic() < deadline:
        page = request(base, f"/v1/audit?limit=500&after={cursor}", key)
        for event in page["events"]:
            review_id = event.get("review_id")
            if review_id not in review_status:
                continue
            if event["event_type"] == "review.created":
                created.add(review_id)
            if event["event_type"] == "review.decided":
                payload = event["payload"]
                check(payload["status"] == review_status[review_id], "Unexpected status in the audit event")
                check(payload["decided_by"] == "mcp-mail-smoke", "Missing smoke test approver in audit")
                decided.add(review_id)
        if not page["has_more"] or decided == review_status.keys():
            break
        cursor = page["next_after"]
    check(created == decided == review_status.keys(), "Missing review creation or decision in the audit log")


def exercise(client, base, approver_key, record):
    client.send("initialize", 1, {
        "protocolVersion": "2025-11-25",
        "capabilities": {},
        "clientInfo": {"name": "kekkai-mail-smoke", "version": "1.0.0"},
    })
    check(client.result(1)["serverInfo"]["name"] == "kekkai-mail-demo", "Unexpected MCP server")
    client.send("notifications/initialized")
    client.send("tools/list", 2)
    check(any(tool["name"] == "send_email" for tool in client.result(2)["tools"]), "Mail tool is missing")

    run_id = secrets.token_hex(8)
    executed = [f"internal-{run_id}"]
    client.send("tools/call", executed[0], {
        "name": "send_email",
        "arguments": {"to": "demo@example.co.jp", "subject": "Internal mail"},
    })
    result = client.result(executed[0])
    check(not result.get("isError") and recorded_ids(record) == executed, "Internal mail did not pass")
    print("PASS internal call reached the simulated mail tool", flush=True)

    review_status = {}
    for action, status in (("approve", "approved"), ("reject", "rejected")):
        call_id = f"{action}-{run_id}"
        to = "demo@external.example"
        subject = f"External mail to {action}"
        client.send("tools/call", call_id, {
            "name": "send_email",
            "arguments": {"to": to, "subject": subject},
        })
        review_id = pending_review(base, approver_key, call_id)
        check(client.responses.empty() and recorded_ids(record) == executed, f"{call_id} ran while pending")
        review = request(base, f"/v1/reviews/{review_id}/{action}", approver_key, {"approver": "mcp-mail-smoke"})
        check(review["status"] == status, f"The review did not become {status}")
        review_status[review_id] = status
        result = client.result(call_id)
        if action == "approve":
            executed.append(call_id)
            text = result["content"][0]["text"]
            check(not result.get("isError") and to in text and subject in text, "Approved call did not return original arguments")
        else:
            check(result.get("isError") is True, "Rejected call returned a successful tool result")
        check(recorded_ids(record) == executed, f"Unexpected upstream executions after {action}")
        print(f"PASS external call was held and then {status} ({review_id})", flush=True)

    check_audit(base, approver_key, review_status)
    print("PASS audit contains both review creation and decision events", flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--kekkai", default="kekkai", help="Path to the gateway binary or its name on PATH")
    parser.add_argument("--url", default="http://127.0.0.1:8080", help="Kekkai-AI API base URL")
    args = parser.parse_args()
    base = urlsplit(args.url)
    if (
        base.scheme not in ("http", "https") or not base.hostname or base.username is not None
        or base.path not in ("", "/") or base.query or base.fragment
    ):
        parser.error("--url must be a Kekkai-AI origin")
    approver_key = os.environ.get("KEKKAI_APPROVER_KEY")
    if not approver_key or not os.environ.get("KEKKAI_EVALUATOR_KEY"):
        parser.error("set KEKKAI_EVALUATOR_KEY and KEKKAI_APPROVER_KEY")
    gateway_env = os.environ.copy()
    for key in ("KEKKAI_APPROVER_KEY", "KEKKAI_APPROVER_KEYS", "KEKKAI_ADMIN_KEYS"):
        gateway_env.pop(key, None)

    with tempfile.TemporaryDirectory(prefix="kekkai-mcp-mail-") as temp:
        record = Path(temp) / "executed.jsonl"
        command = [
            args.kekkai, "mcp-gateway", "--kekkai-url", args.url, "--",
            sys.executable, str(Path(__file__).with_name("server.py").resolve()), "--record", str(record),
        ]
        with subprocess.Popen(
            command, stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True, env=gateway_env,
        ) as gateway:
            try:
                exercise(MCPClient(gateway), base, approver_key, record)
            finally:
                gateway.stdin.close()
                try:
                    gateway.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    gateway.kill()
                    gateway.wait()


if __name__ == "__main__":
    try:
        main()
    except (CheckFailed, OSError, ValueError) as error:
        sys.exit(f"MCP mail smoke test failed: {error}")
