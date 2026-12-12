# 可観測性（OpenTelemetry）

Kekkai-AI は OpenTelemetry に対応しています。**既定は無効**です。`KEKKAI_OTLP_ENDPOINT` を設定したときだけ、スパンとメトリクスを OTLP/HTTP で書き出します（Slack 通知と同じ位置づけ。設定しなければ、プロセスは外部と通信しません）。監査イベントの書き出しは、別の明示的な設定で有効にします（第4節）。

書き出す内容は、判定の結果・適用したルールの ID・所要時間のような**運用の指標だけ**です。審査対象の原文、検出した個人情報、APIキーやヘッダのような認証情報は、スパンにもメトリクスにも載りません（監査ログと同じ原則）。

## 1. 設定

| 環境変数 | 必須 | 既定 | 内容 |
| --- | --- | --- | --- |
| `KEKKAI_OTLP_ENDPOINT` | いいえ | なし（無効） | OTLP/HTTP の基点のURL（例: `http://localhost:4318`）。スパンは `{endpoint}/v1/traces` に、メトリクスは `{endpoint}/v1/metrics` に送る。基点に経路（パス）があるときは、その後ろに信号の経路を補う（`http://host/otlp` なら `/otlp/v1/traces` と `/otlp/v1/metrics`。リバースプロキシの前置きなどで使う）。URLに認証情報（`user:password@`）は書けない。認証は `KEKKAI_OTLP_HEADERS` を使う |
| `KEKKAI_OTLP_HEADERS` | いいえ | なし | 書き出しのリクエストに載せるヘッダ（`key=value` をカンマで並べる。例: `Authorization=Bearer xxx`）。監視基盤の認証に使う。値はログに出ない |
| `KEKKAI_OTLP_TLS_SKIP_VERIFY` | いいえ | なし | `https` の書き先のサーバー証明書の検証を省く（`1` / `true` / `yes`）。自己署名のオンプレ収集器向け |
| `KEKKAI_OTLP_METRICS_INTERVAL_MS` | いいえ | `60000` | メトリクスの書き出しの間隔（ミリ秒。1000〜3600000） |

- 書き先は導入者が環境変数で指定する信頼できる設定値として扱うため、プライベートアドレスや環回（`localhost:4318` のサイドカー収集器など）にも送れます。Slack や承認結果のコールバックのような「外部入力由来の送信先」に課している公開アドレスの制約は、ここでは課していません。
- リソースの属性は `service.name=kekkai` と `service.version`（ビルドに埋め込まれたバージョン）です。
- 停止時は、監査ログのキューを空にしたあとで、バッファに残ったスパンと最後のメトリクスを書き出してから終了します（ベストエフォート）。
- 書き出しに失敗したときは `テレメトリを書き出せませんでした` の warn ログに出ます。失敗した分は SDK の再試行（最長1分）のあとに捨てられ、判定・承認・監査ログには影響しません。

### OpenTelemetry 標準の環境変数

`KEKKAI_OTLP_*` は、書き出しの入口と、導入先ごとに必ず決める項目（基点・認証・TLS）のための設定です。それ以外の調整には、OpenTelemetry 標準の環境変数がそのまま使えます。値は起動時に読みます。

| 環境変数 | 効果 | 既定 |
| --- | --- | --- |
| `OTEL_TRACES_SAMPLER`、`OTEL_TRACES_SAMPLER_ARG` | スパンのサンプリング。例: 1割だけ残すときは `OTEL_TRACES_SAMPLER=parentbased_traceidratio` と `OTEL_TRACES_SAMPLER_ARG=0.1`。メトリクスと監査イベントには影響しない | 全件 |
| `OTEL_EXPORTER_OTLP_TIMEOUT` | スパンとメトリクスの1回の書き出しを待つ時間（ミリ秒）。監査イベントの書き出しは固定で5秒 | `10000` |
| `OTEL_EXPORTER_OTLP_COMPRESSION` | `gzip` を指定すると、書き出しの本文を圧縮する | なし |
| `OTEL_RESOURCE_ATTRIBUTES` | スパン・メトリクス・監査イベントのリソースに載せる属性（`key=value` をカンマで並べる。例: `deployment.environment=production`）。`service.name` は `kekkai` で固定 | なし |

書き出しに関する次の項目は `KEKKAI_OTLP_*` が優先するため、標準の環境変数では変えられません。

- 基点（`OTEL_EXPORTER_OTLP_ENDPOINT`）とヘッダー（`OTEL_EXPORTER_OTLP_HEADERS`）。
- `https` の書き先の証明書の設定（`OTEL_EXPORTER_OTLP_CERTIFICATE`、`OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE` など）。
- プロキシ。汎用の `HTTP_PROXY`・`HTTPS_PROXY`・`NO_PROXY` は読まず、収集器に常に直接接続します（Slack 通知と同じ規則）。

`https` の書き先が内部の認証局で署名されているときは、検証を省く（`KEKKAI_OTLP_TLS_SKIP_VERIFY`）代わりに、その認証局を OS が信頼する証明書の束に加えられます。公式イメージでは `/etc/ssl/certs/ca-certificates.crt` なので、公開のルート証明書と内部の認証局を合わせたファイルをそこにマウントします。Go の `SSL_CERT_FILE` でファイルを指定することもできますが、そのファイルで証明書の束を置き換えるため、Slack 通知などほかの `https` 接続にも影響します。

## 2. スパン

書き出しが有効なときは、`/v1` の各経路にサーバースパンを作ります。スパン名は経路のパターン（例: `POST /v1/evaluate`、`GET /v1/reviews/{id}`）で、承認レコードのIDのような個別のパスは名前に載りません（スパン名の基数が増えない）。属性は HTTP セマンティック規約の名前です。

| 属性 | 例 | 内容 |
| --- | --- | --- |
| `http.request.method` | `POST` | メソッド |
| `http.route` | `/v1/evaluate` | 経路のひな形（メソッドを含まない） |
| `http.response.status_code` | `200` | 応答のステータスコード |

`POST /v1/evaluate` には、判定を覆う内部スパン（名前 `evaluate`）が子として付きます。属性は GenAI のセマンティック規約の名前空間に沿います。

| 属性 | 例 | 内容 |
| --- | --- | --- |
| `gen_ai.operation.name` | `evaluate` | ガードレールの判定という操作の名前 |
| `kekkai.evaluate.phase` | `pre_llm` | 審査のフェーズ（`pre_llm` / `post_llm`） |
| `kekkai.evaluate.decision` | `BLOCK` | 判定（`ALLOW` / `BLOCK` / `HUMAN_REVIEW`） |
| `kekkai.evaluate.rule_ids` | `["my_number"]` | 根拠になったルールのID |
| `kekkai.evaluate.degraded` | `false` | 意味判定のタイムアウトなどで安全側に倒れた（フォールバック）かどうか |
| `kekkai.evaluate.review_id` | `rvw_...` | 承認レコードのID（承認待ちのときだけ） |

呼び出し元が `traceparent` ヘッダ（W3C Trace Context）を送ると、経路のスパンはそのトレースに連結されます（Baggage は受け取りません）。呼び出し元が送らないときは、ここがトレースの起点になります。`/v1` 以外（`/healthz` や `/metrics` の死活監視・収集の経路）はスパンを作りません。認証の失敗（401・403・429）は経路のスパンの前段で起こるため、スパンには現れません（`kekkai_http_requests_total` のメトリクスで見えます）。

## 3. メトリクス

本体が集計している Prometheus のメトリクス（`kekkai_*`）を、そのまま OTLP のメトリクスとして橋渡しします。同じ値が `/metrics`（Prometheus 形式）と OTLP の両方に載るため、監視基盤はどちらの取り込み方でも同じ粒度の指標を見られます。

主な指標（全部の一覧は `internal/metrics/metrics.go` と `docs/benchmarks.md` を参照）:

| 指標 | 内容 |
| --- | --- |
| `kekkai_evaluate_requests_total`（decision / phase） | 判定別の件数 |
| `kekkai_evaluate_duration_seconds`（phase） | 判定の所要時間（ヒストグラム） |
| `kekkai_llm_requests_total`（role / result） | 意味判定アドオンの呼び出し（`result=timeout` / `fallback` がフォールバックの件数） |
| `kekkai_reviews_total` / `kekkai_reviews_pending` | 承認レコードの状態別の件数と承認待ちの件数 |
| `kekkai_audit_write_failures_total` | 監査ログの書き込み失敗 |
| `kekkai_notify_total`（result） | Slack 通知の送信結果 |
| `kekkai_http_requests_total`（route / status） | 経路別の応答（認証の失敗を含む） |
| `kekkai_audit_export_events_total`（result） | 監査イベントの書き出しの結果（`exported`＝書き出せた件数、`dropped`＝書き出せず捨てた件数） |

## 4. 監査イベントの書き出し（任意）

監査ログに追記されたイベントを、OTLP のログとして外部の監視基盤（SIEM など）に書き出せます。**既定では書き出しません**。監査イベントには実行者のIDや承認者の名前が載るため、明示的に選ぶ機能です。

| 環境変数 | 必須 | 既定 | 内容 |
| --- | --- | --- | --- |
| `KEKKAI_AUDIT_EXPORT` | いいえ | なし（書き出さない） | `otlp` を指定すると書き出す。`KEKKAI_OTLP_ENDPOINT` が必須 |
| `KEKKAI_AUDIT_EXPORT_INTERVAL_MS` | いいえ | `5000` | 新しいイベントを確認する間隔（ミリ秒。1000〜600000） |

書き出し先はスパンやメトリクスと同じ `KEKKAI_OTLP_ENDPOINT`（`{endpoint}/v1/logs`）で、認証のヘッダと TLS の設定も共通です。

**内容。** 監査ログの1件がログレコード1件になります。本文は `GET /v1/audit` の各イベントと同じ形の JSON です（`seq`、`occurred_at`、`event_type`、`evaluation_id`、`review_id`、`payload`、`hash`）。イベントの種類は `event.name` に、`seq` は属性 `kekkai.audit.seq` に載ります。`notify.failed` と `llm.unavailable` は ERROR、それ以外は INFO です。監査ログと同じく、審査対象の原文は含まれません。

**保証の範囲。** 書き出しはベストエフォートです。

- 書き出すのは、プロセスの起動より後に追記されたイベントだけです（起動時の `policy.loaded` は含まれません。再起動する前の分は、再起動後に書き出しません）。
- `seq` の昇順で、500件ずつ1回のリクエストで送ります（1回の確認で最大20リクエスト。続きは次の確認で送ります）。
- 書き出しに失敗した分は**再送しません**。失敗は `監査イベントを書き出せませんでした（この分は再送しません）` の warn ログと、メトリクスの `kekkai_audit_export_events_total{result="dropped"}` に残ります。完全な記録は監査ログ本体（`GET /v1/audit`、`kekkai audit verify`）を参照してください。
- 書き出しは監査ログの書き込みから切り離されているため、書き出し先の障害が判定・承認・監査ログの書き込みを遅らせることはありません。
- 停止処理のときは、監査ログのキューを空にしたあとに残りを書き出してから終了します。

受ける側は属性 `kekkai.audit.seq` の抜けを検知できます。

## 5. 見え方の例（Grafana / Datadog）

OTLP 対応の監視基盤でそのまま見られます。

- **Grafana**: Grafana Alloy / OpenTelemetry Collector をサイドカーかホストに置き、`KEKKAI_OTLP_ENDPOINT` をその収集器に向ける。Tempo（トレース）・Loki／Prometheus（メトリクス）に転送する。
- **Datadog**: Datadog Agent の OTLP 取り込み（既定 `http://localhost:4318`）に向ける。`DD_API_KEY` は Agent 側に置く（Kekkai-AI には渡さない。渡すときは `KEKKAI_OTLP_HEADERS` を使う）。

OpenTelemetry Collector の最小の設定例（メトリクスを Grafana Cloud へ）:

```yaml
receivers:
  otlp:
    protocols:
      http:
        endpoint: 0.0.0.0:4318
exporters:
  otlphttp/grafana:
    endpoint: https://otlp-gw-prod-xx.grafana.net/otlp
    headers:
      Authorization: Basic <base64 of instance id:token>
service:
  pipelines:
    metrics:
      receivers: [otlp]
      exporters: [otlphttp/grafana]
    traces:
      receivers: [otlp]
      exporters: [otlphttp/grafana]
```

Kekkai-AI 側の設定は、この収集器に向けるだけです:

```bash
KEKKAI_OTLP_ENDPOINT=http://otelcol:4318
KEKKAI_OTLP_HEADERS="Authorization=Bearer <collector の認証>"
```

## 6. 無効時の動作

`KEKKAI_OTLP_ENDPOINT` を設定しない限り、OpenTelemetry の SDK は組み込まれません。トレーサーが nil のため、経路にスパンの作成や文脈の受け取りの処理が現れず、決定論経路のレイテンシはこの機能の追加前と変わりません（測定値は [ベンチマーク](benchmarks.md) を参照）。

## 7. 検証（テスト）

- 既定無効: エンドポイント未設定のときは、書き出しの組み立て自体が行われない（`internal/otelx`）。
- 書き出し: 模擬収集器に対して、スパンとメトリクスが OTLP/HTTP（protobuf）で届くこと、認証のヘッダが載ることをテストで確認（`internal/otelx`）。
- スパンの内容: 経路のスパンの名前（パターン）と属性、審査のスパンの判定・ルールID・承認レコードのID、**原文が載らないこと**、`traceparent` の連結をテストで確認（`internal/api`）。
- 監査イベントの書き出し: 起動後のイベントが OTLP のログとして届くこと、起動前のイベントは書き出さないこと、失敗した分を再送しないことをテストで確認（`internal/audit`、`internal/otelx`、`cmd/kekkai`）。
