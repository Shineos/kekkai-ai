import type { Config } from 'tailwindcss';

/**
 * 社内デザインテンプレート — Tailwind設定
 * 重要: 色は src/globals.css のCSS変数を参照する（二重管理しない）。
 *       実行時トークンでは primary = #1a1a1a（黒。モノクロ基調）。
 */
const config: Config = {
  content: ['./index.html', './src/**/*.{js,ts,jsx,tsx,mdx}'],
  theme: {
    extend: {
      colors: {
        // Primary — black (モノクロ基調)
        primary: {
          DEFAULT: 'var(--color-primary)',      // #1a1a1a
          hover: 'var(--color-primary-hover)',  // #333333
          active: 'var(--color-primary-active)' // #000000
        },
        // Status — 唯一の彩色
        success: {
          DEFAULT: 'var(--color-success)',      // #10b981
          bg: 'var(--color-success-bg)'         // #d1fae5
        },
        warning: {
          DEFAULT: 'var(--color-warning)',      // #f59e0b
          bg: 'var(--color-warning-bg)'         // #fef3c7
        },
        error: {
          DEFAULT: 'var(--color-error)',        // #ef4444
          bg: 'var(--color-error-bg)'           // #fee2e2
        },
        info: {
          DEFAULT: 'var(--color-info)',         // #3b82f6（案内・チャネル識別のみ）
          bg: 'var(--color-info-bg)'            // #dbeafe
        },
        // Neutrals
        background: 'var(--bg-page)',           // #fafafa
        card: 'var(--bg-card)',                 // #ffffff
        hover: 'var(--bg-hover)',               // #f5f5f5
        active: 'var(--bg-active)',             // #eeeeee
        border: {
          DEFAULT: 'var(--border-default)',     // #e5e5e5
          light: 'var(--border-light)',          // #f0f0f0
          focus: 'var(--border-focus)'          // #1a1a1a
        },
        text: {
          primary: 'var(--text-primary)',       // #1a1a1a
          secondary: 'var(--text-secondary)',   // #666666
          tertiary: 'var(--text-tertiary)',     // #999999
          disabled: 'var(--text-disabled)'      // #c4c4c4
        },
        // Table
        table: {
          header: 'var(--bg-hover)',            // #f5f5f5
          hover: 'var(--bg-active)'             // #eeeeee
        }
      },
      fontFamily: {
        sans: [
          '-apple-system', 'BlinkMacSystemFont', 'Segoe UI', 'Roboto',
          'Helvetica Neue', 'Arial', 'Noto Sans JP', 'sans-serif'
        ],
        mono: ['SFMono-Regular', 'Consolas', 'Liberation Mono', 'Menlo', 'monospace']
      },
      fontSize: {
        xs: ['11px', { lineHeight: '1.4' }],
        sm: ['12px', { lineHeight: '1.5' }],
        base: ['13px', { lineHeight: '1.5' }],
        md: ['14px', { lineHeight: '1.5' }],
        lg: ['16px', { lineHeight: '1.4', fontWeight: '500' }],
        xl: ['18px', { lineHeight: '1.3', fontWeight: '600' }],
        '2xl': ['24px', { lineHeight: '1.3', fontWeight: '600' }]
      },
      spacing: {
        header: '64px',
        sidebar: '240px',
        'sidebar-collapsed': '80px',
        footer: '48px'
      },
      borderRadius: {
        button: '6px',
        card: '8px',
        modal: '12px',
        large: '16px'
      },
      boxShadow: {
        sm: 'var(--shadow-sm)',
        md: 'var(--shadow-md)',
        lg: 'var(--shadow-lg)'
      }
    }
  },
  plugins: []
};

export default config;
