# examples — Kekkai-AI フレームワーク統合例

Kekkai-AI をアプリ（pre_llm / post_llm のフックポイント）や MCP クライアントに組み込む最小の例です。
どの例もコア構成（意味判定のアドオンなし）で動きます。

| ディレクトリ | 内容 |
| --- | --- |
| langchain/ | LangChain アプリに審査ゲートを差し込む例（Runnable として） |
| mcp-mail/ | メール送信を模擬する MCP サーバーと、承認・却下を確認するスモークテスト（[README](mcp-mail/README.md) / [English](mcp-mail/README.en.md)） |

LangGraph・Dify は後続で追加予定です。

## 3 分で試す

```bash
./examples/quickstart.sh
```

公開イメージ（`ghcr.io/shineos/kekkai-ai`）を起動し、ALLOW / HUMAN_REVIEW（承認 API まで）/ BLOCK の
3 判定を表示します。Docker・curl・openssl だけで動きます。ポートは `PORT=8081` で変更でき、
`KEEP=1` を付けるとコンテナを残します。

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
- **CI で実行するのは `mcp-mail` のスモークテストだけです。** Compose で起動したサーバーに対して、ゲートウェイ経由の承認・却下を確認します。他の例は実サーバーが必要なため、手元で動かすものです。
