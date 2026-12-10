# メール送信の承認を試す MCP デモ

同梱ポリシーで、社内宛てのメールはすぐに実行され、社外宛ては承認待ちになります。このデモは送信結果をシミュレートするため、SMTP や外部サービスへの接続は不要です。Python 3.9 以上の標準ライブラリだけで動きます。

English: [README.en.md](README.en.md)

## 接続する

同梱ポリシーで Kekkai-AI を起動し、`mcp-gateway` を含む `kekkai` を用意します（`kekkai` の導入方法は [MCP ガイド](../../docs/mcp.md#使い方)）。Compose を使う場合、起動時に設定した環境変数 `KEKKAI_API_KEY` が審査キーです。

```sh
# リポジトリのルートで実行
export KEKKAI_EVALUATOR_KEY="$KEKKAI_API_KEY"
env -u KEKKAI_APPROVER_KEY -u KEKKAI_APPROVER_KEYS -u KEKKAI_ADMIN_KEYS \
  kekkai mcp-gateway --review-timeout-ms 120000 -- python3 "$PWD/examples/mcp-mail/server.py"
```

これは MCP クライアントが起動する標準入出力のコマンドです。クライアントの設定に同じコマンドと引数を指定し、審査キーを環境変数で渡してください。別ホストに置く場合は [MCP ガイド](../../docs/mcp.md) の SSH 接続例が使えます。

ゲートウェイが起動する子プロセスは環境変数を引き継ぐため、上のコマンドは `env -u` で承認用・管理者用キーを外してから起動しています。クライアントの設定から起動するときは、これらのキーを設定していないシェルからクライアントを起動してください。

1. `demo@example.co.jp` 宛てに、件名「社内テスト」でメールを送るよう依頼します。許可されると、ツールがシミュレーション結果を返します。
2. `demo@external.example` 宛てに、件名「社外テスト」でメールを送るよう依頼します。
3. [管理画面](http://127.0.0.1:8080/admin/) に承認キーでサインインし、承認待ち一覧に現れた操作を承認します。承認後にシミュレーション結果が返り、審査と承認結果を監査ログで確認できます。
4. 社外宛ての操作をもう一度依頼し、今度は却下します。クライアントにエラーが返り、送信シミュレーションは実行されません。

## 自動テスト

同梱ポリシーで起動した検証用インスタンスに対して実行します。テストは審査と承認・却下の記録を作ります。

```sh
# KEKKAI_EVALUATOR_KEY と KEKKAI_APPROVER_KEY を環境変数に設定してから実行
python3 examples/mcp-mail/smoke.py --kekkai /path/to/kekkai --url http://127.0.0.1:8080
```

ツールの一覧、社内宛ての通過、社外宛ての保留と承認・却下を、実物のゲートウェイと審査 API で確認します。ツールに実際に到達した呼び出しの ID は一時ファイルに記録し、未承認・却下の呼び出しが到達していないことを確認します。
