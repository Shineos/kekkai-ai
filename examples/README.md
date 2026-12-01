# examples — Kekkai-AI フレームワーク統合例

Kekkai-AI をアプリに組み込むフックポイント（pre_llm / post_llm）を示す最小の例です。
どの例もコア構成（意味判定のアドオンなし）で動きます。

| ディレクトリ | 内容 |
| --- | --- |
| langchain/ | LangChain アプリに審査ゲートを差し込む例（Runnable として） |

LangGraph・Dify は後続で追加予定です。

## 共通の準備

```bash
# コア構成（モデルDLなし）で Kekkai-AI を起動
docker compose up -d --wait

# API キー
export KEKKAI_EVALUATOR_KEY=ek_xxx
export KEKKAI_APPROVER_KEY=ak_xxx   # 承認操作を試すときだけ
```

API キーの発行手順は [docs/deployment.md](../docs/deployment.md) を参照。

## 共通のルール

- **Kekkai-AI は判定だけを返します。施行はしません。** BLOCK をどう扱うか（例外で止める・ユーザーに返すなど）は呼び出し側の責務です。各例では BLOCK を例外化して処理を中断します。
- **HUMAN_REVIEW のときはレスポンスに review_id が付きます。** 承認・却下は管理 UI（`/admin/`）か SDK の `approve()` / `reject()` で行います。
- **CI では例を実行しません。** 実サーバーが必要なため、手元で動かすためのものです。
