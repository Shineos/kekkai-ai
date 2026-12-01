"""SDKクライアントのテスト。標準ライブラリの http.server でフェイクサーバーを立てる。"""

import json
import socket
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

import pytest

from kekkai.client import Kekkai
from kekkai.exceptions import ApiError, AuthError, RateLimitError, TransportError
from kekkai.models import Review, ReviewList, Verdict

EVALUATE_OK = {
    "decision": "HUMAN_REVIEW",
    "evaluation_id": "ev-1",
    "policy_version": "default-ja",
    "request_hash": "abc123",
    "degraded": False,
    "items": [
        {
            "index": 2,
            "kind": "tool_call",
            "decision": "HUMAN_REVIEW",
            "tool_call_id": "call_1",
            "tool": "send_email",
            "matched_rules": ["tool.not_allowlisted"],
        },
    ],
    "reasons": [{"rule": "tool.not_allowlisted", "reason": "許可リストにないツール"}],
    "latency_ms": 12.5,
    "review_id": "rv-1",
}

REVIEW_PAYLOAD = {
    "review_id": "rv-1",
    "status": "pending",
    "created_at": "2026-12-02T00:00:00Z",
    "expires_at": "2026-12-02T00:05:00Z",
    "evaluation_id": "ev-1",
    "policy_version": "default-ja",
    "request_hash": "abc123",
    "items": EVALUATE_OK["items"],
    "reasons": EVALUATE_OK["reasons"],
}

LIST_PAYLOAD = {"reviews": [REVIEW_PAYLOAD], "total": 1, "limit": 20, "offset": 0}


class FakeHandler(BaseHTTPRequestHandler):
    def log_message(self, fmt, *args):
        pass

    def _record(self, body=None):
        self.server.requests.append({
            "path": self.path,
            "method": self.command,
            "auth": self.headers.get("Authorization"),
            "body": body,
        })

    def _send(self, status, payload):
        raw = json.dumps(payload, ensure_ascii=False).encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def do_POST(self):
        n = int(self.headers.get("Content-Length") or 0)
        raw = self.rfile.read(n) if n else b""
        body = json.loads(raw.decode("utf-8")) if raw else None
        self._record(body)
        if "/v1/evaluate" in self.path:
            st = getattr(self.server, "evaluate_status", None)
            if st:
                self._send(st, {"error": {"code": "err", "message": "msg"}})
            else:
                self._send(200, EVALUATE_OK)
        elif self.path.endswith("/cancel"):
            self._send(200, {"status": "ok"})
        elif self.path.endswith("/approve") or self.path.endswith("/reject"):
            self._send(200, REVIEW_PAYLOAD)
        else:
            self._send(404, {"error": {"code": "not_found", "message": "not found"}})

    def do_GET(self):
        self._record()
        if self.path.startswith("/v1/reviews/"):
            self._send(200, REVIEW_PAYLOAD)
        elif self.path.split("?")[0] == "/v1/reviews":
            self._send(200, LIST_PAYLOAD)
        else:
            self._send(404, {"error": {"code": "not_found", "message": "not found"}})


@pytest.fixture()
def fake():
    server = ThreadingHTTPServer(("127.0.0.1", 0), FakeHandler)
    server.requests = []
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    base_url = f"http://127.0.0.1:{server.server_address[1]}"
    yield base_url, server
    server.shutdown()
    server.server_close()


def test_evaluate_parses_verdict(fake):
    base, server = fake
    kk = Kekkai(base, evaluator_key="ev-key")
    v = kk.evaluate("pre_llm", user_input="こんにちは")
    assert isinstance(v, Verdict)
    assert v.decision == "HUMAN_REVIEW" and v.review_id == "rv-1"
    assert v.items[0].tool == "send_email"
    assert v.items[0].matched_rules == ("tool.not_allowlisted",)
    assert v.reasons[0].rule == "tool.not_allowlisted"
    rec = server.requests[-1]
    assert rec["path"] == "/v1/evaluate" and rec["auth"] == "Bearer ev-key"
    assert rec["body"]["phase"] == "pre_llm"
    assert rec["body"]["user_input"] == "こんにちは"


def test_evaluate_tool_calls_nesting(fake):
    base, server = fake
    kk = Kekkai(base, evaluator_key="k")
    kk.evaluate("post_llm", tool_calls=[{"id": "call_1", "name": "send_email", "args": {}}])
    body = server.requests[-1]["body"]
    assert body["llm_output"] == {"tool_calls": [{"id": "call_1", "name": "send_email", "args": {}}]}
    assert "user_input" not in body


def test_evaluate_request_id_and_context(fake):
    base, server = fake
    kk = Kekkai(base, evaluator_key="k")
    kk.evaluate("pre_llm", user_input="x", context={"channel": "web"}, request_id="req-9")
    body = server.requests[-1]["body"]
    assert body["request_id"] == "req-9" and body["context"] == {"channel": "web"}


def test_error_mapping(fake):
    base, server = fake
    kk = Kekkai(base, evaluator_key="k")
    try:
        server.evaluate_status = 401
        with pytest.raises(AuthError) as ei:
            kk.evaluate("pre_llm", user_input="x")
        assert ei.value.status == 401
        server.evaluate_status = 429
        with pytest.raises(RateLimitError):
            kk.evaluate("pre_llm", user_input="x")
        server.evaluate_status = 500
        with pytest.raises(ApiError) as ei:
            kk.evaluate("pre_llm", user_input="x")
        assert ei.value.status == 500
    finally:
        server.evaluate_status = None


def test_unreachable_raise_and_block():
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    port = s.getsockname()[1]
    s.close()
    kk = Kekkai(f"http://127.0.0.1:{port}", evaluator_key="k")
    with pytest.raises(TransportError):
        kk.evaluate("pre_llm", user_input="x")
    v = kk.evaluate("pre_llm", user_input="x", on_unreachable="block")
    assert v.decision == "BLOCK" and v.unreachable and v.degraded
    assert v.fallback_reason
    assert v.reasons == ()  # ルールIDを捏造しない


def test_review_methods_use_right_keys(fake):
    base, server = fake
    kk = Kekkai(base, evaluator_key="ev", approver_key="ap")
    r = kk.get_review("rv-1")
    assert isinstance(r, Review) and r.status == "pending"
    assert server.requests[-1]["auth"] == "Bearer ev"
    lst = kk.list_reviews(status="pending", limit=20)
    assert isinstance(lst, ReviewList) and lst.total == 1
    rec = server.requests[-1]
    assert rec["auth"] == "Bearer ap"  # 一覧は approver key
    assert rec["path"] == "/v1/reviews?status=pending&limit=20"
    a = kk.approve("rv-1", approver="ben", comment="ok")
    rec = server.requests[-1]
    assert rec["auth"] == "Bearer ap" and rec["body"] == {"approver": "ben", "comment": "ok"}
    assert a.status == "pending"
    kk.reject("rv-1", approver="ben")
    assert server.requests[-1]["body"] == {"approver": "ben"}
    kk.cancel("rv-1")
    rec = server.requests[-1]
    assert rec["auth"] == "Bearer ev"  # cancel は evaluator key
    assert rec["body"] is None


def test_env_key_fallback(fake, monkeypatch):
    base, server = fake
    monkeypatch.setenv("KEKKAI_EVALUATOR_KEY", "env-ev")
    monkeypatch.setenv("KEKKAI_APPROVER_KEY", "env-ap")
    kk = Kekkai(base)
    kk.evaluate("pre_llm", user_input="x")
    assert server.requests[-1]["auth"] == "Bearer env-ev"
    kk.list_reviews()
    assert server.requests[-1]["auth"] == "Bearer env-ap"

def test_allow_payload_without_request_hash():
    """実サーバーは承認待ちでないとき request_hash を省略する（omitempty）。

    OpenAPI では required と書かれているが実挙動に合わせ、
    省略されても Verdict に反映できることを保証する。
    """
    v = Verdict.from_payload({
        "decision": "ALLOW",
        "evaluation_id": "ev-2",
        "policy_version": "default-ja@abc",
        "degraded": False,
        "items": [],
        "reasons": [],
        "latency_ms": 1.0,
    })
    assert v.decision == "ALLOW" and v.request_hash == ""
    assert v.review_id is None
