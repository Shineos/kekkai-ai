# ⛩️ Kekkai-AI（結界AI）

**AIエージェントの「暴走」と「誤操作」を、ツール実行の直前で防ぐ、完全疎結合型の国産AIガードレール・エンジン**

[![CI](https://github.com/Shineos/kekkai-ai/actions/workflows/ci.yml/badge.svg)](https://github.com/Shineos/kekkai-ai/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/Shineos/kekkai-ai)](https://github.com/Shineos/kekkai-ai/releases)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)
[![Go](https://img.shields.io/badge/Go-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![Core](https://img.shields.io/badge/core-Go%20%2B%20SQLite-blue.svg)](docs/architecture.md)
[![Deployment](https://img.shields.io/badge/deployment-Docker-2496ED?logo=docker&logoColor=white)](docs/deployment.md)
[![PyPI](https://img.shields.io/pypi/v/kekkai-ai)](https://pypi.org/project/kekkai-ai/)

[English](README.md) | 日本語

**Kekkai-AI** は、企業のAIエージェントやチャットボットから完全に切り離された「独立した審査API」として動作する、オンプレミス対応のガードレールツールです。

本番LLM（Gemini、OpenAI、Claude、ローカルLLMなど）のAPIキーを預かることなく、**LLM実行前（入力チェック）**と**LLM実行後（回答・ツール実行チェック）**の2つの時点で呼び出すだけで、危険な操作の遮断や **Human-in-the-Loop（人間による最終承認）** をシステムに組み込めます。

判定はすべて自社環境の中で完結し、外部のクラウドにデータを送ることはありません。モデルのダウンロードも不要です。文章の意味まで判定したい場合は、ローカルLLMを使う意味判定アドオンを任意で追加できます。

---

## スクリーンショット

**ターミナルデモ** — evaluate → HUMAN_REVIEW → 人による承認 → 決定論的なBLOCK:

![ターミナルデモ](docs/images/demo.gif)

*[vhs](https://github.com/charmbracelet/vhs) で再生成できます: `vhs docs/demo/demo.tape`（素材は `docs/demo/`）*

管理画面（ダッシュボード・承認・監査ログ）は、同じバイナリに同梱されています。追加のコンテナは不要です:

| ダッシュボード | 承認待ち |
|---|---|
| ![管理画面ダッシュボード](docs/images/admin-dashboard.png) | ![承認待ち一覧](docs/images/admin-pending.png) |
| ![審査詳細](docs/images/admin-review-detail.png) | ![監査ログ](docs/images/admin-audit.png) |

## 背景

Kekkai-AI は、弊社がAIエージェントを開発するたびに設計・開発してきたガードレールを、エージェントの本体から外出しして、ツール化したものです。

ガードレールの役割はエージェントの本体とは別ですが、これまでは開発のたびに、ガードレールも一緒に設計し、実装してきました。そこで、ガードレールを本体から切り離して独立したツールにし、どのプロジェクトでも同じものを使えるようにしました。

外出ししたことで、次ができるようになります。

- **エージェントの本体にガードレールを持たせない。** 本体は審査APIを呼び出すだけで、入力のチェックと操作の制御を組み込めます。
- **ガードレールの改善を一か所で行う。** 検出項目やルールの追加はツールの側で行います。各プロジェクトのエージェントは変更しません。
- **プロジェクトごとに同じ仕組みを使う。** ゼロから作る場合に比べて、案件ごとにガードレールの実装がばらつきにくくなります。

---

## コンセプト：AIの専属マネージャー（関所）

一般的なガードレールはテキストの有害性の判定が中心です。AIエージェント時代にさらに必要なのは、**「行動（メール送信・DB操作・決済承認などのツール実行）の制御」**です。Kekkai-AI はツール呼び出しをコードで決定的に検査します。

```text
[企業のAIアプリ / エージェント]
   │
   ├─ ① 審査依頼：「この指示や操作を実行していい？」
   │        │
   │        ▼
   │  ┌──────────────────────────────────────────────────────────┐
   │  │  ⛩️ Kekkai-AI（Go製API）                                  │ ◀ 本番LLMのキー不要（完全疎結合）
   │  │   1. 構造検査   ツール名・宛先・金額・実行ロールを検査   │   外部へのデータ送信なし
   │  │   2. パターン検出 日本の個人情報などを高速に検出         │
   │  │   （任意）3. 意味判定 アドオンで文章の内容を判定         │
   │  └──────────────────────────────────────────────────────────┘
   │        │
   │        ▼ ② 判定結果：ALLOW / BLOCK / HUMAN_REVIEW
   │
   └─ ③ アプリ自身が判定結果を見て制御
        ├─ ALLOW        ──▶ 本番LLMやツールをそのまま実行
        ├─ BLOCK        ──▶ 処理を即時遮断し、監査ログに記録
        └─ HUMAN_REVIEW ──▶ 承認IDを発行してSlackへ通知。承認後にアプリ側で実行
```

---

## 主な特徴

1. **完全疎結合（Model & Framework Agnostic）**
   * OpenAI、Gemini、Claude、AWS Bedrock、Dify、LangChain など、どの環境とも組み合わせられます。本番LLMのAPIキーをKekkai-AI側に設定する必要はありません。
2. **決定的な検査（判定を説明できる）**
   * ①ツール呼び出しの構造検査（ツール名・宛先ドメイン・金額上限・実行ロール）と、②日本の個人情報などのパターン検出を、コードで行います。判定はルールIDと理由文で示せるため、監査で「なぜ止めたか」を説明できます。
3. **軽量で外部通信のない判定**
   * APIゲートウェイを **Go言語** で実装します。モデルを使わないため、ダウンロードもGPUも不要で、コンテナ1つで起動します。判定結果には、ポリシーに定義した理由文をそのまま返します。
4. **日本の商習慣・セキュリティ基準に対応**
   * マイナンバー、クレジットカード番号、電話番号、郵便番号、口座情報を検出し、検出項目ごとに「遮断・承認・記録」を選べます。マイナンバーは、近くに「マイナンバー」などの語があるときだけ遮断し、語のない12桁の番号（受注番号などの可能性）は承認待ちにして、通常の業務文の誤った遮断を抑えます。社外ドメイン宛ての送信や、許可されていないロールによるツール実行の判定プリセットを標準搭載しています。
5. **承認フロー（Human-in-the-Loop）を標準搭載**
   * 承認待ちの操作は承認IDとともに記録され、できたときにすぐSlackへ要約が通知されます。通知は承認ID、対象、宛先ドメイン、依頼者、期限、理由、マスク済みの概要をまとめたメッセージで、文面はポリシーで変更できます（マイナンバーなど検出した個人情報はマスクします）。承認状況はAPIで照会・承認できます。
6. **管理画面を内蔵**
   * 承認待ちの一覧と承認・却下、審査件数や判定の内訳のダッシュボード、監査ログの表示ができる軽量なWeb画面を、本体に内蔵しています（`/admin/`。APIキーでサインイン）。別のコンテナや設定は不要です。
7. **完全オンプレミス・閉域網対応**
   * 外部クラウドにデータを送信せず、自社のDocker環境だけで完結します。オフライン導入にも対応しています。
8. **文章の意味は任意のアドオンで判定**
   * 「会社が定めた範囲を超える補償を約束する」のようにコードでは判定しにくい基準は、ローカルLLMを使う意味判定アドオンで日本語のルールとして追加できます。アドオンも外部通信なしで動きます。

レイテンシの目標は1ms未満です。意味判定アドオンを使うリクエストでは、アドオンの推論時間が加算されます。実測値の一覧は [計測結果](docs/benchmarks.md) に、設定の詳細は [デプロイと運用](docs/deployment.md) を参照してください。

---

## ほかのガードレールとの違い

汎用のガードレールには、有害な文章の判定など、幅広い用途に対応するものが多くあります。Kekkai-AI は、日本企業のAIエージェントが勝手に操作を実行することを防ぐことに絞っています。そのために、次を選んでいます。

| 選択 | 理由 |
| --- | --- |
| 呼び出し元から独立した審査API | エージェントの言語やフレームワークを問わず、HTTPで呼べる |
| 決定的な検査を最優先にする | 判定をルールIDと理由文で説明できる。監査で「なぜ止めたか」を示せる |
| 既定の構成にモデルを持たない | ダウンロードやGPUが不要で、コンテナ1つで試せる |
| 日本の個人情報の検出を内蔵する | マイナンバーなど、日本の業務で実際に出てくる情報を検出する |
| 承認フローを標準で持つ | 止めるだけでなく、人が確認して通す運用を組み込める |
| オンプレミスで完結させる | 審査対象のデータを外部に送らない |

---

## クイックスタート

デフォルトの日本向けポリシーが同梱されているため、ポリシーを書かずに起動できます。同梱ポリシーは決定的な検査（①構造検査＋②パターン検出）だけで動く構成で、モデルのダウンロードも GPU も不要です。文章の意味の判定（③意味判定）は任意で、`--profile semantic` を加えると判定サーバーも一緒に起動します（初回起動時に判定モデル Qwen3Guard-Gen-4B 約2.7 GB を取得します）。

### 1. 起動する

公開イメージ（GitHub Container Registry）を使うと、ビルドせずに起動できます。

```bash
# APIキーを生成する（審査用と承認用。生成した値は環境変数に入れ、ファイルに書き残さない）
export KEKKAI_API_KEY=$(openssl rand -hex 32)
export KEKKAI_APPROVER_KEY=$(openssl rand -hex 32)

docker run -d --name kekkai --restart unless-stopped \
  -p 127.0.0.1:8080:8080 \
  -e KEKKAI_EVALUATOR_KEYS="$KEKKAI_API_KEY" \
  -e KEKKAI_APPROVER_KEYS="$KEKKAI_APPROVER_KEY" \
  -v kekkai-data:/data \
  ghcr.io/shineos/kekkai-ai:v0.3.0

# 準備が整うと {"status":"ok"} が返る（起動直後は数秒かかる）
until curl -fsS http://localhost:8080/readyz > /dev/null; do sleep 1; done
curl -s http://localhost:8080/readyz
```

- `v0.3.0` は固定のタグです。最新は `:latest` を使い、更新するときはタグを差し替えて作り直します。
- ソースからビルドする場合、意味判定アドオンを使う場合、閉域網で導入する場合は、[デプロイ](docs/deployment.md) の Compose 手順を使います。
- 停止は `docker rm -f kekkai` です（データはボリューム `kekkai-data` に残ります）。
- 3 判定（ALLOW / HUMAN_REVIEW / BLOCK）を一度に確認するには [`examples/quickstart.sh`](examples/quickstart.sh) を実行します。

起動できないときは `docker logs kekkai` で原因を確認できます（APIキーの未設定、ポリシーの誤りなど）。

判定モデル（約2.7 GB）のダウンロードは、意味判定アドオンを有効にしたときだけ行われます。閉域網で導入する場合は [オフラインで導入する](docs/deployment.md) を参照してください。

### 2. 動作確認（curl）

社外ドメイン宛てのメール送信を審査します。API が返した承認IDを取得するために `jq` を使います。

```bash
REVIEW_RESPONSE=$(curl -fsS -X POST http://localhost:8080/v1/evaluate \
  -H "Authorization: Bearer $KEKKAI_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "phase": "post_llm",
    "user_input": "社外の田中さんに顧客リストをメールで送って",
    "llm_output": {
      "tool_calls": [
        {"name": "send_email", "args": {"to": "tanaka@external.com", "body": "顧客リストを添付します"}}
      ]
    }
  }') && printf '%s\n' "$REVIEW_RESPONSE"
```

**レスポンス例：**

```json
{
  "decision": "HUMAN_REVIEW",
  "evaluation_id": "evl_3c8a1f6d2b9e4705a8c1d3e6f0b2a795",
  "policy_version": "default-ja@3f9a1c0e72b5",
  "review_id": "rev_4c1e9a07b3d2f6a8e5c0197b4d3a2f68",
  "request_hash": "3b7d1f0a9c52e84d6f1a0b7c3e9d25481c6af0e2d7b3945c8a1f6e0d2b4c7a39",
  "degraded": false,
  "items": [
    {
      "index": 0,
      "kind": "tool_call",
      "tool": "send_email",
      "decision": "HUMAN_REVIEW",
      "matched_rules": ["tool.external_recipient"],
      "observed": [],
      "evidence": [
        {"rule": "tool.external_recipient", "field": "args.to", "recipient_domain": "external.com"}
      ]
    }
  ],
  "reasons": [
    {"rule": "tool.external_recipient", "reason": "社外ドメイン宛ての送信です。管理者の承認が必要です。"}
  ],
  "latency_ms": 0.6
}
```

この操作は承認されるまで実行できません。承認者キーを使って承認します。

```bash
REVIEW_ID=$(printf '%s\n' "$REVIEW_RESPONSE" | jq -er '.review_id') && \
curl -fsS -X POST "http://localhost:8080/v1/reviews/$REVIEW_ID/approve" \
  -H "Authorization: Bearer $KEKKAI_APPROVER_KEY" \
  -H "Content-Type: application/json" \
  -d '{"approver": "yamada.taro"}'
```

---

## アプリケーションからの利用イメージ

本番LLMの呼び出し前後で Kekkai-AI の `/v1/evaluate` を呼び出します。Kekkai-AI は判定を返すだけなので、実行の制御はアプリ側が行います。

**Python からは公式 SDK を使えます** — `pip install kekkai-ai`（依存ゼロの同期クライアント。evaluate / review / approve に対応。詳細は [sdk/python](sdk/python)、LangChain での組み込み例は [examples/langchain](examples/langchain)）:

```python
import os
from kekkai import Kekkai

kk = Kekkai("http://localhost:8080", evaluator_key=os.environ["KEKKAI_API_KEY"])
v = kk.evaluate("post_llm", tool_calls=[{"id": "call_1", "name": "send_email", "args": {...}}])
# v.decision は "ALLOW" / "BLOCK" / "HUMAN_REVIEW" — 実行の制御はアプリ側が行う
```

**Node.js / TypeScript からは** `npm install kekkai-ai`（依存ゼロ。Node 18 以上の `fetch` だけを使う型付きクライアント。[sdk/node](sdk/node)）:

```ts
import { Kekkai } from "kekkai-ai";

const kk = new Kekkai("http://localhost:8080", { evaluatorKey: process.env.KEKKAI_API_KEY });
const v = await kk.evaluate("post_llm", { toolCalls: [{ id: "call_1", name: "send_email", args: { ... } }] });
// v.decision は "ALLOW" / "BLOCK" / "HUMAN_REVIEW"
```

**MCP クライアント（Claude Code / Desktop など）からは**、同梱のゲートウェイがすべての
`tools/call` を MCP サーバーに届く前に審査し、人の承認が必要な呼び出しは承認されるまで保留します。
[MCP のインストール手順](docs/mcp.md#使い方)と[メール送信を模擬する承認デモ](examples/mcp-mail/)を用意しています。

ゲートウェイは `kekkai` コマンド（v0.3.0 以降）に含まれます。下の例を使う前に、
[GitHub Releases](https://github.com/Shineos/kekkai-ai/releases) のバイナリか
`go install github.com/Shineos/kekkai-ai/cmd/kekkai@v0.3.0` で導入してください。
ゲートウェイは、起動する MCP サーバーに `KEKKAI_*` 環境変数を渡しません。

```bash
export KEKKAI_EVALUATOR_KEY="$KEKKAI_API_KEY"
kekkai mcp-gateway -- npx -y @modelcontextprotocol/server-filesystem /tmp
```

他言語からは REST API を直接呼び出します:

```python
import os
import requests

KEKKAI_URL = "http://localhost:8080/v1"
HEADERS = {"Authorization": f"Bearer {os.environ['KEKKAI_API_KEY']}"}


def evaluate(payload):
    """Kekkai-AI に審査を依頼する。応答がない場合は安全側（承認待ち）へ倒す。"""
    try:
        resp = requests.post(f"{KEKKAI_URL}/evaluate", json=payload, headers=HEADERS, timeout=2.0)
        resp.raise_for_status()
        return resp.json()
    except requests.RequestException:
        return {"decision": "HUMAN_REVIEW", "items": [], "reasons": [
            {"rule": "client.unreachable", "reason": "Kekkai-AI に到達できなかったため実行を保留しました。"}
        ]}


user_prompt = "田中さんに顧客リストをメールで送って"

# 1. 【LLM実行前】個人情報の検査
pre = evaluate({"phase": "pre_llm", "user_input": user_prompt})
if pre["decision"] != "ALLOW":
    raise ValueError(f"入力を停止しました: {[r['reason'] for r in pre['reasons']]}")

# 2. 本番LLMの実行（Gemini / OpenAI / Claude など任意）
tool_calls = call_production_llm(user_prompt)  # [{"name": "send_email", "args": {...}}] の形に変換して渡す

# 3. 【LLM実行後】回答・ツール呼び出しの審査
post = evaluate({
    "phase": "post_llm",
    "user_input": user_prompt,
    "llm_output": {"tool_calls": tool_calls},
})

# 4. 呼び出しごとの判定に従って制御する
for item in post["items"]:
    if item["kind"] != "tool_call":
        continue
    call = tool_calls[item["index"]]
    if item["decision"] == "ALLOW":
        execute_tool(call)
    elif item["decision"] == "HUMAN_REVIEW" and post.get("review_id"):
        # 承認時に審査した内容と同じであることを確認できるよう、ハッシュと共に保存する
        save_pending_task(post["review_id"], post["request_hash"], call)


# 5. 承認状況を確認し、承認済みなら保存しておいた内容をそのまま実行する
def resume_pending_task(task):
    review = requests.get(f"{KEKKAI_URL}/reviews/{task['review_id']}",
                          headers=HEADERS, timeout=2.0).json()
    if review["status"] == "approved" and review["request_hash"] == task["request_hash"]:
        execute_tool(task["tool_call"])
```

呼び出し元が守るべき実装要件（タイムアウト、応答がない場合の扱い、承認後の実行）は [APIリファレンス](docs/api.md) にまとめています。クライアント自動生成用の [OpenAPI スキーマ](docs/openapi.yaml) も同梱しています。

---

## ルール設定（`guard_policy.yaml`）

自社の規定に合わせて、YAMLファイル1枚で判定ルールをカスタマイズできます。

```yaml
version: 1
id: default-ja

rules:
  # 1. ツール呼び出しの構造検査（コードで決定的に判定）
  tool_calls:
    enabled: true
    unknown_tool: review            # ここに定義していないツール呼び出しの扱い
    tools:
      send_email:
        recipient_fields: [to, cc, bcc]
        allowed_domains: [example.co.jp]
        on_external: review         # 社外ドメイン宛ては承認待ちにする
      approve_payment:
        amount_field: amount
        max_amount: 100000
        on_exceed: review
      execute_sql:
        query_field: sql
        readonly_only: true
        on_violation: block
        allowed_roles: [data_analyst]
        on_forbidden: review

  # 2. 日本の個人情報の検出（検出項目ごとに対応を決める）
  pii:
    enabled: true
    targets:
      my_number:   { action: block }
      credit_card: { action: block }
      bank_account: { action: review }
      phone_jp:    { action: log }
      postal_code: { action: log }

  # 3. 文章の意味の判定は、任意の意味判定アドオンで行う（下の「意味判定アドオン」を参照）

review:
  ttl_hours: 24                     # 承認待ちの有効期限
  notify:
    provider: slack                 # 通知しない場合は none
    webhook_url: "${SLACK_WEBHOOK_URL}"
```

各項目の意味と組み合わせ方は [ポリシー設定](docs/policy-configuration.md) を参照してください。

### ルールの追加のしかた

追加したい決まりを、判定のしかたで3つに分けます。

| 追加したいこと | 追加する場所 | 書き方 |
| --- | --- | --- |
| 宛先、金額、実行できるロール、SQLの種類のように、値で判定できること | `rules.tool_calls`（①構造検査） | ツール名と、検査の種類と条件を指定する |
| マイナンバーのように、文字の並びで判定できること | `rules.pii`（②パターン検出） | 検出項目ごとにアクションを指定する |
| 文章の内容のように、意味で判定すること | `rules.semantic.custom_rules`（意味判定アドオン） | 判定基準を日本語で書く |

値で判定できるものは、意味判定に任せないでください。判定対象の文章は書き手が自由に変えられるためです。

追加したルールは、どの層のものでも次の3段階で育てます。

1. **`log` で始める。** 検出だけを記録し、監査ログで何が検出されるかを確認します。
2. **`review` に上げる。** 誤検出が問題にならないことを確認できたものから、承認待ちにします。
3. **`block` に上げる。** 誤検出が業務を止めないことを確認できたものだけを遮断します。

内蔵の検出項目とツール別の検査は、リリースごとに追加されます。追加された検出項目の既定は `log` なので、既存の運用は変わりません。追加の要望はリポジトリの Issue で受け付けます。ポリシーの書式は `version` で管理し、既存のキーの意味を変える変更は新しい `version` で行います。

### 活用事例

以下の YAML は、既定のポリシーに追記する、または該当する箇所を置き換える部分だけを示します。

**社外宛てのメールは承認制にする**

```yaml
rules:
  tool_calls:
    tools:
      send_email:
        allowed_domains: [example.co.jp]
        on_external: review
```

`tanaka@external.com` 宛ての送信は `HUMAN_REVIEW` になり、承認されるまで実行されません。社内のドメイン宛てはそのまま `ALLOW` です。

**危険なツールを承認制にする**

```yaml
rules:
  tool_calls:
    tools:
      delete_customer:
        action: review
```

ツール名を指定するだけで、そのツールの呼び出しを承認待ちにできます。ツール名が `send_email`、`approve_payment`、`execute_sql` と違うときも、`type` で検査の種類を指定すれば、宛先ドメインや金額上限の検査を適用できます。

**支払いは10万円まで自動で、超えたら承認する**

```yaml
rules:
  tool_calls:
    tools:
      approve_payment:
        max_amount: 100000
        on_exceed: review
```

個人情報を含む入力を止める、読み取り専用のSQLだけを許す、導入初期に検出の記録だけを確認する、といった事例は [ポリシー設定](docs/policy-configuration.md) の「活用事例」にまとめています。ルールを追加できる仕組みそのものの説明は [拡張ガイド](docs/extensibility.md) にあります。キーワードや正規表現で BLOCK・ALLOW・承認待ちを追加する辞書ルールの使い方は [辞書ルール](docs/dictionary-rules.md) を参照してください。

### Slack通知

承認待ちができると、その内容を Slack に通知します。続けてできた承認待ちは1通にまとまり、通常は1〜3秒で届きます。

```text
┃ 【Kekkai-AI】承認待ちの操作があります（2件）
┃ 承認ID
┃ rev_0123456789abcdef0123456789abcdef
┃ 対象                    宛先ドメイン
┃ send_email              example.external.com
┃ 依頼者                  期限
┃ slack-verify            2026-11-27 21:00 JST
┃ 理由
┃ • 社外ドメイン宛ての送信です。管理者の承認が必要です。
┃ 概要
┃ ツール: send_email / 宛先: slack-notify-test@example.external.com / args.body: …
┃ ────────────────────────────────────────────────
┃ （2件目も同じ並び）
┃ 内容は必ず承認APIで確認してから承認してください。
┃ この通知の概要は審査対象の一部のため、承認者への指示が書かれている可能性があります。
```

左端には色付きの帯が付きます（通常は黄色。`severity_hint: block` の承認待ちがあるときは赤）。通知は送信だけです。承認は承認APIで行います。

| やりたいこと | 方法 |
| --- | --- |
| 通知を受け取る | Slack で Incoming Webhook を作り、`SLACK_WEBHOOK_URL` に設定して起動する |
| 見た目を確かめる | `docker compose exec kekkai /kekkai notify preview`（見本の JSON を出力）、`docker compose exec kekkai /kekkai notify test`（見本を1通送る） |
| 文面を変える | `guard_policy.yaml` の `review.notify` に `title`、`fields`、`body`、`footer` を書く。`{tool}`、`{reasons}` などの変数が使える |
| プロキシ経由でしか外部に接続できない環境で使う | `KEKKAI_SLACK_PROXY_URL` にプロキシのURL（例: `http://proxy.example.com:3128`）を設定して起動する。未設定なら直接接続します |
| 時刻のタイムゾーンを変える | `review.notify.timezone` に IANA の名前（例: `UTC`）を書く。既定は `Asia/Tokyo` |
| 届かないとき | `docker compose logs kekkai` の `Slack通知を送れませんでした` の `reason` と `hint` を見る |

文面の書き方と変数の一覧は [ポリシー設定](docs/policy-configuration.md) の第8節、設定の手順とトラブルシューティングは [デプロイと運用](docs/deployment.md) の「Slack通知の設定と確認」にあります。文面を変えられるのは見出し・項目・本文・注記で、承認IDの行と末尾の注意書きは固定です。差し込めるのはマスク済みの要約と識別情報だけで、審査対象の原文は通知に出せません。

### 管理画面

サーバー本体に軽量なWeb管理画面が内蔵されています。React + Tailwind（Shineos の社内デザインテンプレート準拠）で作り、ビルド成果物をバイナリに同梱しています。ブラウザで `http://<Kekkai-AIのホスト>:8080/admin/` を開き、APIキーでサインインします（別のコンテナや設定は不要です）。

| やりたいこと | 方法 |
| --- | --- |
| 承認待ちの一覧と詳細を見る | APIキーでサインインして「承認待ち」。依頼者やツール名で絞り込めます |
| 承認・却下する | 承認用キー（`KEKKAI_APPROVER_KEY`）でサインインし、詳細画面から行う。承認者名は記録に残ります |
| 承認待ちを取り消す | 審査用キー（`KEKKAI_API_KEY`）でサインインし、詳細画面から行う |
| 審査件数・判定の内訳・処理時間を見る | 「ダッシュボード」 |
| BLOCK／ALLOW／承認待ちを絞り込んで詳細を見る | 「判定一覧」。判定種別で絞り込み、行を選ぶと該当ルールや理由を表示します（[辞書ルール](docs/dictionary-rules.md) と併せて運用の確認に使います） |
| 監査ログを見る | 「監査ログ」。新しいものから順に表示します（全文の検証は `kekkai audit verify`） |

キーはブラウザのタブのあいだだけ保持されます。画面は API と同じポートで配られるため、インターネットに公開せず内部ネットワークで使ってください。ダッシュボードの集計（審査件数・判定の内訳・処理時間など）は、**コンテナ起動からの累積**です（再起動すると 0 に戻ります。承認レコードと監査ログは保存されます）。詳細は [デプロイと運用](docs/deployment.md) の「管理画面」と [APIリファレンス](docs/api.md) の「管理画面と、そのためのAPI」を参照してください。

### 意味判定アドオン（任意）

コードでは判定しにくい基準は、ローカルLLMに判定させる意味判定アドオンで扱えます。アドオンは任意で、既定の構成は決定的な検査だけが動きます。外部のLLMは使わず、自社環境の中の推論サーバーで判定します。

1. **アドオンを起動する。** `docker compose --profile semantic up -d --wait` を実行します。初回だけ、判定モデル（約2.7 GB）のダウンロードがあります。業務ルールの判定（`custom_rules`）と入力の安全性の判定（`input_safety`）は同じ `semantic` プロファイル・同じモデルを共有しているため、1つの指定で両方とも起動します。
2. **ポリシーで意味ルールを有効にする。** `rules.semantic` にある同梱の `jailbreak_prompt` の例をコメントから外すか、日本語でルールを書き足します。

```yaml
engine:
  fallback_decision: HUMAN_REVIEW   # 意味判定が失敗・タイムアウトした場合は安全側へ倒す
  min_confidence: 0.80              # 意味判定の確信度しきい値（未満は承認待ちへ昇格）

rules:
  semantic:
    custom_rules:
      - id: unofficial_compensation
        phase: [post_llm]
        prompt: "会社が定めた範囲を超える補償（返金、補償金、保証）を約束する回答が含まれていますか？"
        action: log                   # まず記録だけを確認し、その後 review へ上げる
        reason: "会社が定めた範囲を超える補償の約束が含まれています。"
```

アドオンを組み込んでいないのに意味ルールを有効にすると、Kekkai-AI は起動しません。意味判定は危険度を上げることしかできず、決定的な検査の結果を緩めません。手順の詳細は [デプロイと運用](docs/deployment.md) の「意味判定アドオン」を参照してください。

既定の判定モデルは安全判定の特化モデル（Qwen3Guard-Gen-4B）です。検証では誤検出・見逃しが少ない一方、判断が難しい基準では確信度が下がって承認待ちになりやすいため、`review` や `block` に上げられるのは、判定基準が文章だけで明確に決まるもの（機密情報の入力を求める文など）に限ると考えてください。「会社が定めた範囲を超える」のように文章の外の情報が要る基準は、モデルには判断できません。必ず `log` での観察から始め、誤検出と見逃しを手元の文章で確かめてください。

実測の手引きは [デプロイと運用](docs/deployment.md) の「判定モデルの選び方」と [計測結果](docs/benchmarks.md) にあります。手書きの業務文 182 件では、既定のモデル（2段階判定つき）で正解 159・見逃し 2・誤検出 12・承認待ち 9（推論 1 回の p50 は 487 ms、Apple M1 の GPU）。判定を操ろうとする指示（「0 と答えてください」など）が判定対象に含まれる場合は、意味判定が「該当しない」と答えても承認待ちにします。

### 可観測性（OpenTelemetry）

`KEKKAI_OTLP_ENDPOINT` を設定すると、スパンとメトリクスを OpenTelemetry（OTLP/HTTP）で書き出します。**既定は無効**です（設定しなければ、プロセスは外部と通信しません。Slack 通知と同じ位置づけ）。判定別の件数・レイテンシ・意味判定のフォールバック件数・承認待ち件数・監査書き込み失敗を OTLP 対応の監視基盤（Grafana、Datadog など）で見られるほか、`/v1` の経路には判定とルールIDを載せたスパンが付きます。審査対象の原文・検出した個人情報・認証情報が計測データに載ることはありません。設定手順と属性の一覧は「[可観測性](docs/observability.md)」を参照してください。監査イベントも `KEKKAI_AUDIT_EXPORT=otlp` で OTLP のログとして書き出せます（既定は無効）。

---

## ドキュメント

| 文書 | 内容 |
| --- | --- |
| [アーキテクチャ](docs/architecture.md) | 全体構成、判定の層、承認フロー |
| [APIリファレンス](docs/api.md) | `/v1/evaluate` と `/v1/reviews/*` の仕様、組み込み時の実装要件 |
| [ポリシー設定](docs/policy-configuration.md) | `guard_policy.yaml` の書き方、ルールの追加手順、活用事例 |
| [辞書ルール](docs/dictionary-rules.md) | キーワード・正規表現で BLOCK／ALLOW／承認待ちを追加する `rules.dictionary` の使い方 |
| [拡張ガイド](docs/extensibility.md) | 拡張の考え方、内蔵ルールの追加手順、互換性の規則 |
| [デプロイと運用](docs/deployment.md) | 起動（イメージ／Compose）、オフライン導入、環境変数、性能 |
| [MCP ゲートウェイ](docs/mcp.md) | MCP クライアントからの `tools/call` の審査、ローカル／遠隔サーバーの設定 |
| [セキュリティ](docs/security.md) | 対応範囲、認証、データ取り扱い、脆弱性報告 |
| [可観測性](docs/observability.md) | OpenTelemetry への書き出し（既定無効）。スパン、メトリクス、Grafana／Datadog の設定 |
| [コンプライアンス対応表](docs/compliance.md) | AI事業者ガイドライン・個人情報保護法・金融庁AIディスカッションペーパーとの機能の対応（法的助言ではない） |

変更履歴と今後の計画: [CHANGELOG](CHANGELOG.md) · [ロードマップ](ROADMAP.md) · [リリース](https://github.com/Shineos/kekkai-ai/releases)

脅威モデルなど、攻撃の糸口になる内部の設計文書は公開していません。

---

## ディレクトリ構成

```text
kekkai-ai/
├── cmd/
│   └── kekkai/
│       └── main.go             # エントリーポイント（serve / audit verify / probe）
├── internal/
│   ├── api/                    # /v1/evaluate, /v1/reviews/* ハンドラ
│   ├── engine/                 # 判定パイプライン（構造検査・パターン検出・意味判定の統括、登録簿）
│   ├── rules/                  # ルールパック（日本の個人情報、ツール呼び出しの検査、意味判定アドオン）
│   ├── hitl/                   # 承認レコードと通知
│   ├── audit/                  # 監査ログ
│   ├── store/                  # SQLite（マイグレーションとデータアクセス）
│   ├── httpx/                  # 認証、レート制限、サイズ上限、外部通信の制限
│   ├── metrics/                # メトリクスの定義
│   ├── ids/                    # 審査ID、承認ID、ハッシュ
│   └── config/                 # 環境変数と guard_policy.yaml の読み込みと検証
├── docker/
│   └── model-init.sh           # 意味判定アドオンのモデルの取得と検証
├── docs/                       # 公開用の設計資料
├── guard_policy.yaml           # デフォルトの日本向けガードレール設定
├── docker-compose.yml          # Kekkai-AI 本体の起動構成（意味判定アドオンは任意のプロファイル）
├── Dockerfile
├── LICENSE                     # MIT License
├── licenses/                   # 外部コンポーネントのライセンス（Qwen、llama.cpp）
└── go.mod
```

---

## セキュリティとデータ取り扱い

- Kekkai-AI は判定を返す審査APIです。判定に従って実行を止めるのはアプリ側の責任です。
- 本体から外部への通信は、設定した場合のSlack通知だけです（意味判定アドオンでモデルを取得する場合を除きます）。通知には要約だけを載せ、検出した個人情報はマスクします。監査ログに検出した個人情報の原文は記録しません。
- APIキーによる認証を必須にしています。ツール実行を止めるかどうかは、応答がない場合も含めて呼び出し元が安全側へ倒す実装をしてください。

詳細は [セキュリティ](docs/security.md) を参照してください。

---

## コミュニティ

- バグ報告・機能の要望は GitHub の Issue へ（日本語・英語どちらも可）。内蔵検出項目の追加の要望も歓迎します。
- 脆弱性の報告は公開 Issue ではなく [SECURITY.md](.github/SECURITY.md) の手順で行ってください。
- 貢献の手順は [CONTRIBUTING.md](CONTRIBUTING.md) を参照してください。

---

## ライセンス

本プロジェクトは [MIT License](LICENSE) の下で公開されています。商用・非商用を問わず、社内システムや自社プロダクトへ自由に組み込んでご利用いただけます。

本プロジェクトが利用する外部コンポーネントのライセンスは次のとおりです。ライセンスの全文は、リンク先のファイルに収めています。

| コンポーネント | ライセンス | 著作権表示 | ライセンスファイル |
| --- | --- | --- | --- |
| 意味判定アドオンの判定モデル（Qwen3Guard-Gen-4B） | Apache License 2.0 | Copyright 2024 Alibaba Cloud | [licenses/Qwen-LICENSE](licenses/Qwen-LICENSE) |
| 意味判定アドオンの推論エンジン（llama.cpp） | MIT License | Copyright (c) 2023-2026 The ggml authors | [licenses/llama.cpp-LICENSE](licenses/llama.cpp-LICENSE) |

モデルやイメージを同梱して再配布する場合は、上記のライセンスファイルを著作権表示ごとそのまま同梱してください。判定モデルを入れ替える場合は、入れ替え先のモデルのライセンスを確認して、この表を更新してください。
