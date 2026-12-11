# Kekkai-AI Helm chart

Kekkai-AI を Kubernetes に配備するための最小のチャートです。判定エンジン・管理画面・
MCP ゲートウェイを含む単一イメージを 1 レプリカで動かします。

## 前提

- Kubernetes 1.25 以降
- PersistentVolume を用意できる StorageClass（SQLite のデータ用）
- イメージ `ghcr.io/shineos/kekkai-ai:v0.3.1` 以降（公開・署名済み）

## インストール

```bash
# 認証キーの Secret（キー名は KEKKAI_ で始まる必要がある）
kubectl create namespace kekkai
kubectl -n kekkai create secret generic kekkai-keys \
  --from-literal=KEKKAI_EVALUATOR_KEYS="$(openssl rand -hex 32)" \
  --from-literal=KEKKAI_APPROVER_KEYS="$(openssl rand -hex 32)" \
  --from-literal=KEKKAI_ADMIN_KEYS="$(openssl rand -hex 32)"

helm install kekkai deploy/helm/kekkai \
  --namespace kekkai \
  --set auth.existingSecret=kekkai-keys

kubectl -n kekkai port-forward svc/kekkai 8080:8080
curl http://127.0.0.1:8080/readyz
```

管理画面は `http://127.0.0.1:8080/admin/` です。承認用キーでサインインします。

## 主な values

| キー | 既定 | 説明 |
| --- | --- | --- |
| `image.repository` | `ghcr.io/shineos/kekkai-ai` | イメージ |
| `image.tag` | `appVersion` | タグ。本番は固定する |
| `auth.existingSecret` | 空 | 認証キーを入れた Secret 名（`KEKKAI_EVALUATOR_KEYS` など） |
| `persistence.enabled` | `true` | SQLite のデータを PVC に置く |
| `persistence.size` | `1Gi` | PVC のサイズ |
| `persistence.existingClaim` | 空 | 既存 PVC を使う場合 |
| `env` | `[]` | 追加の環境変数（`name` / `value`） |
| `extraEnvFrom` | `[]` | 追加の `envFrom`（Secret / ConfigMap） |
| `resources` | 100m/128Mi → 1/512Mi | requests / limits |
| `probes` | 既定値あり | `/readyz` と `/healthz` |

秘密情報は values に書かず、Secret と `extraEnvFrom` を使ってください。

## 更新

```bash
helm upgrade kekkai deploy/helm/kekkai \
  --namespace kekkai \
  --set auth.existingSecret=kekkai-keys \
  --set image.tag=v0.3.1
```

## アンインストール

```bash
helm uninstall kekkai --namespace kekkai
```

PVC は残ります。データも消す場合は `kubectl -n kekkai delete pvc kekkai-data` を実行します。

## 制約

- **1 レプリカ固定。** SQLite のため、複数 Pod で同じ DB を書くと破損します。Deployment は
  `Recreate` で更新します。HA が必要な場合は Postgres 対応（未実装）を待ってください。
- 意味判定アドオンは含みません。必要な場合は Compose の `semantic` プロファイルを使ってください。
- 認証は API キーです。管理画面の SSO は未実装です。
- イメージの署名と SBOM の検証方法は
  [デプロイと運用](../../../docs/deployment.md#イメージの署名と-sbom-を確認する) を参照してください。

## 実機での確認

kind での起動と承認フローの通しを確認済み（2026-12-12）。kind v0.33.0・Kubernetes v1.34.11
（Docker Desktop・Windows）で、`helm install` → PVC の Bound（既定の StorageClass）→ Pod の
Running（readiness プローブ合格）→ `/readyz` 200 → 審査 1 件（社外宛ての送信で HUMAN_REVIEW、
理由 `tool.external_recipient`）→ 承認APIで承認（`approved`）→ `kekkai audit verify` で監査ログ
6 件のハッシュチェーン確認、まで合格。イメージは公開イメージ（`ghcr.io/shineos/kekkai-ai:v0.3.1`）。

イメージの `USER` が名前（`nonroot`）のとき、kubelet は `runAsNonRoot` の検証ができず Pod が
起動しないため、このチャートは `securityContext` に数値の `runAsUser` / `runAsGroup`（65532。
distroless の nonroot ユーザーと同じ）を指定している。イメージ側も `USER 65532:65532` と数値に
統一した。
