# Kekkai-AI 管理画面（web/admin）

Kekkai-AI 本体に同梱する軽量Web管理画面のソース。**React + TypeScript + Tailwind**（Shineos の社内デザインテンプレート準拠）で実装する。

## 構成

| ファイル | 内容 |
| --- | --- |
| `src/globals.css` | デザイントークン（テンプレートの `css/globals.css` をそのまま使用。CSS変数で管理し、色をハードコードしない） |
| `tailwind.config.ts` | テンプレートの設定をそのまま使用（色は CSS変数を参照） |
| `src/components/ui.tsx` | テンプレートの参考実装（StatusBadge / Button / Card / StatusDot / Toast / AppFooter） |
| `src/components/AppLayout.tsx` | テンプレートのレイアウト（ヘッダー64px／サイドバー240px／フッター48px）を Kekkai-AI 用に調整 |
| `src/App.tsx` | 画面（ログイン・ダッシュボード・承認待ち・履歴・監査ログ）と API クライアント |

デザインの規約（モノクロ基調、彩色はステータスのみ、必須の状態設計）は、社内デザインテンプレートの規約に従う。主要なルール: primary は黒（`#1a1a1a`）、彩色は success / warning / error / info のステータスだけ、強調は明度差で表す、一覧には空状態・読み込み中・エラー状態・ページングを必ず付ける。

## ビルドと同梱

```sh
cd web/admin
npm install
npm run build        # dist/ に出力される（base は /admin/）
sh sync-dist.sh      # dist/ を ../internal/admin/static に反映（go:embed で本体に同梱）
```

そのあとで Go を通常どおりビルドする。Docker イメージのビルドでは、`web/admin/dist` を直接 COPY するため、`internal/admin/static` が古くてもイメージは最新の成果物を使う。

開発中の動作確認は `KEKKAI_ADMIN_DEV_SERVER=http://127.0.0.1:8080 npm run dev`（本体にプロキシする）。

## 認証

- APIキーはブラウザの sessionStorage（タブ単位）に置き、同一オリジンの `/v1/*` を `Authorization: Bearer <キー>` で呼ぶ。Cookie を使わないため CSRF は成立しない。
- キーの種類（審査用／承認用）でできる操作が変わる。詳細は `docs/deployment.md` の「管理画面」と `docs/api.md` の「管理画面と、そのためのAPI」。
- **SSO（OpenID Connect）**: `KEKKAI_OIDC_ISSUER` が設定されていると、「SSO でサインイン」が出る。Authorization Code Flow + PKCE で、認可コードの交換だけを本体（`POST /auth/token`）が行う。ID トークンは sessionStorage に置き、期限が切れたら自動でサインインからやり直す。ロール（閲覧・承認・管理）で画面の操作を変える。PKCE は Web Crypto を使うため、ブラウザでは https か localhost で開く。
