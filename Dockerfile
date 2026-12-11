# フロントエンド段。管理画面（React + Tailwind）をビルドする。タグとダイジェストの両方で固定する。
# ダイジェストは linux/amd64 と linux/arm64 の両方を含むマルチプラットフォームのインデックス。CI と同じ Node 22 を使う。
FROM node:22-alpine@sha256:2dcba0c1231f6aeb65339ab6c76a46f4c1e5f697de5a48243abdcbf50edbc498 AS web
WORKDIR /web
COPY web/admin/package.json web/admin/package-lock.json ./
RUN npm ci
COPY web/admin/ .
RUN npm run build

# ビルド段。Go の公式イメージ。タグとダイジェストの両方で固定する。
# ダイジェストは linux/amd64 と linux/arm64 の両方を含むマルチプラットフォームのインデックス。
FROM golang:1.26-alpine@sha256:ecb67f987aa1a57794c91d19ade7ae0209f2f0f5496aaef9e6ae85ddf92d02ab AS build
ARG TARGETOS
ARG TARGETARCH
# リリースのイメージでは、release-image ワークフローがタグを渡す（例: v0.3.0）。
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
# 管理画面のビルド成果物（フロントエンド段で npm run build したもの）を、sync-dist.sh と同じ位置に反映する。
# 成果物はリポジトリに含めず、イメージのビルドのたびにここで生成する。
COPY --from=web /web/dist/ internal/admin/static/
# CGO を使わず、静的なバイナリにする（実行段のイメージに libc がなくても動く）。
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/kekkai ./cmd/kekkai
# 実行段の /data の所有者を実行ユーザーに合わせるために空のディレクトリを用意する。
RUN mkdir /out/data

# 実行段。最小限のランタイムイメージ（シェルなし）。root 以外のユーザーで動かす。
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /out/kekkai /kekkai
COPY guard_policy.yaml /app/guard_policy.yaml
# 所有者を実行ユーザー (65532) にする。名前付きボリュームを初めて接続したときに、この所有者が引き継がれる。
COPY --from=build --chown=65532:65532 /out/data /data
ENV KEKKAI_POLICY_PATH=/app/guard_policy.yaml \
    KEKKAI_DB_PATH=/data/kekkai.db \
    KEKKAI_LISTEN_ADDR=:8080
VOLUME ["/data"]
EXPOSE 8080
# シェルがないため、ヘルスチェックは自分自身で行う。
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 CMD ["/kekkai", "probe", "readyz"]
USER 65532:65532
ENTRYPOINT ["/kekkai"]
