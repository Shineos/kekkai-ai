import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';

// Kekkai-AI 本体（Go）が /admin/ 配下で配信するため、base を /admin/ にする。
// ビルド成果物（dist/）は internal/admin/static/ にコピーして go:embed で同梱する。
export default defineConfig({
  base: '/admin/',
  plugins: [react()],
  build: {
    outDir: 'dist',
    emptyOutDir: true,
  },
  server: {
    proxy: {
      // 開発時（npm run dev）は、本体サーバーにプロキシする（KEKKAI_ADMIN_DEV_SERVER で指定）。
      '/v1': process.env.KEKKAI_ADMIN_DEV_SERVER ?? 'http://127.0.0.1:8080',
      '/healthz': process.env.KEKKAI_ADMIN_DEV_SERVER ?? 'http://127.0.0.1:8080',
      '/readyz': process.env.KEKKAI_ADMIN_DEV_SERVER ?? 'http://127.0.0.1:8080',
    },
  },
});
