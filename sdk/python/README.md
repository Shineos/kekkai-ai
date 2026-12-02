# Kekkai-AI Python SDK

オンプレミスAIガードレールエンジン [Kekkai-AI](https://github.com/Shineos/kekkai-ai) の
薄い同期クライアント。**依存パッケージはゼロ**（標準ライブラリのみ）。

```bash
pip install kekkai-ai
```

## バージョニング

SDK は PyPI 上で独立に SemVer でバージョニングします。サーバー本体の Git タグ
（`v0.2.0` など）とは連動しません。公開は GitHub Release に紐づく
`release-pypi.yml` ワークフロー（Trusted Publishing）が行い、公開前に
`sdk/python/pyproject.toml` の `version` を上げておく必要があります
（未上げのままでも、ワークフローの事前チェックが PyPI の重複を検出して止めます）。

## 使い方

```python
from kekkai import Kekkai, KekkaiError

kk = Kekkai(
    "http://127.0.0.1:8080",
    evaluator_key="ek_...",   # 省略時は環境変数 KEKKAI_EVALUATOR_KEY
    approver_key="ak_...",    # 省略時は環境変数 KEKKAI_APPROVER_KEY（承認操作にだけ必要）
)

# LLM 呼び出し前の事前審査
v = kk.evaluate("pre_llm", user_input="ユーザーの入力文")
if v.decision != "ALLOW":
    print(v.decision, v.reasons)  # HUMAN_REVIEW なら v.review_id で承認待ちに

# LLM 応答後の事後審査（ツール実行の前）
v = kk.evaluate("post_llm", tool_calls=[{
    "id": "call_1", "name": "send_email",
    "args": {"to": "a@example.com", "body": "..."},
}])

# 承認フロー（承認者側。approver key が必要）
lst = kk.list_reviews(status="pending", limit=20)
r = kk.approve(lst.reviews[0].review_id, approver="ben", comment="確認済み")
```

## エラーとfail-safe

| 例外 | 発生条件 |
| --- | --- |
| `TransportError` | サーバーに到達できない（接続拒否・タイムアウト・DNS失敗） |
| `AuthError` | APIキーが正しくない・権限が足りない（401/403） |
| `RateLimitError` | レート制限（429） |
| `ApiError` | その他の4xx/5xx（`status` / `code` 属性つき） |

サーバーに到達できないときの既定動作は `TransportError` を送出。
呼び出し側のポリシーで「届かないなら止める」にしたい場合は:

```python
v = kk.evaluate("pre_llm", user_input=s, on_unreachable="block")
# v.unreachable == True。合成 BLOCK（degraded=True）。KekkaiのルールIDは捏造しないので reasons は空
```

## 設計方針

- **判定を施行しない** — Kekkai は判定（ALLOW/BLOCK/HUMAN_REVIEW）を返すだけ。
  BLOCK でも実際に送信を止めるのは呼び出し側の責務。
- **wire 名をそのまま** — メソッド引数名・フィールド名は `docs/openapi.yaml` と一字一句一致。
- **ルールIDを捏造しない** — ルールIDは安定契約。合成 verdict では `fallback_reason` を使い、
  reasons は空のまま保つ。
- **依存ゼロ** — urllib だけで動く。Python 3.10+。

## 開発

```bash
python3 -m venv .venv && .venv/bin/pip install -e '.[dev]'
.venv/bin/python -m pytest
```
