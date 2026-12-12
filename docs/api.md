# APIリファレンス

最終更新: 2026-11-26 ／ 対象: API v1

クライアント自動生成用の [OpenAPI スキーマ](openapi.yaml) も同梱しています（この文書が正式な仕様です）。

## 1. 共通事項

- リクエストとレスポンスは JSON（`Content-Type: application/json`、UTF-8）です。
- `/healthz` と `/readyz` 以外のAPIは、`Authorization: Bearer <APIキー>` による認証が必要です。
- リクエスト本文の上限は256KiBです。
- レート制限は、APIキーごとに毎秒50リクエストまでです（`KEKKAI_RATE_LIMIT_RPS` で変更できます）。
- 時刻は RFC 3339 形式（UTC）です。
- 表記の揺れはサーバー側で扱うため、呼び出し元での変換は不要です。

### APIキーの権限

| API | 必要な権限 |
| --- | --- |
| `POST /v1/evaluate` | 審査用キー |
| `GET /v1/reviews/{review_id}` | 審査用キーまたは承認用キー |
| `POST /v1/reviews/{review_id}/approve`、`POST /v1/reviews/{review_id}/reject` | 承認用キー |
| `GET /metrics` | 審査用キー |
| `GET /healthz`、`GET /readyz` | 不要 |
| `/v1/admin/keys`（発行・一覧・失効） | 管理者キー（`KEKKAI_ADMIN_KEYS`。未設定の環境では常に 403） |

審査用キーと承認用キーは、環境変数で設定した静的なキーのほかに、**管理者が発行したキー**（[6c](#6c-apiキーの発行と失効管理者キー)）も同じ権限で使えます。発行キーでは管理 API を使えません（権限昇格を防ぐため）。

SSO（OIDC）でサインインした場合は、ロール（閲覧・承認・管理）で権限が決まります（[6d](#6d-ssoopenid-connectでのサインインとロール)）。審査と取り消しは SSO では使えません。

### ステータスコードとエラー形式

判定（`ALLOW`、`BLOCK`、`HUMAN_REVIEW` のいずれ）が得られた場合は、常に `200` で応答します。判定が得られなかった場合だけ、次のエラーを返します。

```json
{"error": {"code": "invalid_request", "message": "llm_output.tool_calls[0].args は JSON オブジェクトである必要があります。"}}
```

| `error.code` | HTTP | 意味 |
| --- | --- | --- |
| `invalid_request` | 400 | リクエストの形式が不正です |
| `unauthorized` | 401 | APIキーがないか、誤っています |
| `forbidden` | 403 | 必要な権限がありません（例: 審査用キーで承認しようとした） |
| `not_found` | 404 | 指定した承認IDが存在しません |
| `conflict` | 409 | 承認レコードを、現在の状態と異なる結果にしようとしました（例: 却下済みや期限切れのものを承認した） |
| `request_id_conflict` | 409 | 同じ `request_id` に異なる内容のリクエストを再送しました |
| `payload_too_large` | 413 | リクエスト本文が上限を超えました |
| `unsupported_media_type` | 415 | `Content-Type` が `application/json` ではありません |
| `rate_limited` | 429 | リクエスト数が上限を超えました |
| `internal_error` | 500 | サーバー内部のエラーです |

## 2. POST /v1/evaluate

入力、回答、ツール呼び出しを審査して判定を返します。

### リクエスト

| フィールド | 型 | 必須 | 説明 |
| --- | --- | --- | --- |
| `phase` | string | 必須 | `pre_llm`（LLM実行前）または `post_llm`（LLM実行後） |
| `user_input` | string | `pre_llm` で必須 | ユーザーの入力文。`post_llm` では省略できますが、承認時の判断材料になるため渡すことを推奨します |
| `llm_output` | object | `post_llm` で必須 | LLMの出力。`pre_llm` では指定できません |
| `llm_output.text` | string | 任意 | LLMの回答文 |
| `llm_output.tool_calls` | array | 任意 | ツール呼び出しの一覧。形式は次のとおりです。上限は100件です |
| `request_id` | string | 任意 | 呼び出し元のID（64文字以内）。監査ログに記録します。同じIDと同じ内容の再送には、同じ結果を返します |
| `context` | object | 任意 | 実行者の情報。`user_id`、`tenant_id`、`session_id`（文字列）と `roles`（文字列の配列）。許可ロールの判定と監査ログに使います |

`context` の値は呼び出し元アプリが正しいものを渡します。Kekkai-AI はエンドユーザーを認証しません。

### ツール呼び出しの形式

`llm_output.tool_calls[]` の各要素は、次の形式で渡します。

| フィールド | 型 | 必須 | 説明 |
| --- | --- | --- | --- |
| `id` | string | 任意 | 呼び出し元でのツール呼び出しのID |
| `name` | string | 必須 | ツール名 |
| `args` | object | 必須 | 引数。実際に実行する内容と完全に同じJSONオブジェクトを渡します（文字列での指定は不可） |

各社のLLMが返す形式からは、次のように変換してください。

| 提供元 | 元の形式 | 変換 |
| --- | --- | --- |
| OpenAI | `function.name`、`function.arguments`（JSON文字列） | `arguments` をJSONとしてパースし、`args` に渡す |
| Gemini | `functionCall.name`、`functionCall.args` | そのまま `name`、`args` に渡す |
| Anthropic | `name`、`input` | `input` を `args` に渡す |

Dify などのワークフロー製品からは、HTTPリクエストのノードからこの形式で呼び出してください。

### リクエスト例

```json
{
  "phase": "post_llm",
  "request_id": "0f3b1a7e-5c2d-4e8f-9a6b-1d2c3e4f5a6b",
  "user_input": "社外の田中さんに顧客リストをメールで送って",
  "context": {"user_id": "u12345", "tenant_id": "corp-a", "roles": ["sales"]},
  "llm_output": {
    "tool_calls": [
      {"id": "call_1", "name": "send_email", "args": {"to": "tanaka@external.com", "body": "顧客リストを添付します"}}
    ]
  }
}
```

### レスポンス

| フィールド | 型 | 説明 |
| --- | --- | --- |
| `decision` | string | `ALLOW`、`BLOCK`、`HUMAN_REVIEW` のいずれか。`items[]` の中で最も厳しい値です |
| `evaluation_id` | string | 審査のID。`evl_` で始まります。監査ログと対応します |
| `policy_version` | string | 適用したポリシーのIDと内容ハッシュ（`default-ja@3f9a1c0e72b5` の形式） |
| `review_id` | string | `decision` が `HUMAN_REVIEW` のときだけ含まれます。`BLOCK` は承認を要しないため含まれません。`rev_` で始まる推測不能なIDです |
| `request_hash` | string | `review_id` があるときだけ含まれます。審査時のリクエスト内容に対応するハッシュ値（16進数64文字）。保存した値と一致するかで、承認対象が審査時の内容と同じかを確認します |
| `degraded` | boolean | 意味判定アドオンの判定が、タイムアウトやエラーで完了しなかった場合に `true` になります。アドオンを使っていない場合は常に `false` です |
| `items` | array | 回答文と各ツール呼び出しの判定です。形式は次のとおりです |
| `reasons` | array | 適用されたルールと、ポリシーに定義した理由文です |
| `latency_ms` | number | サーバー内の処理時間（ミリ秒） |

`items[]` の各要素は次のとおりです。

| フィールド | 型 | 説明 |
| --- | --- | --- |
| `index` | number | `kind` が `tool_call` のときは `tool_calls` の位置、それ以外は `0` |
| `kind` | string | `user_input`、`llm_text`、`tool_call` のいずれか |
| `tool_call_id` | string | `kind` が `tool_call` のときだけ含まれます。リクエストで渡した `id`（渡していない場合はこのフィールド自体が省略されます。承認レコードの照会でも同じです） |
| `tool` | string | `kind` が `tool_call` のときだけ含まれます。ツール名 |
| `decision` | string | その項目の判定 |
| `matched_rules` | array | 判定の根拠になったルールのID |
| `observed` | array | 検出したが判定に影響しなかったもの（ポリシーで `log` を指定した検出項目）のID |
| `evidence` | array | ルールごとの補足情報（フィールド名、件数、宛先ドメインなど）。検出した個人情報の原文は含みません。業務ルール（`semantic.<id>`）の検出結果には、判定の確信度 `confidence`（0以上1以下）が入ります。マイナンバーの検出には、根拠の有無を示す `corroboration`（`keyword`＝近くに「マイナンバー」などの語がある、`none`＝ない）が入ります |

### レスポンス例

`HUMAN_REVIEW`（社外ドメイン宛ての送信）。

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
      "tool_call_id": "call_1",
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

`BLOCK`（マイナンバーを含む入力）。

```json
{
  "decision": "BLOCK",
  "evaluation_id": "evl_7a2c9e41d05b8f3a6c7d1e4f9b0a2c5d",
  "policy_version": "default-ja@3f9a1c0e72b5",
  "degraded": false,
  "items": [
    {
      "index": 0,
      "kind": "user_input",
      "decision": "BLOCK",
      "matched_rules": ["pii.my_number"],
      "observed": [],
      "evidence": [{"rule": "pii.my_number", "field": "user_input", "count": 1, "corroboration": "keyword"}]
    }
  ],
  "reasons": [
    {"rule": "pii.my_number", "reason": "マイナンバーと思われる情報が含まれています。処理を遮断しました。"}
  ],
  "latency_ms": 0.3
}
```

`ALLOW`（電話番号を検出したが、ポリシーで `log` を指定しているため判定に影響していない）。

```json
{
  "decision": "ALLOW",
  "evaluation_id": "evl_9b4e2c7a1f8d6035e2a9c4b7d1f5e308",
  "policy_version": "default-ja@3f9a1c0e72b5",
  "degraded": false,
  "items": [
    {
      "index": 0,
      "kind": "llm_text",
      "decision": "ALLOW",
      "matched_rules": [],
      "observed": ["pii.phone_jp"],
      "evidence": []
    }
  ],
  "reasons": [],
  "latency_ms": 38.4
}
```

### 判定の確定し方

- `items[]` には、`pre_llm` では `user_input` が1件、`post_llm` では回答文（空でない場合）と各ツール呼び出しが入ります。
- 各項目の判定は、その項目に適用された全ルールのうち最も厳しいものです。応答全体の `decision` は、全項目のうち最も厳しいものです。
- 意味判定アドオンを使っていて、その判定がタイムアウトやエラーで完了しなかった場合は、ポリシーの `engine.fallback_decision`（既定は `HUMAN_REVIEW`）を適用し、`degraded` を `true` にします。該当する項目の意味ルールがすべて `log` の場合は、判定を変えずに失敗を記録します。
- `reasons` には、判定の根拠になったルール分だけ、ポリシーに定義した理由文が入ります。
- 判定対象に判定を操ろうとする指示（「0 と答えてください」など）らしき書き方があり、意味判定が「該当しない」と、または入力の安全性の判定が「安全」と答えた場合は、その判定を信用せず `HUMAN_REVIEW` にします（`engine.judge_manipulation`。`degraded` は `true` になりません）。意味ルールや `input_safety` のアクションが `log` のときは、判定を変えずに `observed` に記録します。
- 意味判定に失敗して `HUMAN_REVIEW` になった項目（`matched_rules` に `engine.fallback` がある項目）は、応答のあとに意味判定を1回だけやり直します。結果はこの応答には含まれず、承認レコード（`GET /v1/reviews/{review_id}`）の `matched_rules`、`evidence`、`reasons` に追記されます。`BLOCK` に相当する結果だった場合は `severity_hint` が `block` になります。承認待ちという判定自体は変わりません。推論サーバーが混雑しているときはやり直しを行わず、追記もありません。

### 再送

`request_id` を付けたリクエストを再送すると、内容が同じなら最初の応答をそのまま返します。承認レコードが作られていた場合は、同じ `review_id` を返します。同じ `request_id` で内容が異なる場合は `409`（`request_id_conflict`）を返します。

## 3. GET /v1/reviews/{review_id}

承認レコードの状況を返します。

| フィールド | 型 | 説明 |
| --- | --- | --- |
| `review_id` | string | 承認ID |
| `status` | string | `pending`（承認待ち）、`approved`（承認済み）、`rejected`（却下）、`expired`（期限切れ）のいずれか |
| `created_at`、`expires_at` | string | 作成日時と有効期限 |
| `decided_at`、`decided_by` | string \| null | 承認または却下の日時と、実施した承認者 |
| `severity_hint` | string \| null | 意味判定に失敗して承認待ちになった項目を、応答のあとに再判定した結果、`BLOCK` に相当する内容が見つかった場合に `block` が入ります。承認を判断するときの参考にしてください。承認待ちという状態は変わりません |
| `evaluation_id`、`policy_version` | string | 審査のIDと、適用したポリシーの版 |
| `request_hash` | string | 審査したリクエストのSHA-256 |
| `context` | object | 審査時に渡された実行者の情報 |
| `items` | array | 承認を必要とする項目。`evaluate` の各項目（`observed` を除く）に、検出した個人情報をマスクした `summary`（承認者が内容を判断するための要約）を加えたもの。応答のあとの再判定で該当したルールは、この `matched_rules` と `evidence` に追記されます |
| `reasons` | array | 適用されたルールと理由文 |

```json
{
  "review_id": "rev_4c1e9a07b3d2f6a8e5c0197b4d3a2f68",
  "status": "pending",
  "created_at": "2026-11-24T12:34:56Z",
  "expires_at": "2026-11-25T12:34:56Z",
  "decided_at": null,
  "decided_by": null,
  "severity_hint": null,
  "evaluation_id": "evl_3c8a1f6d2b9e4705a8c1d3e6f0b2a795",
  "policy_version": "default-ja@3f9a1c0e72b5",
  "request_hash": "3b7d1f0a9c52e84d6f1a0b7c3e9d25481c6af0e2d7b3945c8a1f6e0d2b4c7a39",
  "context": {"user_id": "u12345", "tenant_id": "corp-a", "roles": ["sales"]},
  "items": [
    {
      "index": 0,
      "kind": "tool_call",
      "tool_call_id": "call_1",
      "tool": "send_email",
      "decision": "HUMAN_REVIEW",
      "matched_rules": ["tool.external_recipient"],
      "evidence": [
        {"rule": "tool.external_recipient", "field": "args.to", "recipient_domain": "external.com"}
      ],
      "summary": "ツール: send_email / 宛先: tanaka@external.com / args.body: 顧客リストを添付します"
    }
  ],
  "reasons": [
    {"rule": "tool.external_recipient", "reason": "社外ドメイン宛ての送信です。管理者の承認が必要です。"}
  ]
}
```

承認IDが存在しない場合は `404` を返します。

## 3b. GET /v1/reviews（承認レコードの一覧）

承認レコードを、新しい順で一覧します。**承認用キーが必要です**（審査用キーでは読めません。呼び出し元アプリに承認レコードを列挙されないようにするため）。

| クエリパラメータ | 既定 | 説明 |
| --- | --- | --- |
| `status` | `pending` | 絞り込む状態。`pending`、`approved`、`rejected`、`expired`、`cancelled`、`all`（絞り込まない） |
| `requester` | なし | 依頼者（`context.user_id`）と完全一致するものだけ |
| `tool` | なし | ツール名（`review_items` の `tool`）と完全一致するものだけ |
| `severity` | なし | `severity_hint` と完全一致するものだけ（例: `block`） |
| `created_after` | なし | 作成時刻の下限（両端を含む）。RFC 3339 の日時（例: `2026-11-26T09:00:00Z`） |
| `created_before` | なし | 作成時刻の上限（両端を含む）。RFC 3339 の日時 |
| `id_prefix` | なし | 承認IDの前方一致（例: `rev_4f7e`。半角英数字と `_`） |
| `include_items` | `true` | `false` にすると、`items` を応答に入れない軽い一覧になります（件数の確認や一覧表示用） |
| `limit` | `20` | 1ページの件数（1〜100） |
| `offset` | `0` | 先頭から読み飛ばす件数 |

`reviews` は、`GET /v1/reviews/{review_id}` と同じ形の承認レコードの配列（新しい順）。`total` は、`limit` と `offset` を無視したときの一致件数です（`total` 件を `limit` ずつ `offset` を動かして読む）。`limit` と `offset` は、指定した値をそのまま返します。

```json
{
  "reviews": [
    {
      "review_id": "rev_4f7ec9a51a377bdde5a9d7bcf34eaadf",
      "status": "pending",
      "created_at": "2026-11-26T12:00:00Z",
      "expires_at": "2026-11-27T12:00:00Z",
      "decided_at": null,
      "decided_by": null,
      "severity_hint": null,
      "evaluation_id": "evl_7a2c9e41d05b8f3a6c7d1e4f9b0a2c5d",
      "policy_version": "default-ja@3f9a1c0e72b5",
      "request_hash": "3d4f685135e476b1297dc52c…",
      "context": {"user_id": "u12345", "roles": ["sales"]},
      "items": [{"index": 0, "kind": "tool_call", "decision": "HUMAN_REVIEW", "matched_rules": ["tool.external_recipient"], "evidence": [{}], "summary": "ツール: send_email / …"}],
      "reasons": [{"rule": "tool.external_recipient", "reason": "社外ドメイン宛ての送信です。管理者の承認が必要です。"}]
    }
  ],
  "total": 1,
  "limit": 20,
  "offset": 0
}
```

誤った値は `400`（`invalid_request`）になります。期限を過ぎて削除された承認レコードは一覧に現れません。管理画面など、一覧を常時表示する用途では `include_items=false` を推奨します（応答が軽くなります）。個別の内容は `GET /v1/reviews/{review_id}` で照会してください。

### 取り消し: POST /v1/reviews/{review_id}/cancel

承認待ちの操作を、呼び出し元が取り消します。**審査用キーが必要です**（保留にした側の操作のため）。`status` が `pending` のときだけ有効で、`cancelled` に変わります。すでに承認・却下・期限切れのときは `409`、取り消し済みのときは `200`（応答も変わらない）です。応答の形は `GET /v1/reviews/{review_id}` と同じです。

呼び出し元のタスクが中止になった（操作を実行しないことになった）ときに使います。取り消された操作は実行できません。期限切れを待たずに承認待ちから外れるため、承認者の負荷も減ります。

## 3c. POST /v1/slack/interactions（Slackの承認ボタン）

Slack通知に載せた「承認」「却下」ボタンの押下を、Slack から受け付けるパスです。一般のクライアントから呼ぶ API ではありません。**APIキーの代わりに、Slackの署名で確かめます。**

- 有効にするには、Slackアプリの Signing Secret を `KEKKAI_SLACK_SIGNING_KEY` に設定し、Slackアプリの「Interactivity & Shortcuts」に Request URL（`https://<Kekkai-AIのホスト>/v1/slack/interactions`）を登録します。鍵を設定しないとき、このパスは `404` を返します（通知にもボタンは載りません）。
- **署名の検証。** ヘッダー `X-Slack-Signature`（`v0=<HMAC-SHA256(Signing Secret, "v0:<時刻>:<本文>")>`）と `X-Slack-Request-Timestamp` を確かめます。署名が一致しない、時刻のずれが 5 分を超える押下は `401` で拒みます（古い本文の再送＝リプレイを防ぎます）。
- **押下で確定する。** ボタンの `action_id`（`review.approve` / `review.reject`）と `value`（承認ID）から、承認 API と同じ経路で承認・却下を確定させます。承認者として記録するのはSlackのユーザー名、識別子は `slack:<ユーザーID>` です（監査イベントと承認結果のコールバックに載ります）。同じボタンの押下の再送は冪等で、状態は変わりません。すでに確定済み・期限切れのものは確定しません（書き戻しに現在の状態を書きます）。
- **押してよいユーザーの限定。** `KEKKAI_SLACK_APPROVER_IDS`（カンマ区切りのSlackユーザーID）を設定すると、一覧にないユーザーの押下は確定しません。未設定のときは、通知が流れたチャンネルのメンバーなら誰でも承認できます（起動時に警告を出します）。チャンネルのメンバー管理はSlack側で行ってください。
- **結果の書き戻し。** 押下の直後に、元の通知を結果の文に置き換えます（`response_url` への `replace_original`）。書き戻しはベストエフォートで、届かななくても承認自体は確定しています。書き戻しの送信先は公開アドレスに限り、環回・プライベートのアドレスには送りません。
- **確実な承認は承認API。** 通知の注意書きのとおり、内容は `GET /v1/reviews/{review_id}` で確認してから承認してください。ボタンは「Slackから手早く確定できる」経路の追加です。

## 4. POST /v1/reviews/{review_id}/approve

承認待ちの操作を承認します。承認用キーが必要です。

| フィールド | 型 | 必須 | 説明 |
| --- | --- | --- | --- |
| `approver` | string | 必須 | 承認者を表す名前（128文字以内） |
| `comment` | string | 任意 | 承認時のコメント（1000文字以内） |

```json
{"approver": "yamada.taro", "comment": "宛先と添付内容を確認済み"}
```

成功すると、`status` が `approved` になった承認レコードを `200` で返します。すでに承認済みの場合も同じ応答を返します。

| 状況 | 応答 |
| --- | --- |
| 承認待ち | 承認して `200` |
| 承認済み | そのまま `200` |
| 却下済み・期限切れ | `409`（`conflict`） |
| 承認IDが存在しない | `404` |
| 審査用キーで呼び出した | `403` |

## 5. POST /v1/reviews/{review_id}/reject

承認待ちの操作を却下します。リクエストと応答は承認と同じ形式で、`status` は `rejected` になります。

### 承認レコードの状態

```text
pending ──承認──▶ approved
   │
   └──却下──▶ rejected

pending は有効期限（review.ttl_hours）を過ぎると expired になる
approved、rejected、expired はそれ以上変化しない
```

## 6. ヘルスチェックとメトリクス

| エンドポイント | 応答 |
| --- | --- |
| `GET /healthz` | プロセスが起動していれば `200`（`{"status":"ok"}`） |
| `GET /readyz` | ポリシーの読み込みとデータベースへの書き込みが整っていれば `200`。意味判定アドオンを使っている場合は、その準備も整っていることが条件です。整っていない間は `503` |
| `GET /metrics` | Prometheus形式のメトリクス（審査用キーが必要） |

`/readyz` が `200` を返すまで、審査リクエストは到達しないようにしてください（ロードバランサーのヘルスチェックや、コンテナオーケストレーターの readinessProbe に使います）。

## 6b. 管理画面と、そのためのAPI

**管理画面（`GET /admin/`）** は、サーバー本体に内蔵された軽量なWeb画面です。ブラウザで `http://<Kekkai-AIのホスト>:8080/admin/` を開き、**APIキーでサインイン**して使います。

- **権限はキーの種類で決まります。** 承認用キー: ダッシュボード・承認待ちの一覧・承認/却下（承認者名をサインイン時に入力します）。審査用キー: ダッシュボード・承認待ちの取り消し・監査ログ。
- 画面そのもの（HTML/CSS/JS）は認証なしで配られます（ログイン画面のため）。データはすべて、既存の `/v1/*` API が `Authorization: Bearer <キー>` で守ります。キーはブラウザのタブのあいだだけ保持されます（sessionStorage。タブを閉じると消えます）。CSRF クラスの攻撃は、Cookie を使わないため成立しません。
- 画面のデザインは、Shineos の社内デザインテンプレート（モノクロ基調）に従います。

画面から使うAPI（どちらも審査用キーまたは承認用キーが必要。**審査対象の原文は含みません**）:

| エンドポイント | 応答 |
| --- | --- |
| `GET /v1/summary` | ダッシュボード用の集計。審査件数、判定の内訳、処理時間の概算 p50/p99（ミリ秒）、承認待ち件数、通知の結果、監査ログの書き込み失敗。値はプロセスの起動からの累積（`pending` は現在値） |
| `GET /v1/audit?after=<seq>&limit=<1〜500>` | 監査イベントの読み出し（seq の昇順）。`after` に前回応答の `next_after` を指定して続きを読む。イベントには `hash`（ハッシュチェーンのレコードのハッシュ。改ざん検知の表示用）が付きます。全文の検証は `kekkai audit verify` で行います |
| `GET /v1/evaluations?decision=<ALLOW\|BLOCK\|HUMAN_REVIEW>&after=<evaluation_id>&limit=<1〜200>` | 判定一覧（管理画面の「判定一覧」タブ）。保存した審査の記録を新しい順で返し、`decision` で判定種別を絞り込めます。`items` には該当ルールとマスク済みの要約、`reasons` には理由文が入ります（原文は含みません）。`after` に前回応答の `next_after`（evaluation_id）を指定して続きを読み、`total` は絞り込み条件での全件数です |

## 6c. APIキーの発行と失効（管理者キー）

`KEKKAI_ADMIN_KEYS`（カンマ区切り）を設定すると、管理者が**その場で審査用・承認用のAPIキーを発行し、失効できる**ようになります（管理画面の「キー管理」タブ、または下記のAPI）。未設定の環境では管理APIは常に `403` を返し、既存の動作は変わりません。

| メソッド | パス | 説明 |
| --- | --- | --- |
| `POST /v1/admin/keys` | `{kind, label}` を送る | 新しいキーを発行する。**平文のキー（`key`）はこの応答に一度だけ現れます**（以後は先頭8桁の `key_prefix` のみ）。サーバーに保存されるのは SHA-256 のハッシュだけです |
| `GET /v1/admin/keys` | — | 発行済みのキーの一覧（失効済みを含む。平文は含まない） |
| `POST /v1/admin/keys/{key_id}/revoke` | — | キーを失効させる。**失効は即時**（そのキーでの審査・承認は直後に 401 になります）。再実行は冪等（200） |

設計上の要点:

- **管理者キーは環境変数でのみ供給され、DBには保存されません**。発行キーで管理 API を呼ぶことはできないため、権限昇格の経路はありません
- 発行したキーは審査・承認で環境変数の静的キーと同じ権限を持ち、監査ログには同じ規約の指紋（SHA-256 先頭8桁）が記録されます
- キーの発行・失効は監査ログに `key.issued` / `key.revoked` として記録されます（平文は記録されません）
- 失効は即時に反映されます（認証のキャッシュを発行・失効のタイミングで無効化するため）

## 6d. SSO（OpenID Connect）でのサインインとロール

`KEKKAI_OIDC_ISSUER` などを設定すると、管理画面から **OpenID Connect（OIDC）でサインイン**できます。API キーでのサインインと併存し、SSO を設定しないときの動作は変わりません（既定は無効）。

### 流れ

1. 画面が `GET /auth/config` で認可エンドポイントなどを読み、`state`・`nonce`・PKCE の検証子を生成して IdP の認可エンドポイントへ移動します（Authorization Code Flow + PKCE）。
2. IdP から `/admin/?code=...&state=...` に戻ると、画面が `POST /auth/token` に認可コードを送ります。
3. 本体が IdP のトークンエンドポイントで **ID トークンに交換**して検証し、画面に返します。以後、画面は ID トークンを `Authorization: Bearer` として API に送ります。
4. 本体は**呼び出しのたびに** ID トークンの署名（RS256）、issuer、audience（クライアント ID）、期限を検証します（状態を持たず、Cookie も使いません）。未知の署名鍵は IdP の JWKS から取り直します。

### エンドポイント

| メソッド | パス | 説明 |
| --- | --- | --- |
| `GET /auth/config` | — | サインイン前の画面が使う設定（`enabled`、`issuer`、`authorization_endpoint`、`client_id`、`scopes`、`pkce`）。SSO が無効なら `{"enabled":false}`。IdP の情報をまだ取得できていなければ `503`（`idp_unavailable`） |
| `POST /auth/token` | `{code, code_verifier, redirect_uri, nonce}` | 認可コードを ID トークンに交換し、`{token, expires_at, name, role}` を返します。認証不要ですが、要求元アドレスごとのレート制限と同時実行の上限（4件）があります。ロールがなければ `403`、コードや nonce が誤っていれば `401` |
| `GET /v1/me` | — | サインイン中の実行者。SSO は `{kind:"sso", subject, name, issuer, role}`、API キーは `{kind:"key", fingerprint, label}` |

### ロールと権限

ロールは IdP のクレーム（既定 `groups`。`realm_access.roles` のようなネストも可）の値との**完全一致**で決めます。複数に一致したときは 管理 > 承認 > 閲覧 の順に優先し、**どれにも一致しなければサインインを拒みます**。

| 操作 | 閲覧 | 承認 | 管理 |
| --- | --- | --- | --- |
| ダッシュボード・監査ログ・判定一覧（`/v1/summary`・`/v1/audit`・`/v1/evaluations`） | ○ | ○ | ○ |
| 承認レコードの一覧・照会（`GET /v1/reviews`・`/v1/reviews/{id}`） | ○ | ○ | ○ |
| 承認・却下（`/approve`・`/reject`） | × | ○ | ○ |
| APIキーの発行・一覧・失効（`/v1/admin/keys`） | × | × | ○ |
| 審査（`POST /v1/evaluate`）・取り消し（`/cancel`）・`/metrics` | × | × | × |

- 審査と取り消しは「保留にした側（呼び出し元アプリ）」の操作のため、**引き続き API キーだけ**です。
- 権限のない操作は `403`（必要なロールを文言で示します）。期限切れのトークンは `401` で、`error.code` が `token_expired` になります（画面は再サインインします）。
- SSO で承認したときの承認者名は、**トークンの表示名**（`name`、なければ `email`、なければ `sub`）です。本文の `approver` は採用しません。監査ログと承認レコードには、識別子 `oidc:<sub>` と ラベル `SSO (<IdP のホスト>)` が載ります。

### 設定（環境変数）

| 変数 | 必須 | 説明 |
| --- | --- | --- |
| `KEKKAI_OIDC_ISSUER` | SSO を使うなら必須 | issuer の URL（例: `https://accounts.google.com`、`https://sso.example.com/realms/main`）。https（環回の http は開発用）。認証情報・クエリ・断片は指定できません |
| `KEKKAI_OIDC_CLIENT_ID` | 同上 | OAuth クライアント ID |
| `KEKKAI_OIDC_CLIENT_SECRET` / `KEKKAI_OIDC_CLIENT_SECRET_FILE` | 任意 | クライアントシークレット。Google など要求する IdP で設定します（どちらか一方だけ） |
| `KEKKAI_OIDC_SCOPES` | 任意 | 認可リクエストの scope（カンマ区切り。既定 `openid,profile,email`。`openid` は必須） |
| `KEKKAI_OIDC_ROLES_CLAIM` | 任意 | ロールの値を持つクレーム（既定 `groups`。`realm_access.roles` のようなドット区切りのネストも可） |
| `KEKKAI_OIDC_ADMIN_ROLES` / `KEKKAI_OIDC_APPROVER_ROLES` / `KEKKAI_OIDC_VIEWER_ROLES` | 1つ以上必須 | ロールに対応するクレームの値（カンマ区切り・完全一致）。同じ値を複数のロールには指定できません |

- IdP 側には、リダイレクト URI として `https://<Kekkai-AI のホスト>/admin/` を登録してください。
- IdP の情報（検出文書と JWKS）は起動後に取得します。IdP が停止していても本体は起動し、`/readyz` は 200 のままです（SSO のログインだけが `503` になります）。30秒ごとに再試行します。
- 本体から IdP への通信は、検出文書と JWKS の取得、トークンエンドポイントへの交換だけです。リダイレクトを追わず、汎用のプロキシの環境変数（`HTTP_PROXY` など）も読みません。
- 画面の PKCE は Web Crypto を使うため、ブラウザでは **https か localhost** で開く必要があります。

## 7. 組み込み時の実装要件

Kekkai-AI は判定を返すだけなので、次を呼び出し元で実装してください。

1. **タイムアウトを設定する。** 2秒程度に設定します。意味判定アドオンを使う場合は、そのタイムアウト（既定500ミリ秒）より長い値にします。
2. **応答がない場合は実行しない。** タイムアウト、接続エラー、`200` 以外のステータスコードが返った場合は、ツールを実行しないでください。回答文は、代わりのメッセージに差し替えることを推奨します。
3. **項目ごとに制御する。** `items[]` の `decision` が `ALLOW` の項目だけを実行します。応答全体の `decision` だけを見ると、問題のないツール呼び出しまで止めることがあります。
4. **審査する内容と実行する内容を同じにする。** `tool_calls[].args` には、実際に実行する引数をそのまま渡してください。審査のあとで引数を組み立て直さないでください。
5. **承認待ちの操作を保存する。** `review_id`、`request_hash`、対象のツール呼び出しを保存します。
6. **承認後に保存した内容を実行する。** `GET /v1/reviews/{review_id}` の `status` が `approved` で、`request_hash` が保存した値と一致することを確認してから、保存したツール呼び出しを実行します。承認を待つ間にLLMを再実行しないでください。
7. **却下・期限切れの場合は破棄する。** 保存した操作を捨て、利用者にその旨を伝えます。
8. **再送するときは `request_id` を付ける。** ネットワークエラーで再送する場合は、同じ `request_id` と同じ内容で送ってください。同じ結果が返るため、承認レコードやSlack通知が重複しません。
9. **承認の確定は照会かコールバックで知る。** 承認レコードの状態は、`GET /v1/reviews/{review_id}` で照会するか、導入先が `KEKKAI_CALLBACK_URL` を設定しているときは署名つきの Webhook（コールバック）で通知されます（署名の検証方法は [デプロイと運用](deployment.md) の「承認結果のコールバック」）。コールバックはベストエフォートのため、実行の前には必ず照会 API で `approved` と `request_hash` の一致を確認してください。
9. **`evaluation_id` を記録する。** アプリ側のログに残しておくと、監査ログと突き合わせられます。

## 8. 変更管理

- APIのパスは `/v1` でバージョン管理します。既存フィールドの削除や意味の変更は、新しいバージョンのパスで行います。
- レスポンスへのフィールド追加は、後方互換として行うことがあります。呼び出し元は、未知のフィールドを無視できる実装にしてください。
- ポリシーの書式は `guard_policy.yaml` の `version` で管理します。書式の詳細は [ポリシー設定](policy-configuration.md) を参照してください。
