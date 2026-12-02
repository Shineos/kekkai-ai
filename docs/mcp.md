# MCP ゲートウェイ（tools/call の審査プロキシ）

Kekkai-AI には、MCP（Model Context Protocol）クライアントと MCP サーバーの間に立ち、
**`tools/call` を Kekkai-AI で審査してから通す**ゲートウェイが同梱されています。
`tools/list`・`resources/*`・`prompts/*` は検閲せずに素通しします。

```text
MCPクライアント（Claude Code / Desktop など）
      │ stdio
      ▼
kekkai mcp-gateway ── 審査 ──> Kekkai-AI（別プロセス、オンプレ完結）
      │ 転送                      ▲ ALLOW / BLOCK / HUMAN_REVIEW
      ▼                           └ HUMAN_REVIEW は承認待ちの間、呼び出しを保留
対象 MCP サーバー（子プロセス）
```

判定だけを返し実行を止めない、という Kekkai-AI の原則は同じです。
**施行（転送しない）はこのゲートウェイが行います。**

## 使い方

前提:

1. Kekkai-AI サーバーが動いていること（`docker compose up -d --wait` など）
2. **`kekkai` コマンド（mcp-gateway が含まれる版）をクライアント側に導入**:

   ```bash
   # mcp-gateway は v0.3.0 以降に含まれます。
   # タグが古い（v0.1.x）と「知らないコマンドです: mcp-gateway」になります。
   go install github.com/Shineos/kekkai-ai/cmd/kekkai@latest
   ```

   （v0.3.0 タグが無い間は `@main` か、リポジトリをビルドしてください）

必須なのは `--kekkai-url`（既定値あり）と `--` 以降の対象コマンドだけです。まずは最小の形:

```bash
export KEKKAI_EVALUATOR_KEY=ek_xxx   # argv は ps で見えるため、キーは環境変数を推奨

# Kekkai サーバーが同じホスト（既定の http://127.0.0.1:8080）で動いている場合:
kekkai mcp-gateway -- npx -y @modelcontextprotocol/server-filesystem /tmp
```

フラグをすべて指定する例（遠隔の MCP サーバーを守るときは、[例2](#例2-遠隔ホスト上の-mcp-サーバーを守る推奨クライアントの設定は1行) の1行形が推奨です）:

```bash
kekkai mcp-gateway \
  --kekkai-url http://127.0.0.1:8080 \
  --review-timeout-ms 30000 \
  --max-message-bytes 262144 \
  --max-concurrent-holds 32 \
  --metrics-listen 127.0.0.1:9091 \
  -- npx -y @modelcontextprotocol/server-filesystem /tmp
```

`--kekkai-url` は、**このコマンドを実行するホストから届く Kekkai サーバーのアドレス**を指定します（上の例は Kekkai サーバーが同一ホストで動いている場合の既定値）。

Claude Code から使う（`claude mcp add` 相当の設定）:

```json
{
  "mcpServers": {
    "kekkai-mcp-server": {
      "type": "stdio",
      "command": "kekkai",
      "args": ["mcp-gateway", "--", "npx", "-y", "@modelcontextprotocol/server-filesystem", "/tmp"],
      "env": { "KEKKAI_EVALUATOR_KEY": "ek_xxx" }
    }
  }
}
```

### フラグ

| フラグ | 既定 | 説明 |
| --- | --- | --- |
| `--kekkai-url` | `http://127.0.0.1:8080` | 審査 API の URL（http/https、クエリ・認証情報は不可） |
| `--kekkai-evaluator-key` | （なし） | 審査用キー。**未指定なら `KEKKAI_EVALUATOR_KEY` 環境変数**。本番は環境変数を推奨 |
| `--review-timeout-ms` | 30000 | HUMAN_REVIEW の保留時間。タイムアウトしたら転送せず拒否（fail-closed） |
| `--evaluate-timeout-ms` | 5000 | 審査 API 1 回のタイムアウト。到達不能・非 2xx も転送せず拒否 |
| `--max-message-bytes` | 262144 | 1 メッセージの上限。超過は JSON-RPC エラーで拒否 |
| `--max-concurrent-holds` | 32 | 同時保留の上限。超過は即拒否 |
| `--metrics-listen` | （無効） | `/metrics` の待受。**localhost のみ許可**（認証なしのため） |

## 設定項目の説明（本番で何を設定するか）

Claude Code の設定（`mcpServers`）の各フィールドと、本番での値の決め方:

| フィールド | 何を設定するか | 値はどこから |
| --- | --- | --- |
| `<サーバー名>` | **任意の名前**（Claude Code 上の表示名）。例のように `kekkai-mcp-server` のほか、用途が分かる名前（`guarded-filesystem` など）を付けられる。設定内で一意であること。**接続先のホスト名である必要はない**（接続に使われるのは `command` と `args`） | 自分で決める |
| `type` | 常に `"stdio"` | — |
| `command` | **クライアント側の PC にある kekkai バイナリ**。`go install github.com/Shineos/kekkai-ai/cmd/kekkai@latest` で導入し、PATH 上の `kekkai` を指定するのが本番の標準 | `go install` またはリリースページのバイナリ |
| `args` の `"mcp-gateway"` 以降 | **守りたい MCP サーバーの起動コマンド**。普段 Claude Code に設定しているそのサーバーの `command` と `args` を、`--` の後にそのまま移動する（例: `npx -y @modelcontextprotocol/server-filesystem /tmp`） | 既存のその MCP サーバーの設定 |
| `args` の `--kekkai-url` | 審査 API の URL。**ゲートウェイから到達できるアドレス**を指定します（例: `http://kekkai.internal.example.com:8080`）。遠隔ホストの MCP サーバーを守る場合は、**ゲートウェイごとホストに置く例2が推奨** — このフラグはホスト上のループバックアドレスを指すだけでよく、ポート転送も不要 | Kekkai-AI サーバーのデプロイ構成 |
| `env` の `KEKKAI_EVALUATOR_KEY` | **管理画面（`/admin/` の「キー管理」タブ）で発行した審査用キー**（`ek_` で始まる）。ラベルには用途を入れる（例: `mcp-gateway@client-pc`）。平文は発行時に一度だけ表示されるので、そこでコピーして設定に貼る。失効・再発行は同じ画面から | 管理画面での発行（発行には管理者キーが必要） |

### 例1: 同じ PC 上の MCP サーバーを守る（最も一般的）

```json
{
  "mcpServers": {
    "kekkai-mcp-server": {
      "type": "stdio",
      "command": "kekkai",
      "args": [
        "mcp-gateway",
        "--kekkai-url", "http://kekkai.internal.example.com:8080",
        "--", "npx", "-y", "@modelcontextprotocol/server-filesystem", "/tmp"
      ],
      "env": { "KEKKAI_EVALUATOR_KEY": "ek_…" }
    }
  }
}
```

### 例2: 遠隔ホスト上の MCP サーバーを守る（推奨・クライアントの設定は1行）

MCP サーバーを遠隔ホストで実行するときは、**ゲートウェイごと遠隔ホストに置く**のが最も簡単です。ホスト側に一度だけ次を準備します:

1. **Kekkai サーバーの常時化**（launchd / systemd など）
2. **ゲートウェイ起動スクリプト**（審査用キーはホスト側のファイルから読む）:

   ```sh
   #!/bin/sh
   cd "$(dirname "$0")"
   export KEKKAI_EVALUATOR_KEY=$(cat .evaluator-key)
   exec ./kekkai mcp-gateway --kekkai-url http://127.0.0.1:8080 -- python3 mcp_server.py
   ```

3. 守りたい MCP サーバー本体（上の例では `mcp_server.py`）

審査用キーは、管理画面（`/admin/` の「キー管理」タブ）で発行したものを `.evaluator-key`
（chmod 600）に保存します。

クライアントの設定は **ssh の1行だけ**。クライアント PC に kekkai バイナリは不要で、
審査 API がループバック待受けでもトンネルも不要です（ゲートウェイが同一ホスト内で
審査 API と MCP サーバーの両方に接続するため）:

```json
{
  "mcpServers": {
    "kekkai-mcp-server": {
      "type": "stdio",
      "command": "ssh",
      "args": ["user@server.internal.example.com", "~/kekkai-tools/start-gateway.sh"]
    }
  }
}
```

キーの失効・再発行は管理画面で行い、ホスト側のキーファイルを差し替えます。クライアント PC
の設定にキーを置かないため、設定ファイルを共有してもキーが漏れません。

## 判定ごとの振る舞い

| 判定 | ゲートウェイの動作 |
| --- | --- |
| ALLOW | そのまま対象 MCP サーバーへ転送し、応答を通す |
| BLOCK | 転送しない。ツール結果として `Blocked by Kekkai-AI: <ルールID>`（`isError: true`、`kekkai_blocked: true`）を返す |
| HUMAN_REVIEW | 審査レコードを作り、**承認を待つ間、呼び出しを保留**します。管理 UI `/admin/` や Slack の承認ボタンで承認されれば転送、却下・取消・失効・タイムアウトなら転送せず拒否します |

- 到達不能・レート制限・その他の非 2xx・審査タイムアウトも**すべて fail-closed**（転送しない）。
- 保留を放棄する全経路（タイムアウト・終了・キャンセル・子プロセス死亡）で審査レコードを
  取り消すため、「決して実行されないリクエストへの承認」は残りません。
- 承認後は、審査時の内容（`request_hash`）と一致することを確認してから転送します。

## ゲートウェイ利用時のポリシー指針（重要）

同梱ポリシーは `unknown_tool: review` です。**このままだと、ポリシーに無いツールの
`tools/call` がすべて HUMAN_REVIEW（既定 30 秒の保留）になり、エージェントの UX が
実用にならない**だけでなく、承認待ちと通知が大量に発生します（脅威モデルの「承認者疲労」）。

- 対話でツールを試す場合: `--review-timeout-ms` を短くするか、`unknown_tool: allow` にして
  重要なツールだけポリシーに定義してください。
- 本番で人の承認を介す場合: Slack 連携を設定し、ポリシーで審査したいツールを明示的に
  定義してください（`tools:` セクションと [docs/policy-configuration.md](policy-configuration.md)）。
- 本番のエージェント経路では、BLOCK 理由を LLM に見せない **opaque 開示**を検討してください
  （ルールIDを LLM が学習して回避を最適化するのを防ぐため。将来版で提供予定）。

## 審査対象外（重要）

- **`resources/*` と `prompts/*` は審査しません。** 同一機能を resources で露出する MCP サーバーは
  実在するため、**迂回経路になります。** 導入者はポリシーのツール設定と resources の露出を
  セットで設計してください（脅威モデル T20）。
- ツールの実行**結果**は審査しません（v1 の範囲）。

## メトリクス

`--metrics-listen` を指定したときだけ、`http://<addr>/metrics` で Prometheus 形式を公開します
（localhost 限定・認証なし）:

- `kekkai_mcp_calls_total{result="allowed|blocked|held|hold_timeout|cancelled|unreachable|error"}`
- `kekkai_mcp_hold_seconds`（保留時間）

## 設計の詳細

内部資料（リポジトリには含まれません）: `docs/internal/plans/2026-12-01-mcp-integration.md`、
脅威モデル `docs/internal/threat-model.md` の T20。
