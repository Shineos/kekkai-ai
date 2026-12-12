# デプロイと運用

最終更新: 2026-11-25 ／ 対象: v1（MVP）

## 1. 構成

`docker compose up -d` で起動するのは、Kekkai-AI 本体だけです。モデルは使いません。

| コンテナ | 役割 | ホストへの公開 |
| --- | --- | --- |
| `kekkai` | Kekkai-AI 本体（Go）。判定、承認レコード、監査ログ | `8080` |

文章の意味を判定する意味判定アドオンは既定の構成には含まれません。`docker compose --profile semantic up -d --wait` で追加すると、判定モデル（約2.7 GB）の初回ダウンロードのうえ、業務ルールの判定と入力の安全性の判定の両方が使えるようになります。アドオンの構成は「11. 意味判定アドオン」のとおりです。

## 2. 必要環境

| 項目 | 目安 | 備考 |
| --- | --- | --- |
| CPU | 1 vCPU 以上 | 2 vCPU 以上を推奨 |
| メモリ | 512 MB 以上 | 1 GB 以上を推奨 |
| ディスク | 200 MB 以上 | イメージとデータ領域 |
| GPU | 不要 | |
| ソフトウェア | Docker Engine、Docker Compose v2 | |

意味判定アドオンを使う場合は、アドオンの分のリソースが別に必要です（「11. 意味判定アドオン」）。

## 3. オンライン環境で導入する

### 公開イメージ（GHCR）から起動する

ビルドせずに、公開済みのイメージを起動します。`linux/amd64` と `linux/arm64` の両方があります。

```bash
export KEKKAI_API_KEY=$(openssl rand -hex 32)          # 審査用キー
export KEKKAI_APPROVER_KEY=$(openssl rand -hex 32)     # 承認用キー

docker run -d --name kekkai --restart unless-stopped \
  -p 127.0.0.1:8080:8080 \
  -e KEKKAI_EVALUATOR_KEYS="$KEKKAI_API_KEY" \
  -e KEKKAI_APPROVER_KEYS="$KEKKAI_APPROVER_KEY" \
  -v kekkai-data:/data \
  ghcr.io/shineos/kekkai-ai:v0.3.0

# 準備が整うと {"status":"ok"} が返る
curl -s http://localhost:8080/readyz
```

- タグはリリースごとに固定されています（例: `v0.3.0`）。本番では `:latest` ではなくタグを固定してください。更新するときは新しいタグで `docker run` を作り直します。
- イメージのバージョンは `docker run --rm ghcr.io/shineos/kekkai-ai:v0.3.0 version` で確認できます。
- API は HTTP です。他のホストから到達させる場合は TLS を前段に置き、公開するポートは必要最小限に絞ってください。
- データは名前付きボリューム `kekkai-data` に残ります。ホストのディレクトリをバインドマウントすると、実行ユーザー（uid 65532）が書き込めないことがあります（「6. ボリューム」）。

Compose の設定（環境変数・ヘルスチェック・ネットワーク）をそのまま使い、イメージだけ公開版にする場合は、上書きファイルを使います。

```bash
KEKKAI_IMAGE_TAG=v0.3.0 docker compose \
  -f docker-compose.yml -f docker-compose.image.yml up -d --wait
```

### イメージの署名と SBOM を確認する

v0.3.1 以降の公開イメージは、リリースのたびに cosign の keyless 署名（GitHub Actions の OIDC）で
署名され、CycloneDX の SBOM が attestation としてイメージに紐づきます。SBOM と Trivy のスキャン結果は
各 [GitHub Release](https://github.com/Shineos/kekkai-ai/releases) にも添付されます。
v0.3.0 は署名を導入する前のリリースのため、下の検証は通りません。

```bash
IMAGE=ghcr.io/shineos/kekkai-ai:v0.3.1
cosign verify \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity-regexp '^https://github.com/Shineos/kekkai-ai/' "$IMAGE"

cosign verify-attestation --type cyclonedx \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity-regexp '^https://github.com/Shineos/kekkai-ai/' "$IMAGE"
```

Trivy は CRITICAL / HIGH（修正版があるもの）を検出するだけで、現時点ではリリースを止めません。
検出結果は `trivy.json` として Release とワークフローの成果物に残ります。

### ソースからビルドする（Docker Compose）

```bash
git clone https://github.com/Shineos/kekkai-ai
cd kekkai-ai

export KEKKAI_API_KEY=$(openssl rand -hex 32)          # 審査用キー
export KEKKAI_APPROVER_KEY=$(openssl rand -hex 32)     # 承認用キー

docker compose up -d --wait   # 初回はイメージをビルドします。準備が整うと戻ります

# 準備が整うと {"status":"ok"} が返る
curl -s http://localhost:8080/readyz
```

生成したAPIキーは環境変数に入れます。ファイルに書き残さないでください。

Slackに承認待ちを通知する場合は、起動する前に `SLACK_WEBHOOK_URL` を設定します（「9. 運用」の「Slack通知の設定と確認」）。

起動できないときは `docker compose up -d --wait` がエラーで止まります。原因は `docker compose logs kekkai` で確認できます（APIキーの未設定、ポリシーの誤り、意味判定アドオンの設定もれなど）。APIキーはどのコマンドでも必須ではないため、キーを設定していないターミナルでも `docker compose ps`、`logs`、`down` は実行できます。

### Kubernetes（Helm）

単一レプリカ前提の Helm チャートを [`deploy/helm/kekkai`](../deploy/helm/kekkai/README.md) に置いています。
SQLite を使うため、レプリカは 1 のままにしてください。

```bash
kubectl create namespace kekkai
kubectl -n kekkai create secret generic kekkai-keys \
  --from-literal=KEKKAI_EVALUATOR_KEYS="$(openssl rand -hex 32)" \
  --from-literal=KEKKAI_APPROVER_KEYS="$(openssl rand -hex 32)" \
  --from-literal=KEKKAI_ADMIN_KEYS="$(openssl rand -hex 32)"

helm install kekkai deploy/helm/kekkai --namespace kekkai \
  --set auth.existingSecret=kekkai-keys
```

詳細（values、更新、制約）はチャートの [README](../deploy/helm/kekkai/README.md) を参照してください。

## 4. オフラインで導入する（閉域網）

1. **イメージを作る。** インターネットに接続できる端末でリポジトリを取得し、`docker compose build` を実行します。
2. **イメージを取り出す。** `docker save kekkai-ai:local -o kekkai-ai.tar` でアーカイブにまとめます。
3. **対象環境に配置する。** アーカイブを `docker load -i kekkai-ai.tar` で読み込みます。
4. **起動する。** 第3節と同じ手順で `docker compose up -d` を実行します（イメージがすでにあるのでビルドは行われません）。

モデルは使わないため、モデルファイルの用意は不要です。意味判定アドオンも導入する場合だけ、アドオンのイメージとモデルファイルを別に用意します（「11. 意味判定アドオン」）。

## 5. 環境変数

`docker compose` に渡す変数です。

| 変数 | 必須 | 既定 | 説明 |
| --- | --- | --- | --- |
| `KEKKAI_API_KEY` | 必須 | なし | 審査用APIキー。未設定の場合は起動しません |
| `KEKKAI_APPROVER_KEY` | 任意 | なし | 承認用APIキー。未設定の場合、承認APIは誰も利用できません |
| `KEKKAI_ADMIN_KEYS` | 任意 | なし | 管理者APIキー（キーの発行・失効に使う）。カンマ区切りで複数指定できます。未設定のときはキー管理APIが無効（常に403） |
| `SLACK_WEBHOOK_URL` | 任意 | なし | SlackのIncoming WebhookのURL。ポリシーで Slack通知を選んだ場合に使います（「9. 運用」の「Slack通知の設定と確認」） |
| `KEKKAI_SLACK_PROXY_URL` | 任意 | なし | Slack通知をプロキシ経由で送るときのプロキシのURL（例: `http://proxy.example.com:3128`）。外部への接続がプロキシ経由に限られる環境で設定します。未設定なら直接接続します |
| `KEKKAI_CALLBACK_URL` | 任意 | なし | 承認結果のコールバック（署名つき Webhook）の送信先。`https` のURL。未設定ならコールバックしません（「9. 運用」の「承認結果のコールバック」） |
| `KEKKAI_CALLBACK_TOKEN` | 任意 | なし | コールバックの署名の鍵（HMAC-SHA256）。ランダムな値（`openssl rand -hex 32`）を推奨。URL を設定したときは必ず設定してください |
| `KEKKAI_APPROVER_LABELS` | 任意 | なし | 承認用キーのラベル（カンマ区切り。`KEKKAI_APPROVER_KEY` と同じ順）。監査ログとコールバックに載ります |
| `KEKKAI_SLACK_SIGNING_KEY` | 任意 | なし | Slackアプリの Signing Secret。設定すると、Slack通知に承認・却下のボタンを載せ、押下を `/v1/slack/interactions` で受け付けます（「9. 運用」の「Slackの承認ボタン」） |
| `KEKKAI_SLACK_APPROVER_IDS` | 任意 | なし | 承認ボタンを押してよい Slack ユーザーID（カンマ区切り）。未設定のときは、通知が流れたチャンネルのメンバーなら誰でも承認できます（起動時に警告を出します） |
| `KEKKAI_BIND` | 任意 | `127.0.0.1` | 本体のポートを公開するアドレス。リバースプロキシを経由しないで別のホストから受け付ける場合は `0.0.0.0` にします |
| `KEKKAI_PORT` | 任意 | `8080` | ホスト側のポート番号 |
| `KEKKAI_OIDC_ISSUER` | 任意 | なし | 管理画面の SSO（OIDC）の issuer の URL。設定すると、管理画面から OIDC でサインインできます（API キーと併存）。未設定なら SSO は無効です。[6d](api.md#6d-ssoopenid-connectでのサインインとロール) |
| `KEKKAI_OIDC_CLIENT_ID` | 任意 | なし | OAuth クライアント ID（issuer を設定したときに必須） |
| `KEKKAI_OIDC_CLIENT_SECRET` | 任意 | なし | クライアントシークレット。Google など要求する IdP で設定します。`KEKKAI_OIDC_CLIENT_SECRET_FILE`（ファイルから読む）とは、どちらか一方だけ |
| `KEKKAI_OIDC_SCOPES` | 任意 | `openid,profile,email` | 認可リクエストの scope（`openid` は必須） |
| `KEKKAI_OIDC_ROLES_CLAIM` | 任意 | `groups` | ロールの値を持つクレーム（`realm_access.roles` のようなネストも可） |
| `KEKKAI_OIDC_ADMIN_ROLES` / `KEKKAI_OIDC_APPROVER_ROLES` / `KEKKAI_OIDC_VIEWER_ROLES` | 任意 | なし | ロールに対応するクレームの値（カンマ区切り・完全一致）。少なくとも1つに値を設定します |

`kekkai` コンテナが直接読み込む変数は次のとおりです。Composeを使わずに動かす場合に使います。

| 変数 | 既定 | 説明 |
| --- | --- | --- |
| `KEKKAI_EVALUATOR_KEYS` | なし | 審査用APIキー。カンマ区切りで複数指定できます |
| `KEKKAI_APPROVER_KEYS` | なし | 承認用APIキー。カンマ区切りで複数指定できます |
| `KEKKAI_ADMIN_KEYS` | なし | 管理者APIキー（キーの発行・失効に使う）。カンマ区切りで複数指定できます。**未設定のときはキー管理APIが無効**（常に403）。発行したキーは管理画面の「キー管理」タブからも扱えます |
| `KEKKAI_LISTEN_ADDR` | `:8080` | 待受アドレス |
| `KEKKAI_POLICY_PATH` | `/app/guard_policy.yaml` | ポリシーファイルのパス |
| `KEKKAI_DB_PATH` | `/data/kekkai.db` | SQLiteファイルのパス |
| `KEKKAI_RATE_LIMIT_RPS` | `50` | APIキーごとのレート制限（毎秒のリクエスト数） |
| `KEKKAI_RETENTION_DAYS` | `90` | 監査ログと承認レコードの保持日数 |
| `SLACK_WEBHOOK_URL` | なし | SlackのIncoming WebhookのURL（ポリシーの `review.notify.webhook_url` が参照する） |
| `KEKKAI_SLACK_PROXY_URL` | なし | Slack通知が使うプロキシのURL（`http` か `https`）。認証情報を含められます。汎用の `HTTPS_PROXY` などは読み込みません |
| `KEKKAI_OTLP_ENDPOINT` | なし（無効） | OpenTelemetry への書き出しの基点のURL（OTLP/HTTP。例: `http://otelcol:4318`）。設定したときだけ、スパンとメトリクスを書き出します（Slack通知と同じ位置づけ。設定しなければ外部とは通信しません）。詳細は「[可観測性](observability.md)」 |
| `KEKKAI_OTLP_HEADERS` | なし | 書き出しのリクエストに載せるヘッダ（`key=value` をカンマで並べる。例: `Authorization=Bearer xxx`）。監視基盤の認証に使います。値はログに出ません |
| `KEKKAI_OTLP_TLS_SKIP_VERIFY` | なし | `https` の書き先のサーバー証明書の検証を省く（`1` / `true` / `yes`）。自己署名のオンプレ収集器向け |
| `KEKKAI_OTLP_METRICS_INTERVAL_MS` | `60000` | メトリクスの書き出しの間隔（ミリ秒。1000〜3600000） |
| `KEKKAI_AUDIT_EXPORT` | なし（書き出さない） | 監査イベントの外部への書き出し。`otlp` を指定すると、監査イベントを OTLP のログとして書き出します（`KEKKAI_OTLP_ENDPOINT` が必須）。監査ログと同じ内容で、審査対象の原文は含まれません。失敗した分は再送しません。詳細は「[可観測性](observability.md)」 |
| `KEKKAI_AUDIT_EXPORT_INTERVAL_MS` | `5000` | 監査イベントの書き出しを確認する間隔（ミリ秒。1000〜600000） |

APIキーは環境変数かシークレット管理サービスから渡してください。設定ファイルやイメージには含めないでください。

OpenTelemetry の書き出し（`KEKKAI_OTLP_ENDPOINT`）を有効にしたときは、サンプリングやタイムアウトの調整に OpenTelemetry 標準の環境変数（`OTEL_TRACES_SAMPLER` など）も使えます。汎用のプロキシの環境変数（`HTTP_PROXY`・`HTTPS_PROXY`）は読み込みません。詳しくは「[可観測性](observability.md)」を見てください。

## 6. ボリューム

| パス | 種類 | 内容 | 備考 |
| --- | --- | --- | --- |
| `data` | 名前付きボリューム | SQLite（監査ログ、承認レコード） | バックアップの対象。`kekkai` コンテナの `/data` に接続します |
| `models/` | リポジトリ内のディレクトリ | 意味判定アドオンの判定モデル（GGUF） | アドオンを使う場合だけ |
| `llm-key` | 名前付きボリューム | 推論サーバーのAPIキー | アドオンが生成します。アドオンを使わないときは空です |

SQLiteファイルはホストのディレクトリではなく名前付きボリュームに置きます。コンテナは root 以外のユーザーで動くため、ホストのディレクトリをそのまま接続すると書き込めないことがあります。ホストのディレクトリや外部ストレージのボリュームを `/data` に接続して使うこともできます（`docker-compose.yml` のコメントに例があります）。ネットワークファイルシステム（NFS など）上での同時書き込みは SQLite に向かないため、共有ディスクに置くときは単一インスタンスからの書き込みに限ってください。

**外部のDBサーバー（Postgres、MySQL など）には対応していません。** SQLite を内蔵しているため、DBサーバーなしで動きます。データの保管場所を変えたいときは、上のとおりボリュームやホストのディレクトリで `/data` の置き場所を変えてください。

## 7. ネットワーク

- **公開するポートは `8080`（Kekkai-AI 本体）だけです。** 既定ではホストの `127.0.0.1` だけに公開します。意味判定アドオンのコンテナは、Composeの内部ネットワーク内でのみ通信します。
- **本体から外部への通信は、Slack通知だけです。** ポリシーの通知設定で `slack` を選んだ場合だけ、HTTPSで送信します。意味判定アドオンは、初回起動時だけモデルの取得先と通信します（`model-init` が行い、推論サーバー自体は外部に接続できません）。
- **受信は内部ネットワークからだけにしてください。** インターネットに直接公開せず、内部ネットワークかリバースプロキシの背後に置きます。
- **TLSはリバースプロキシで終端してください。** 本体はHTTPのみを提供します。

## 8. 起動時の動作

1. ポリシーファイルを読み込んで検証します。誤りがある場合は起動を中止します。
2. データベースのマイグレーションを行います。
3. 意味判定アドオンをポリシーが使っている場合は、その準備が整うのを待ちます。
4. 準備が整うと `GET /readyz` が `200` を返します。

Composeのヘルスチェックは、`kekkai` には `/readyz` と同じ確認（`kekkai probe readyz`）を使います。`/readyz` は、ポリシーが使っている推論サーバーの `/health` が通るまで `503` を返します。この間も審査リクエストは受け付けますが、意味判定は失敗として扱われ、ポリシーの `engine.fallback_decision` が適用されます。

起動ログを確認するには、次を実行します。

```bash
docker compose logs -f kekkai
```

## 9. 運用

### 管理画面

サーバー本体に軽量なWeb管理画面が内蔵されています。ブラウザで `http://<Kekkai-AIのホスト>:8080/admin/` を開いてください（別のコンテナや設定は不要です。Compose でも同じ URL で表示できます）。

- **サインイン。** 審査用キー（`KEKKAI_API_KEY`）または承認用キー（`KEKKAI_APPROVER_KEY`）を入力します。承認用キーのときは、承認・却下の記録に使う承認者名も入力します。**SSO（OIDC）を設定している場合は「SSO でサインイン」**も選べます（承認者名はアカウントの表示名を使います）。
- **できること。** ダッシュボード（審査件数・判定の内訳・処理時間・承認待ち件数・通知と監査の健全性）、承認待ちの一覧と詳細（絞り込みとページングつき）、承認と却下（承認用キー）、取り消し（審査用キー）、履歴、判定一覧（ALLOW／BLOCK／承認待ちを判定種別で絞り込み、該当ルールなどの詳細を表示）、監査ログ（新しいものから順に表示）。
- **キーの取り扱い。** キーはブラウザのタブのあいだだけ保持されます（タブを閉じると消えます）。サーバー側に保存されません。共有のPCでは、離席前に「サインアウト」してください。
- **時刻の表示。** 画面に表示する時刻（監査ログの時刻、承認待ちの作成時刻と期限、履歴の確定時刻）は、日本時間（JST）に変換して表示します。API の応答自体は UTC の RFC3339 のままで、監査ログの「内容」列に載る原文もそのままです。
- **公開範囲。** 画面は API と同じポートで配られます。インターネットに公開せず、内部ネットワークやリバースプロキシの認証の後ろに置いてください（[セキュリティ](security.md) の「導入側で守ること」）。
- **実装。** 画面は React + Tailwind（Shineos の社内デザインテンプレート準拠）で作り、ビルド成果物を本体のバイナリに同梱しています（`go:embed`）。別のコンテナや設定は不要です。ソースは `web/admin/`、同梱済みの成果物は `internal/admin/static/` にあります。画面を修正するときは `cd web/admin && npm install && npm run build && sh sync-dist.sh` のあとに Go を再ビルドしてください（Docker イメージのビルドでは、`web/admin/dist` を自動で同梱します）。

### Slack通知の設定と確認

承認待ちができたときに Slack に通知するには、次の設定をします。

1. **Webhook を作る。** Slack のアプリの管理画面（<https://api.slack.com/apps>）でアプリを作るか選び、「Incoming Webhooks」をオンにして、通知先のチャンネルを指定して Webhook URL を作ります。
2. **環境変数に渡す。** `SLACK_WEBHOOK_URL` に Webhook URL を設定します。URL はポリシーファイルに書かず、シークレット管理サービスか、リポジトリにコミットしない `.env` ファイルで渡してください。外部への接続がプロキシ経由に限られる環境では、`KEKKAI_SLACK_PROXY_URL` にもプロキシのURL（例: `http://proxy.example.com:3128`）を設定します。認証が必要なプロキシでは `http://ユーザー名:パスワード@ホスト:ポート` の形で指定できます（この値にも認証情報が含まれるため、同じ扱いにしてください）。
3. **ポリシーで通知を選ぶ。** `review.notify.provider` を `slack` にし、`review.notify.webhook_url` を `"${SLACK_WEBHOOK_URL}"` にします（同梱のポリシーは最初からこの設定です）。
4. **起動して見本を送る。** 起動ログに `"slack_notify":true` と出ることを確認し、次のコマンドで見本の通知を1通送ります。

```bash
docker compose exec kekkai /kekkai notify test      # 見本の通知を1通、設定したチャンネルに送る
docker compose exec kekkai /kekkai notify preview   # 送らずに、見本の JSON だけを標準出力に出す
```

見本には「実際の承認待ちではありません」と書かれます。`preview` の出力は、Slack の Block Kit Builder（<https://app.slack.com/block-kit-builder>、Message payload モード）に貼り付けると見た目を確認できます。どちらのコマンドもポリシーを読み込むので、文面の誤りはここで分かります。Compose を使わずにバイナリを直接実行するときは、`kekkai notify test --policy <ポリシーファイルのパス>` のようにポリシーを指定します（環境変数 `KEKKAI_POLICY_PATH` を設定していれば省略できます）。

通知の文面（見出し、項目、本文、注記）はポリシーの `review.notify` で変更できます。書き方と変数の一覧は [ポリシー設定](policy-configuration.md) の第8節です。文面を変えたら `notify preview` で確かめてから再起動してください。

導入後は、承認待ちになる審査（社外宛てのメールなど）を1件送り、1〜3秒以内に通知が届くことを確認してください。

#### 通知が届かないとき

`docker compose logs kekkai` で、`Slack通知を送れませんでした` のログを探します。ログの `reason`（失敗の種類）と `hint`（対処の案内）で原因を絞れます。

| `reason` | 意味 | 対処 |
| --- | --- | --- |
| `slack_no_service` | Webhook が無効か、無効化されている | Slack の「Incoming Webhooks」の設定で、Webhook が有効かを確認する |
| `slack_invalid_payload`、`slack_invalid_blocks` など | 文面が Slack の形式に合わない | `kekkai notify preview` で確認し、`review.notify` の文面を直す |
| `http_429` | Slack の送信回数の上限に達した | 同じ Webhook をほかのシステムと共用している場合は、送る量を減らす。Kekkai-AI は送信の間隔を2秒以上空けます |
| `timeout`、`network`、`dns` | `hooks.slack.com` に接続できない | コンテナから `hooks.slack.com` への HTTPS の**直接接続**が許されているかを確認する。プロキシ経由でしか接続できない環境では `KEKKAI_SLACK_PROXY_URL` を設定する（汎用の環境変数 `HTTPS_PROXY` などは読み込みません） |
| `proxy` | プロキシに接続できないか、プロキシが接続を拒んだ | `KEKKAI_SLACK_PROXY_URL` のホストとポート、プロキシの認証設定、プロキシが `hooks.slack.com` への `CONNECT` を許しているかを確認する |
| `unsafe_destination` | Webhook URL が送信してよい形ではない | `SLACK_WEBHOOK_URL` の値が `https://hooks.slack.com/...` になっているかを確認する |

起動ログに `review.notify.webhook_url が参照する環境変数 SLACK_WEBHOOK_URL が未設定のため、Slack通知は行いません` と出ている場合は、コンテナに環境変数が渡っていません。

送信に失敗した通知は間隔を伸ばしながら最大5回再送し（合計約6分）、あきらめたときは監査ログに `notify.failed` を残します。あきらめた分の通知は手動では再送できません。承認待ちの内容は `GET /v1/reviews/{review_id}` で確認できます。失敗が続くときは `kekkai_notify_total{result="failed"}` が増え続けるため、監視の対象にしてください。

### ログ

`kekkai` は標準出力にJSON形式のログを出力します。リクエストID、判定、適用ルール、レイテンシ、エラーを記録します。審査対象の原文や、検出した個人情報の原文は出力しません。

### メトリクス

`GET /metrics` でPrometheus形式のメトリクスを取得できます（審査用キーが必要です）。

| メトリクス | 内容 |
| --- | --- |
| `kekkai_evaluate_requests_total{decision}` | 判定別の審査件数 |
| `kekkai_evaluate_duration_seconds` | 審査の処理時間（ヒストグラム） |
| `kekkai_reviews_pending` | 承認待ちの件数。承認待ちができたとき、承認・却下されたとき、そして1分ごとに更新されます |
| `kekkai_notify_total{result}` | Slack通知の送信結果（`sent`、`failed`）。失敗の原因はログの `reason` を見る |
| `kekkai_llm_requests_total{role, result}` | 意味判定の結果（`success`、`timeout`、`error`、`busy`、`parse_error`）。意味判定アドオンを使う場合だけ |

### 監視のポイント

- **審査の処理時間（p99）。** 目標（1ms未満）を超えている場合は、ポリシーのルールの数や同時リクエスト数を見直してください。
- **承認待ちの件数。** 増え続けている場合は、ポリシーが厳しすぎるか、承認者が不足しています。
- **`/readyz`。** `503` が続く場合は、意味判定アドオンを使っているときはその推論サーバーを確認してください。
- **意味判定の失敗率（アドオンを使う場合）。** タイムアウトやエラーが増えると、その分だけ承認待ちが増えます。`kekkai_llm_requests_total` のうち失敗の割合が高くなったら、推論サーバーの負荷とタイムアウト設定を見直してください。

### Prometheus / OpenTelemetry

`/metrics` で公開しているメトリクスは Prometheus 形式です。Prometheus の scrape_configs に追加するだけで収集できます。

```yaml
# prometheus.yml
scrape_configs:
  - job_name: "kekkai"
    metrics_path: /metrics
    authorization:
      type: Bearer
      credentials: <審査用キー>
    static_configs:
      - targets: ["kekkai:8080"]
```

実運用では credentials に直接キーを書かず、`credentials_file` でファイルから読ませるのが安全です。

OpenTelemetry へは、OpenTelemetry Collector の `prometheus` レシーバーで同じ `/metrics` をスクレイプして OTLP で送る構成で接続できます（Kekkai-AI 側の追加設定は不要）。

OTLP の直接出力やトレース対応は、次のマイナーバージョンで対応を予定しています。

### バックアップ

`data` ボリュームのSQLiteファイルが保存対象です。コンテナを停止してから、次のように取り出します。

```bash
docker compose stop kekkai
docker run --rm -v kekkai-ai_data:/data -v "$PWD:/out" alpine tar czf /out/kekkai-data.tgz -C /data .
docker compose start kekkai
```

`kekkai-ai_data` は「プロジェクト名_ボリューム名」です。プロジェクト名は、既定ではリポジトリのディレクトリ名です。

### 監査ログの検証

監査ログはハッシュチェーンでつながれています。記録が後から書き換えられていないかは、次のコマンドで確認します。

```bash
docker compose exec kekkai /kekkai audit verify
```

整合していれば `OK: 監査ログ N 件のハッシュチェーンを確認しました` と表示されます。壊れていれば、壊れている位置の番号を表示し、終了コード `1` で終わります。

### アップデート

イメージを差し替えて再起動します。データベースのマイグレーションは起動時に自動で行われます。ポリシーの書式に非互換の変更がある場合は起動が失敗するので、ログの指示に従ってポリシーを修正してください。アップデート前に `data/` をバックアップしてください。

### APIキーの交換

審査用キーと承認用キーは、それぞれカンマ区切りで複数指定できます。新しいキーを追加して再起動し、呼び出し元の切り替えが終わってから古いキーを削除すると、停止せずに交換できます。

### 承認結果のコールバック

`KEKKAI_CALLBACK_URL` を設定すると、承認・却下・取り消しが確定したときに、その結果を呼び出し元に POST で通知します（署名つき Webhook）。呼び出し元は、承認を待つために照会 API を繰り返し呼ぶ（ポーリング）必要がなくなります。

- **送るもの。** イベントの種類（`review.approved` / `review.rejected` / `review.cancelled`）、承認ID、状態、申告された承認者名、承認に使われたキーの指紋とラベル、確定時刻、`request_hash`、`evaluation_id`、ポリシーの版、`severity_hint`。審査対象の原文は含みません。
- **署名。** ヘッダー `X-Kekkai-Signature` に `t=<unix時刻>,v1=<HMAC-SHA256(KEKKAI_CALLBACK_TOKEN, "<unix時刻>.<本文>")>` の形で付けます。呼び出し元は、同じ鍵で同じ計算をして一致すること（と、時刻が最近であること）を確かめてから使ってください。鍵は `KEKKAI_CALLBACK_TOKEN` にランダムな値（`openssl rand -hex 32`）を設定します。
- **ベストエフォート。** 送信に失敗したときは間隔を伸ばして最大 3 回再送し、それでも届かなければ諦めてログに残します（再起動後の再送はしません）。確実性が必要な処理は、コールバックを受けたあとでも `GET /v1/reviews/{review_id}` で状態を確認してから実行してください。
- **送信先の制限。** `https` のURLに限ります。接続先は公開されたアドレスに限り、環回・プライベート・リンクローカルのアドレスには送りません。リダイレクトは追いません。

### Slackの承認ボタン

`KEKKAI_SLACK_SIGNING_KEY`（Slackアプリの Signing Secret）を設定すると、承認待ちの通知に「承認」「却下」のボタンが載り、Slackから直接承認・却下できます。

1. **Slackアプリの設定。** 通知に使うアプリ（Incoming Webhook と同じアプリでよい）の「Interactivity & Shortcuts」をオンにし、Request URL に `https://<Kekkai-AIのホスト>/v1/slack/interactions` を登録します。Kekkai-AI はこのパスで、`https` で受ける必要があります（リバースプロキシ経由でも構いません）。
2. **Signing Secret の設定。** アプリの「Basic Information」にある Signing Secret を `KEKKAI_SLACK_SIGNING_KEY` に設定します。値そのものは環境変数からだけ読み込み、ログや設定ファイルには書きません。
3. **押せる人を限定する。** `KEKKAI_SLACK_APPROVER_IDS` に、承認してよい人の SlackユーザーID（プロフィールで「メンバーIDをコピー」できる。`U` で始まる値）をカンマ区切りで設定します。未設定のときは、チャンネルのメンバーなら誰でも承認できます（起動時に警告が出ます）。
4. **動作の確認。** 承認待ちを作ると通知にボタンが載ります。ボタンを押すと、元の通知が「承認しました（承認者: <ユーザー名>）」のような文に置きわわり、`GET /v1/reviews/{review_id}` で `approved` になっていることを確認できます。

- 押下の検証は Slackの署名（`X-Slack-Signature`）で行い、署名が一致しない・時刻が5分より古い押下は拒みます。押下は冪等で、同じボタンを何度押しても状態は変わりません。
- ボタンを押せる通知は、`KEKKAI_SLACK_SIGNING_KEY` を設定したときだけ載ります。載せるときは、1通に載せる承認レコードを最大5件に抑えます（Slackのメッセージのブロック数の上限のため）。
- 承認の確実な経路は承認APIのままです。通知の注意書きのとおり、内容は照会 API で確認してから承認してください。

### データの削除

監査ログと承認レコードは、`KEKKAI_RETENTION_DAYS`（既定90日）を過ぎると自動的に削除されます。それより早く消す場合は、SQLiteファイルに対して運用者が削除を実行します。

## 10. 性能

### 決定的な検査（①構造検査・②パターン検出）

判定はCPU上の正規表現とコードで処理します。推論も外部との通信もないため、処理時間はリクエストの長さに比例します。同梱ポリシーでも、ツール呼び出しのみの審査（`llm_output.text` や `user_input` を含まないリクエスト）や、意味ルールを外したポリシーでは、この時間だけですみます。

| 項目 | 目標 |
| --- | --- |
| 審査の処理時間（p99） | 1ms 未満 |

### 意味判定アドオン

意味ルールが適用されるリクエストでは、アドオンの推論時間が加算されます。同梱ポリシーでは、`user_input` と `llm_output.text` の審査に脱獄対策の業務ルール（`jailbreak_prompt`）が含まれるため、チャットのような審査ではこの時間が加わります。

| 要素 | 影響 |
| --- | --- |
| GPUの有無 | CPUのみでも動作しますが、推論時間は長くなります |
| 文章の長さ | 長いほど推論の前処理に時間がかかります |
| 意味ルールの数 | 同じ文章に適用するルールを、スロットの数ずつ並列に判定します。目安として、判定時間 ≈（ルール数 ÷ スロット数 を切り上げた数）× 推論1回の時間。既定（スロット1つ、タイムアウト15000ミリ秒）の環境では、超過分はタイムアウトではなく順番待ちになります。同時に届く件数が多い環境では `KEKKAI_LLM_SLOTS` を増やしてください。それでも超えると超過分は毎回タイムアウト（承認待ち）になるため、`KEKKAI_LLM_SLOTS` や `KEKKAI_LLM_TIMEOUT_MS` を増やすか、`phase` や `scope` で適用する文章を絞ってください |
| 同時リクエスト数 | 推論サーバーの処理能力を超えると待ち時間が増え、タイムアウト（承認待ち）が増えます |

| 項目 | 目標 |
| --- | --- |
| ③を含むリクエスト（p99、GPU環境） | 数十ミリ秒 |

### 実測

Apple M1（8コア、8 GB）で llama.cpp を Metal で起動し、k6 で負荷をかけた結果です（2026-11-26）。レート制限は計測の間だけ大きくしています。

| 構成 | 同時リクエスト数 | p50 | p95 | p99 | 毎秒の処理件数 |
| --- | --- | --- | --- | --- | --- |
| 決定的な検査のみ（意味ルールなしのポリシー） | 10 | 0.5 ms | 2.7 ms | 4.6 ms | 約 7,700 |
| 既定の構成（モデルなし） | 50 | 2.4 ms | 14 ms | 24 ms | 約 7,900（上限） |
| 意味判定アドオン（Qwen2.5-1.5B、ルール1件） | 1 | 37 ms | 39 ms | 46 ms | 15 |
| 意味判定アドオン（Qwen2.5-1.5B、ルール1件） | 10 | 287 ms | 336 ms | 344 ms | 約 29（上限） |
| 意味判定アドオン（Qwen3-4B、ルール1件、タイムアウト1500ミリ秒） | 1 | 79 ms | 104 ms | 122 ms | 7 |
| 意味判定アドオン（Qwen3-4B、ルール1件、タイムアウト1500ミリ秒） | 10 | 725 ms | 837 ms | 868 ms | 約 12（上限） |

- 意味判定は、同時リクエスト数が増えると待ち時間の分だけ遅くなり、処理できる件数は推論サーバーの能力で頭打ちになります。スロット2つの場合、おおよそ「2 ÷ 推論1回の時間」です。
- タイムアウトを超えた要求はエラーにならず、承認待ち（フォールバック）になります。4B は推論1回に 0.08〜0.6 秒かかるため、同時に届く件数が多いと既定の 500 ミリ秒では承認待ちが増えます。`KEKKAI_LLM_TIMEOUT_MS` を 1000〜1500 にしてください。
- 同じ文章にルールを3つ適用すると、1.5B では 1 件あたり約 96 ミリ秒がかかり、同時4件以上でタイムアウトが増えました。4B では 1 件あたり約 280 ミリ秒かかり、同時2件を超えると 0.5 秒を超えます。同じ文章に適用するルールは少数にしてください。

### チューニングの目安

容量計画に使える目安です。数値は `docs/benchmarks.md` の実測に基づきます。

**環境変数の推奨値:**

| 環境変数 | 既定（本体） | composeの値 | 推奨 | ねらい |
| --- | --- | --- | --- | --- |
| `KEKKAI_LLM_TIMEOUT_MS` | 500 | 15000 | **1000〜1500** | 4B は推論1回に 0.08〜0.6 秒かかるため、既定の 500 では同時多発時に承認待ちが増えます。1回の推論時間の p99（実測で最大約 0.6 秒）より長くする |
| `KEKKAI_LLM_SLOTS` | 2（上限64） | 2 | ルール数と同時到着数に応じて 2〜8 | 1 スロット＝1 判定の同時実行。増やすと推論サーバーの KV キャッシュがスロット数分増えます |
| `KEKKAI_GUARD_LLM_SLOTS` | 1 | 1 | 1（変更不要） | 入力の安全性の判定専用。1文1判定のため並列の必要が薄い |

**メモリの目安:** モデル本体（4B Q4_K_M で約 2.7GB）に加えて、KV キャッシュがスロット数×コンテキスト長に比例して増えます。スロットを 1 増やすごとに ctx 2048 トークン分の領域が増えるため、メモリが許す範囲でスロットを増やし、`kekkai_llm_requests_total{result="busy"}` が増えたらメモリ上限に達していないか確認してください。

**スペックの目安:**

| 構成 | 目安スペック | 使うモデルと期待できる推論時間（1ルールあたり） |
| --- | --- | --- |
| CPU のみ | 8〜16 vCPU | 1.5B／0.6B を使う。4B を CPU で動かすと 1 件あたり約 2.9 秒（4 vCPU 実測）となり、承認待ちが増えます |
| GPU 1台 | L4 24GB 以上 | 4B。実測では p50 483ms／p95 746ms（Metal） |

**過負荷時の挙動:** スロット不足（busy）やタイムアウトはエラーにはならず、ポリシーの `engine.fallback_decision`（既定 `HUMAN_REVIEW`）に安全側へ倒れます。アドオンそのものが停止したときも同じ挙動です（試験済み: 接続不能なURLでも判定APIはHTTP 200で `HUMAN_REVIEW` を返し、監査には `engine.fallback` が記録されます）。呼び出し側の再送は `request_id` 付きで行ってください。監視には `kekkai_llm_requests_total{result="timeout"}`・`result="busy"`・`result="error"` を使います（`error` はアドオンに到達できないとき）。これらが増えたら、スロット・タイムアウトの増加、または `phase`／`scope` で適用文を絞るか、同じ文章に適用するルールを減らすのが対処の順序です。

### 同時接続について

- 呼び出し側はHTTPの接続を使い回してください（Keep-Alive）。要求のたびに新しい接続を開くと、要求がまとまって届いたときにOSの待ち受けの上限に当たり、接続を切り捨てられることがあります。この上限は、Linuxのコンテナでは既定で4096接続、macOSでネイティブに動かすときは既定で128接続（`kern.ipc.somaxconn`）です。
- 実測では、macOSでネイティブに動かしたときは、接続を毎回新しく開ける送り方で500本までは全件成功し、600本から切り捨てが発生しました。Linuxのコンテナでは8000本まで切り捨てはありませんでした（待ち受けの上限に達するより前に、受け付けた接続の処理が追いつかなくなります）。
- 接続や要求に失敗したときは、`request_id` を付けて再送してください。同じ内容の再送は同じ応答になり、承認レコードは二重に作られません。

## 11. 意味判定アドオン

文章の意味をローカルLLMに判定させる機能です。外部のLLMは使わず、自社環境の中の推論サーバーで判定します。

業務ルールの判定（`rules.semantic.custom_rules`）と入力の安全性の判定（`rules.semantic.input_safety`）は、**アドオン（プロファイル `semantic`）を起動したときに使えます**（`model-init`、`llm`、`llm-guard` はプロファイル `semantic` のときだけ起動します。ファイルのコメントに手順があります）。

入力の安全性の判定（`rules.semantic.input_safety`）は、同じ `semantic` プロファイルで動きます（ポリシーの `input_safety.enabled: true` をコメントから外すだけです）。

### 構成

次のコンテナが起動します（すべてプロファイル `semantic` のとき。コアのみの `docker compose up -d` では起動しません）。

| コンテナ | 役割 | ホストへの公開 |
| --- | --- | --- |
| `model-init` | 初回起動時に判定モデルをダウンロードし、SHA-256を検証する。推論サーバーと本体で共有するAPIキーも生成する。モデルがすでにある場合は検証だけを行う（一致しなければ削除してダウンロードし直す）。終わったら停止する | なし |
| `llm` | llama.cppサーバー。業務ルールの意味判定のための推論を実行する | なし |
| `llm-guard` | llama.cppサーバー。入力の安全性の判定のための推論を実行する | なし |

推論サーバーは内部ネットワークだけに接続し、外部への通信はできません。

docker compose を使う構成（Linux／Windows サーバー、Apple Silicon の VM 内）:

```mermaid
flowchart LR
    App["AIアプリ／エージェント"] -->|"POST /v1/evaluate"| K["kekkai エンジン（Go）<br>管理画面・SQLite・監査ログ"]
    K -->|"意味判定<br>（内部ネットワークのみ）"| L["llama-server<br>（CPU または CUDA GPU）"]
    K -->|"承認通知（任意）"| S["Slack"]
```

### 必要環境（アドオンの分）

| 項目 | 目安 | 備考 |
| --- | --- | --- |
| CPU | 4 vCPU 以上 | 8 vCPU 以上を推奨 |
| メモリ | 4 GB 以上 | 8 GB 以上を推奨 |
| ディスク | 4 GB 以上 | 推論サーバーのイメージ（約1.2 GB）、判定モデル（約2.7 GB。業務ルールの判定と入力の安全性の判定で同じファイルを共用するため、追加のダウンロードはありません） |
| GPU | 不要 | NVIDIA GPU（Linux）を使うと意味判定が高速になる |

macOSのDockerコンテナからはGPU（Metal）を利用できず、推論はCPUだけで行われます。macOSでの起動は開発・検証用と考えてください。

### 使い方

業務ルールの判定は、ポリシーの `rules.semantic.custom_rules` にルールを書いて使います（同梱ポリシーの `jailbreak_prompt` の例をコメントから外す形でも可）。ルールを変えたら Kekkai-AI を再起動します。書き方は [ポリシー設定](policy-configuration.md) の「rules.semantic」を参照してください。

ポリシーが意味ルールを有効にしているのに推論サーバーに接続できないときは、Kekkai-AI は起動しません（ログに直し方を出します）。

入力の安全性の判定（`input_safety`）も使うときは、ポリシーの `input_safety` を有効にしてください。判定モデルは業務ルールの判定と同じファイルを共用します（既定）。別のモデルに差し替えるときは、次の手順で行います。

1. **判定モデルを用意する。** 「モデルファイル」の手順でGGUFファイルを用意し、SHA-256を記録します。
2. **アドオンを起動する。** `KEKKAI_GUARD_MODEL_URL` と `KEKKAI_GUARD_MODEL_SHA256` を設定して、`docker compose --profile semantic up -d` を実行します。

### 環境変数（アドオンの分）

`docker compose` に渡す変数です。

| 変数 | 必須 | 既定 | 説明 |
| --- | --- | --- | --- |
| `KEKKAI_MODEL_URL` | 任意 | Qwen3Guard-Gen-4B の取得元 | 業務ルールの意味判定に使うモデルの取得元 |
| `KEKKAI_MODEL_SHA256` | 任意 | 同上のSHA-256 | 業務ルールの意味判定に使うモデルのSHA-256 |
| `KEKKAI_MODEL_FILE` | 任意 | `Qwen3Guard-Gen-4B.Q4_K_M.gguf` | 業務ルールの意味判定に使うモデルのファイル名（`models/` に置いたもの） |
| `KEKKAI_GUARD_MODEL_URL` | 任意 | Qwen3Guard-Gen-4B の取得元 | 入力の安全性の判定に使うモデルの取得元（業務ルールの判定と同じファイルを使うため、ダウンロードは 1 回だけ行われます） |
| `KEKKAI_GUARD_MODEL_SHA256` | 任意 | 同上のSHA-256 | 入力の安全性の判定に使うモデルのSHA-256 |
| `KEKKAI_LLM_TIMEOUT_MS` | 任意 | `15000` | 意味判定のタイムアウト（ミリ秒）。タイムアウトは時間の上限で、速い環境では短くても判定は間に合います（GPU では 5000 に下げられます） |
| `KEKKAI_LLM_CHAT_STYLE` | 任意 | `guard-bin` | 業務ルールの判定モデルのチャット形式。既定の Qwen3Guard-Gen-4B は `guard-bin`。Qwen2.5 系のモデルは `qwen2.5`、Qwen3 系の汎用モデルは `qwen3`、Guard 系の3値は `guard` にします（一致しないと判定がすべて承認待ちになります） |
| `KEKKAI_LLM_SECOND_PASS` | 任意 | なし（無効） | 意味判定の2段階判定。`1`、`true`、`yes` で有効。確信度がしきい値（`KEKKAI_LLM_SECOND_PASS_MIN_CONF`、既定 0.75）未満のとき、根拠の一文を生成してから Safety ラベルの確率で再判定します（検証記録の第43節）。判定が1回余分に走るため、CPU のみの環境ではレイテンシが2〜4秒増えます |
| `KEKKAI_LLM_SECOND_PASS_MIN_CONF` | 任意 | `0.75` | 2段階判定を起こす確信度のしきい値（0より大きく1未満） |
| `KEKKAI_LLM_SLOTS` | 任意 | `1` | 業務ルールの判定の推論サーバーが同時に処理する件数（llama.cpp の `--parallel`）。メモリが許すなら増やせます |
| `KEKKAI_LLM_CTX_SIZE` | 任意 | `2048` | 業務ルールの判定の推論サーバーのコンテキスト長。スロット数で等分されます（業務ルールのプロンプトは最大でも数百トークン） |

`kekkai` コンテナが直接読み込む変数は次のとおりです。Composeを使わずに動かす場合に使います。Composeのプロファイルでは、`KEKKAI_LLM_URL`、`KEKKAI_GUARD_LLM_URL`、`KEKKAI_LLM_KEY_FILE` を設定済みです。

| 変数 | 既定 | 説明 |
| --- | --- | --- |
| `KEKKAI_LLM_URL` | なし | 業務ルールの意味判定を行う llama.cpp サーバーのURL（Composeでは `http://llm:8080`） |
| `KEKKAI_GUARD_LLM_URL` | なし | 入力の安全性の判定を行う llama.cpp サーバーのURL（Composeでは `http://llm-guard:8080`） |
| `KEKKAI_LLM_KEY` | なし | 推論サーバーのAPIキー |
| `KEKKAI_LLM_KEY_FILE` | なし | 推論サーバーのAPIキーが書かれたファイルのパス。`KEKKAI_LLM_KEY` が未設定のときに使う（Composeでは `model-init` が共有ボリュームに生成したファイル） |
| `KEKKAI_LLM_TIMEOUT_MS` | `15000` | 意味判定のタイムアウト（ミリ秒） |
| `KEKKAI_LLM_CHAT_STYLE` | `guard-bin` | 業務ルールの判定モデルのチャット形式（`qwen2.5`・`qwen3`・`guard`・`guard-bin`） |
| `KEKKAI_LLM_SLOTS` | `2` | 業務ルールの判定の推論サーバーの同時処理数（`--parallel` と同じ数にする） |
| `KEKKAI_GUARD_LLM_SLOTS` | `1` | 入力の安全性の判定の推論サーバーの同時処理数 |

アドオンを使わないポリシーのときは、推論サーバーが停止していても `/readyz` は `200` を返します。

意味判定がタイムアウトやエラーで完了せず承認待ちになった項目は、応答を返したあとに、タイムアウトを5秒に緩めてもう一度だけ判定します。結果は承認レコードに追記されます（[API仕様書](api.md) の `severity_hint`）。このやり直しは通常の意味判定とスロットを共有し、全体で同時1件です。リアルタイムの意味判定がスロット数の上限まで動いているときは行われません。`KEKKAI_LLM_SLOTS` を `1` にすると、やり直しの間（推論1回分）はその役割の意味判定がフォールバックになるため、業務ルールの判定には既定の `2` を推奨します。

### オフラインで導入する（アドオンの分）

閉域網では Hugging Face からモデルをダウンロードできません。インターネットに接続できる端末でファイルを用意します。

1. **イメージを取り出す。** `docker compose build` を実行してから、`kekkai-ai:local` と推論サーバーのイメージを第4節と同じ手順で `docker save` と `docker load` で運びます。推論サーバーのイメージは、`docker-compose.yml` にダイジェスト付きで記載された `ghcr.io/ggml-org/llama.cpp` です。
2. **モデルを取得する。** 判定モデルのGGUFファイルを取得し、`shasum -a 256` でSHA-256を確認して記録します。取得元とSHA-256は「モデルファイル」を参照してください。
3. **モデルを配置する。** モデルファイルをリポジトリの `models/` ディレクトリに置きます。
4. **起動する。** `KEKKAI_GUARD_MODEL_SHA256` に入力の安全性の判定モデルのSHA-256を設定して、`docker compose --profile semantic up -d` を実行します。`models/` にモデルがすでにある場合、`model-init` はダウンロードを行わず、SHA-256の検証だけを行います。SHA-256が一致しないファイルは削除してダウンロードし直すため、閉域網では `KEKKAI_MODEL_SHA256`（入力の安全性の判定モデルも使うなら `KEKKAI_GUARD_MODEL_SHA256` も）を、置いたファイルの値と一致させてください。

### モデルファイル

| 用途 | モデル | ファイル名 | サイズ |
| --- | --- | --- | --- |
| 業務ルールの判定＋脱獄対策（既定） | Qwen3Guard-Gen-4B（Q4_K_M） | `Qwen3Guard-Gen-4B.Q4_K_M.gguf` | 約2.7 GB |
| 入力の安全性の判定（プロファイル `semantic`） | 同じ Qwen3Guard-Gen-4B を共用 | 同じファイル | 追加ダウンロードなし |
| 別のモデルに変えるとき | `KEKKAI_MODEL_URL` と `KEKKAI_MODEL_SHA256` で差し替え | `KEKKAI_MODEL_FILE` | ― |

### 判定モデルの選び方

既定の判定モデルは安全判定の特化モデル Qwen3Guard-Gen-4B です。業務ルールの判定を、guard-bin 形式（Safe／Unsafe の2値）＋例文つきプロンプト＋2段階判定で行います。手書きの業務文 182 件（該当 75、非該当 94、判断が分かれる 13。ルール6種）を、実際の構成と同じ規則（確信度のしきい値 0.60）で数えた結果とレイテンシは次のとおりです（2026-11-29、Apple M1 の GPU。詳細は検証記録の第39〜43節）。

| 構成 | 正解 | 見逃し | 誤検出 | 承認待ち | 推論 1 回（p50） |
| --- | --- | --- | --- | --- | --- |
| **Qwen3Guard-Gen-4B（現行の標準構成）** | **159** | **2** | 12 | **9** | 487 ms |
| 同構成・CPU のみ（colima VM 4 vCPU） | 155 | 3 | 15 | 9 | 2865 ms |

参考（旧構成：汎用モデル＋数字3種で判定、しきい値 0.80 の頃の値）:

| 判定モデル | 自動で判定した件数 | 誤検出 | 見逃し | 承認待ち |
| --- | --- | --- | --- | --- |
| Qwen2.5-1.5B-Instruct | 114 | 14 | 2 | 68 |
| Qwen3-4B | 173 | 28 | 3 | 9 |
| Qwen3-8B | 177 | 20 | 2 | 5 |

汎用モデルの頃は自動で判定した件数の 1〜2 割が誤りでしたが、Qwen3Guard-Gen-4B＋現行の判定のしかたでは誤りが減っています。それでも `block` に上げるのは、誤検出が業務を止めないことを手元の文章で確認できたルールだけにしてください。判断が難しい基準は、意味判定の結果を記録して確かめる（`log`）用途に向いています。

この表は暫定値です。判定の仕方（プロンプト）の選択にも同じ 182 件を使っており、別の文章ではこれより劣る可能性があります。

Qwen3 系のモデルに変えるときは、次を設定します。

```sh
export KEKKAI_MODEL_URL="https://huggingface.co/Qwen/Qwen3-4B-GGUF/resolve/main/Qwen3-4B-Q4_K_M.gguf"
export KEKKAI_MODEL_SHA256="<Qwen3-4B-GGUF の配布ページに記載のSHA-256>"   # 値は配布元が公開しているチェックサムを用いる
export KEKKAI_MODEL_FILE="Qwen3-4B-Q4_K_M.gguf"
export KEKKAI_LLM_CHAT_STYLE="qwen3"      # これを忘れると、判定がすべて承認待ちになります
export KEKKAI_LLM_TIMEOUT_MS="1500"       # 既定の 500 ではタイムアウト（承認待ち）が増えます
```

CPU だけの環境（GPU を渡していない Docker コンテナなど）では、4B の推論は 1 回に数秒かかるため、タイムアウトをさらに増やします（実測: `KEKKAI_LLM_TIMEOUT_MS="15000"`、意味判定 1 回あたり p50 約2秒）。1.5 秒のままだと、すべての意味判定がタイムアウトして承認待ち（`engine.fallback`）になります。メモリが限られる環境では、`KEKKAI_LLM_SLOTS=1` と `KEKKAI_LLM_CTX_SIZE=2048` で推論サーバーの使用メモリを減らせます（4B で約 3.2 GB。業務ルールのプロンプトは最大でも数百トークンのため 2048 で足りる）。llama.cpp サーバーに `--flash-attn on --cache-type-k q8_0 --cache-type-v q8_0` を付けると、速度を変えずに KV キャッシュのメモリを約半分にできます（2026-11-28 実測、検証記録の第21節）。

`KEKKAI_LLM_CHAT_STYLE` は、モデルの系列に合わせます。Qwen2.5 系は `qwen2.5`（既定）、Qwen3 系は `qwen3`、安全判定の特化モデル（Qwen3Guard-Gen）は `guard` です。Qwen3 系のモデルは、応答の始まりの形が Qwen2.5 と違うためです。`guard` のときは、業務ルールの判定基準をポリシーブロックに、審査対象をコンテンツブロックに渡し、Safety ラベル（Safe／Unsafe／Controversial）の先頭トークンの確率から判定します（Controversial が最も高いときは確信度不足として承認待ちになります）。

**承認待ちを減らす優先順位**（精度実測は社内の検証記録を参照）:

1. 判定できるものは辞書ルール（`rules.dictionary`）に寄せる — 決定的・サブミリ秒で、判定モデルに依存しません
2. Guard 系モデルで hedging（「判断できない」が多い）が問題になるときは、`KEKKAI_LLM_CHAT_STYLE=guard-bin` にします — Controversial を選択肢から外し、Safe／Unsafe の2値で必ず判定させます（fail-safe は min_confidence しきい値で維持）。hedging の乱用は 0.6B のモデルで特に激しく（benign でも「判断できない」を選び承認待ちが詰まった）、2値化は 4B でも有効でした。0.6B は確信度が下がって実用にならないため不採用です
3. 判定モデルを大きくする（Qwen3Guard-Gen-4B など）と精度は上がりますが、レイテンシとメモリが増えます

Qwen3Guard-Gen-4B を判定モデルにする例（安全判定の特化モデル。2026-11-28 の実測では 182 件のうち正解155・見逃し3・誤検出15・承認待ち9、レイテンシ p50 2.9秒（CPU）。計測の詳細は社内の検証記録の第22節を参照）:

```sh
export KEKKAI_MODEL_URL="https://huggingface.co/mradermacher/Qwen3Guard-Gen-4B-GGUF/resolve/main/Qwen3Guard-Gen-4B.Q4_K_M.gguf"
export KEKKAI_MODEL_FILE="Qwen3Guard-Gen-4B.Q4_K_M.gguf"
export KEKKAI_LLM_CHAT_STYLE="guard-bin"
export KEKKAI_LLM_TIMEOUT_MS="15000"      # CPU では 1 回あたり 2〜3 秒かかります
```

### Apple Silicon での高速化（Metal ネイティブ、2026-11-29 確定）

Apple Silicon の Mac では、推論サーバーを docker の外（launchd）で動かして GPU（Metal）にモデルを全部載せると、docker（CPU の VM）の約 **6倍速く**なります（4B の判定 1 回あたり p50 約 2.9秒 → **0.48秒**。182件・guard-bin・min_confidence 0.6 で正解155→156、品質は同等。検証記録の第41節）。量子化を Q6_K に上げても品質は誤差内でメモリだけ約 0.9 GB 増えるため、8 GB の Mac では Q4_K_M を推奨します。

docker ブリッジのネットワークからは macOS ホストに直接届かないため、VM 内の socat 中継（`llm-bridge` コンテナ）と colima のゲートウェイ（`192.168.5.2`）を経由して、ホストの `127.0.0.1:18210` にある llama-server に接続します:

```mermaid
flowchart LR
    App["AIアプリ／エージェント"] -->|"POST /v1/evaluate<br>ホストの 18080"| K["kekkai エンジン<br>（docker・colima VM 内）"]
    K -->|"172.23.0.1:18210<br>（docker ネットワークのゲートウェイ）"| B["llm-bridge<br>（socat・VM 内）"]
    B -->|"192.168.5.2:18210<br>（colima のゲートウェイ）"| L["llama-server（launchd）<br>Metal GPU・ホストの 127.0.0.1:18210"]
```

手順（検証に使用した Apple Silicon Mac（M1・8 GB）の例。llama-server は arm64 ビルド）:

1. **推論サーバーを launchd で動かす。** `~/Library/LaunchAgents/ai.kekkai.llama-server.plist` に、`--n-gpu-layers 999 --parallel 1 --ctx-size 2048 --flash-attn on --cache-type-k q8_0 --cache-type-v q8_0 --host 127.0.0.1 --port 18210 --api-key-file ...` を指定して `launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/ai.kekkai.llama-server.plist`。`KeepAlive` で再起動時も自動で上がります。
2. **docker エンジンから接続する中継を compose に足す。** docker ブリッジのネットワークからはホストに直接届かないため、`network_mode: host` の socat 中継コンテナ（`llm-bridge`）を VM 内に置き、colima のゲートウェイ（`192.168.5.2`）経由でホストの `127.0.0.1:18210` に繋ぎます。エンジンには `KEKKAI_LLM_URL: http://172.23.0.1:18210`（docker ネットワークのゲートウェイ）を渡します。
3. **APIキーを共有する。** エンジンに llama-server と同じ鍵ファイルをバインドマウントし、`KEKKAI_LLM_KEY_FILE` で指します。
4. **タイムアウトを下げる。** Metal では判定 1 回 0.5秒級のため、`KEKKAI_LLM_TIMEOUT_MS=5000` で十分です。

docker 側の推論サービス（`llm`・`model-init`）は `profiles` で既定から外すと、VM はエンジンだけを載せて軽くなります（8 GB の Mac のメモリ配分: llama-server 約 3 GB ＋ VM 約 1.5 GB ＋ macOS 約 2 GB）。

Guard 形式のプロンプトは、共通の指示と例（few-shot）を先頭に置き、可変のポリシーを末尾に置く構造です。先頭側はどの業務ルールでも同じため、推論サーバーのキャッシュが効き、例のない形よりレイテンシが約2割減ります（プロンプトの詳細は `internal/engine/semantic/rulejudge.go`）。

Qwen3-4B はメモリを約 4〜5 GB 使います。Apple M1（8 GB）で計測したときは、コンテキスト長を `KEKKAI_LLM_CTX_SIZE=2048` に縮め、ほかの推論サービスを止めました。

判定モデルを変えたときは、必ず手元の文章で誤検出と見逃しを確かめてから、ルールのアクションを上げてください。

業務ルールの判定モデルは、Hugging Face の `mradermacher/Qwen3Guard-Gen-4B-GGUF` が配布する Q4_K_M ファイルを使います。取得元とSHA-256の既定値は `docker-compose.yml` に記載されています。

入力の安全性の判定（プロファイル `semantic`）は、業務ルールの判定と同じ Qwen3Guard-Gen-4B を使います（compose の既定値に設定済み。同じファイルのためダウンロードは 1 回）。0.6B のモデルは「判断できない」の乱用と誤検出が多いため使いません（`docs/benchmarks.md` の入力の安全性の節）。別のモデルに変えるときは `KEKKAI_GUARD_MODEL_URL` と `KEKKAI_GUARD_MODEL_SHA256` を指定し、ファイル名を変えたときは `KEKKAI_GUARD_MODEL_FILE` に指定します。

取得元とSHA-256は、環境変数 `KEKKAI_MODEL_URL`、`KEKKAI_MODEL_SHA256`、`KEKKAI_GUARD_MODEL_URL`、`KEKKAI_GUARD_MODEL_SHA256` で上書きできます。オフライン導入では、`models/` に置いたファイルと同じものを指定してください。

## 12. ライセンス表示

本プロジェクトは [MIT License](../LICENSE) です。意味判定アドオンの判定モデルの Qwen は Apache License 2.0（[licenses/Qwen-LICENSE](../licenses/Qwen-LICENSE)）、推論エンジンの llama.cpp は MIT License（[licenses/llama.cpp-LICENSE](../licenses/llama.cpp-LICENSE)）です。モデルやイメージを同梱して再配布する場合は、これらのライセンスファイルを著作権表示ごとそのまま同梱してください。
