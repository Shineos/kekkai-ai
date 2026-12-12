# Kekkai-AI Node SDK

オンプレミスAIガードレールエンジン [Kekkai-AI](https://github.com/Shineos/kekkai-ai) の
薄いクライアント。**依存パッケージはゼロ**（Node 18 以上の `fetch` だけを使う）。
TypeScript の型付きで、ESM 専用です。

```bash
npm install kekkai-ai
```

## バージョニング

SDK は npm 上で独立に SemVer でバージョニングします。サーバー本体の Git タグ
（`v0.5.0` など）とは連動しません。公開は GitHub Release に紐づく
`release-npm.yml` ワークフローが行い、`sdk/node/package.json` の `version` を
上げておく必要があります（未上げのままでも、ワークフローの事前チェックが
npm の重複を検出して止めます）。

## 使い方

```ts
import { Kekkai, AuthError } from "kekkai-ai";

const kk = new Kekkai("http://127.0.0.1:8080", {
  evaluatorKey: "ek_...", // 省略時は環境変数 KEKKAI_EVALUATOR_KEY
  approverKey: "ak_...",  // 省略時は環境変数 KEKKAI_APPROVER_KEY（承認操作にだけ必要）
});

// LLM 呼び出し前の事前審査
const v = await kk.evaluate("pre_llm", { userInput: "ユーザーの入力文" });
if (v.decision !== "ALLOW") {
  console.log(v.decision, v.reasons); // HUMAN_REVIEW なら v.review_id で承認待ちに
}

// LLM 応答後の事後審査（ツール実行の前）
const post = await kk.evaluate("post_llm", {
  toolCalls: [{ id: "call_1", name: "send_email", args: { to: "a@example.com", body: "..." } }],
});

// 承認フロー（承認者側。approverKey が必要）
const list = await kk.listReviews({ status: "pending", limit: 20 });
const r = await kk.approve(list.reviews[0].review_id, "ben", "確認済み");
```

## エラーと fail-safe

| 例外 | 発生条件 |
| --- | --- |
| `TransportError` | サーバーに到達できない（接続拒否・タイムアウト・DNS 失敗） |
| `AuthError` | API キーが正しくない・権限が足りない（401/403） |
| `RateLimitError` | レート制限（429） |
| `ApiError` | その他の 4xx/5xx（`status` / `code` 属性つき） |

サーバーに到達できないときの既定動作は `TransportError` を送出します。
「届かないなら止める」にしたい場合は `onUnreachable: "block"` を指定します。

```ts
const v = await kk.evaluate("pre_llm", { userInput: s, onUnreachable: "block" });
// v.unreachable === true。合成 BLOCK（degraded: true）。
// Kekkai のルールIDは捏造しないので reasons は空、fallback_reason に理由が入る
```
