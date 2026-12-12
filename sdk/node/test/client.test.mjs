// Node SDK の試験。依存を増やさないため、node:test と node:http の模擬サーバーだけを使う。
// ビルド済みの dist を読み込む（npm test が build → node --test の順で実行する）。
import assert from "node:assert/strict";
import http from "node:http";
import test from "node:test";

import {
  ApiError,
  AuthError,
  Kekkai,
  RateLimitError,
  TransportError,
} from "../dist/index.js";

/** 模擬サーバー。受けたリクエストを記録し、決められた応答を返す。 */
async function mockServer(respond) {
  const seen = [];
  const server = http.createServer((req, res) => {
    let body = "";
    req.on("data", (chunk) => (body += chunk));
    req.on("end", () => {
      const entry = { method: req.method, url: req.url, headers: req.headers, body };
      seen.push(entry);
      const out = respond(entry);
      res.writeHead(out.status ?? 200, { "Content-Type": "application/json" });
      res.end(out.body === undefined ? "" : JSON.stringify(out.body));
    });
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  const { port } = server.address();
  return {
    baseUrl: `http://127.0.0.1:${port}`,
    seen,
    close: () => new Promise((resolve) => server.close(resolve)),
  };
}

const verdict = {
  decision: "HUMAN_REVIEW",
  evaluation_id: "evl_1",
  policy_version: "default-ja@v1",
  request_hash: "hash1",
  degraded: false,
  review_id: "rev_1",
  items: [{ index: 0, kind: "tool_call", decision: "HUMAN_REVIEW", tool: "send_email", matched_rules: ["tool.external_recipient"] }],
  reasons: [{ rule: "tool.external_recipient", reason: "社外ドメイン宛てです。" }],
};

const review = {
  review_id: "rev_1",
  status: "pending",
  created_at: "2026-12-12T00:00:00Z",
  expires_at: "2026-12-13T00:00:00Z",
  evaluation_id: "evl_1",
  policy_version: "default-ja@v1",
  request_hash: "hash1",
  items: [],
  reasons: [],
};

test("evaluate: 本文の組み立てとヘッダー、判定のパース", async () => {
  const srv = await mockServer(() => ({ body: verdict }));
  const kk = new Kekkai(srv.baseUrl, { evaluatorKey: "ek_test" });
  const v = await kk.evaluate("post_llm", {
    userInput: "社外に送って",
    toolCalls: [{ id: "c1", name: "send_email", args: { to: "a@external.com" } }],
    context: { user_id: "u1" },
    requestId: "req-1",
  });
  assert.equal(v.decision, "HUMAN_REVIEW");
  assert.equal(v.review_id, "rev_1");
  assert.equal(v.items[0].matched_rules[0], "tool.external_recipient");
  assert.equal(v.reasons[0].reason, "社外ドメイン宛てです。");

  const req = srv.seen[0];
  assert.equal(req.method, "POST");
  assert.equal(req.url, "/v1/evaluate");
  assert.equal(req.headers.authorization, "Bearer ek_test");
  assert.match(req.headers["user-agent"], /^kekkai-node\//);
  const body = JSON.parse(req.body);
  assert.deepEqual(body, {
    phase: "post_llm",
    user_input: "社外に送って",
    llm_output: { tool_calls: [{ id: "c1", name: "send_email", args: { to: "a@external.com" } }] },
    context: { user_id: "u1" },
    request_id: "req-1",
  });
  await srv.close();
});

test("evaluate: 到達できないときの既定は TransportError、onUnreachable='block' は合成 BLOCK", async () => {
  const kk = new Kekkai("http://127.0.0.1:1", { evaluatorKey: "ek" });
  await assert.rejects(() => kk.evaluate("pre_llm", { userInput: "x" }), TransportError);
  const v = await kk.evaluate("pre_llm", { userInput: "x", onUnreachable: "block" });
  assert.equal(v.decision, "BLOCK");
  assert.equal(v.unreachable, true);
  assert.equal(v.degraded, true);
  assert.deepEqual(v.reasons, []);
});

test("エラーの対応: 401/403 は AuthError、429 は RateLimitError、500 は ApiError", async () => {
  for (const [status, kind] of [
    [401, AuthError],
    [403, AuthError],
    [429, RateLimitError],
    [500, ApiError],
  ]) {
    const srv = await mockServer(() => ({ status, body: { error: { code: "test_code", message: "テスト" } } }));
    const kk = new Kekkai(srv.baseUrl, { evaluatorKey: "ek" });
    await assert.rejects(
      () => kk.evaluate("pre_llm", { userInput: "x" }),
      (e) => e instanceof kind && e.status === status && e.code === "test_code" && e.message === "テスト",
    );
    await srv.close();
  }
});

test("listReviews: 絞り込みのクエリと一覧のパース", async () => {
  const srv = await mockServer(() => ({ body: { reviews: [review], total: 1, limit: 20, offset: 0 } }));
  const kk = new Kekkai(srv.baseUrl, { approverKey: "ak" });
  const list = await kk.listReviews({ status: "pending", limit: 20, include_items: false, skip: undefined });
  assert.equal(list.total, 1);
  assert.equal(list.reviews[0].review_id, "rev_1");
  assert.equal(list.reviews[0].items.length, 0);
  assert.equal(srv.seen[0].url, "/v1/reviews?status=pending&limit=20&include_items=false");
  assert.equal(srv.seen[0].headers.authorization, "Bearer ak");
  await srv.close();
});

test("approve/reject: 本文と経路、応答のパース", async () => {
  const srv = await mockServer(() => ({ body: { ...review, status: "approved", decided_by: "ben" } }));
  const kk = new Kekkai(srv.baseUrl, { approverKey: "ak" });
  const r = await kk.approve("rev_1", "ben", "確認済み");
  assert.equal(r.status, "approved");
  assert.equal(srv.seen[0].url, "/v1/reviews/rev_1/approve");
  assert.deepEqual(JSON.parse(srv.seen[0].body), { approver: "ben", comment: "確認済み" });
  await kk.reject("rev_1", "ben");
  assert.equal(srv.seen[1].url, "/v1/reviews/rev_1/reject");
  assert.deepEqual(JSON.parse(srv.seen[1].body), { approver: "ben" });
  await srv.close();
});

test("cancel: 本文なしの POST、応答は使わない", async () => {
  const srv = await mockServer(() => ({ status: 200, body: review }));
  const kk = new Kekkai(srv.baseUrl, { evaluatorKey: "ek" });
  await kk.cancel("rev_1");
  assert.equal(srv.seen[0].method, "POST");
  assert.equal(srv.seen[0].url, "/v1/reviews/rev_1/cancel");
  assert.equal(srv.seen[0].body, "");
  await srv.close();
});

test("環境変数のフォールバック（引数が優先）", async () => {
  const srv = await mockServer(() => ({ body: verdict }));
  process.env.KEKKAI_EVALUATOR_KEY = "ek_env";
  try {
    await new Kekkai(srv.baseUrl).evaluate("pre_llm", { userInput: "x" });
    assert.equal(srv.seen[0].headers.authorization, "Bearer ek_env");
    await new Kekkai(srv.baseUrl, { evaluatorKey: "ek_arg" }).evaluate("pre_llm", { userInput: "x" });
    assert.equal(srv.seen[1].headers.authorization, "Bearer ek_arg");
  } finally {
    delete process.env.KEKKAI_EVALUATOR_KEY;
  }
  await srv.close();
});

test("タイムアウトは TransportError", async () => {
  const server = http.createServer((req, res) => {
    // 応答しない（クライアントの待ち時間で打ち切られる）。
    setTimeout(() => res.end(), 3000);
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  const { port } = server.address();
  const kk = new Kekkai(`http://127.0.0.1:${port}`, { evaluatorKey: "ek", timeoutMs: 100 });
  await assert.rejects(() => kk.evaluate("pre_llm", { userInput: "x" }), TransportError);
  await new Promise((resolve) => server.close(resolve));
});
