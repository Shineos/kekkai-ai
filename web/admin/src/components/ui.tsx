/**
 * 社内デザインテンプレート — UI部品（テンプレートの参考実装をそのまま移植）。
 * React + Tailwind。色はglobals.cssのCSS変数経由（tailwind.config参照）。
 * 依存: react のみ（UIライブラリ不要）。
 */
import React from 'react';

/* ---------- StatusBadge: 自動/要確認/保留 等（色+ラベル併記で色覚多様性対応） ---------- */
type BadgeStatus = 'success' | 'warning' | 'error' | 'info';

const badgeStyles: Record<BadgeStatus, { dot: string; text: string; bg: string; label: string }> = {
  success: { dot: 'bg-success', text: 'text-success', bg: 'bg-success-bg', label: '自動' },
  warning: { dot: 'bg-warning', text: 'text-warning', bg: 'bg-warning-bg', label: '要確認' },
  error: { dot: 'bg-error', text: 'text-error', bg: 'bg-error-bg', label: '保留' },
  info: { dot: 'bg-info', text: 'text-info', bg: 'bg-info-bg', label: '処理中' }
};

export function StatusBadge({ status, label }: { status: BadgeStatus; label?: string }) {
  const s = badgeStyles[status];
  return (
    <span className={`inline-flex items-center gap-1.5 rounded-full px-2.5 py-0.5 text-xs font-semibold ${s.bg} ${s.text}`}>
      <span className={`h-2 w-2 rounded-full ${s.dot}`} aria-hidden />
      {label ?? s.label}
    </span>
  );
}

/* ---------- Button: primary=黒。彩色しない ---------- */
type ButtonVariant = 'primary' | 'secondary' | 'danger';

export function Button({
  variant = 'primary',
  children,
  onClick,
  className = '',
  disabled = false
}: {
  variant?: ButtonVariant;
  children: React.ReactNode;
  onClick?: () => void;
  className?: string
  disabled?: boolean;
}) {
  const styles: Record<ButtonVariant, string> = {
    primary: 'bg-primary text-white hover:bg-primary-hover',
    secondary: 'bg-card text-text-primary border border-border-default hover:bg-hover',
    danger: 'bg-error-bg text-error hover:bg-error hover:text-white'
  };
  return (
    <button
      onClick={onClick}
      disabled={disabled}
      className={`inline-flex h-10 items-center justify-center rounded-button px-5 text-md font-semibold transition-colors disabled:cursor-not-allowed disabled:opacity-50 ${styles[variant]} ${className}`}
    >
      {children}
    </button>
  );
}

/* ---------- Card ---------- */
export function Card({ title, children, className = '' }: { title?: string; children: React.ReactNode; className?: string }) {
  return (
    <div className={`rounded-card border border-border-default bg-card p-4 ${className}`}>
      {title && <h3 className="mb-2 text-lg font-semibold text-text-primary">{title}</h3>}
      {children}
    </div>
  );
}

/* ---------- StatusDot: チャネル等のカテゴリ識別（infoは案内限定） ---------- */
export function StatusDot({ color, label }: { color: 'violet' | 'info' | 'muted'; label: string }) {
  const map = {
    violet: 'bg-[#722ED1]', // 図表カテゴリ識別のみ
    info: 'bg-info',
    muted: 'bg-text-tertiary'
  };
  return (
    <span className="inline-flex items-center gap-1.5 text-sm text-text-secondary">
      <span className={`h-[7px] w-[7px] rounded-[4px] ${map[color]}`} aria-hidden />
      {label}
    </span>
  );
}

/* ---------- Toast: 右上・自動消失5秒 ---------- */
export type ToastType = 'success' | 'danger' | 'warning' | 'info';

const toastStyles: Record<ToastType, { border: string; iconBg: string; iconText: string; icon: string }> = {
  success: { border: 'border-success', iconBg: 'bg-success-bg', iconText: 'text-success', icon: '✓' },
  danger: { border: 'border-error', iconBg: 'bg-error-bg', iconText: 'text-error', icon: '!' },
  warning: { border: 'border-warning', iconBg: 'bg-warning-bg', iconText: 'text-warning', icon: '!' },
  info: { border: 'border-info', iconBg: 'bg-info-bg', iconText: 'text-info', icon: 'i' }
};

export function Toast({ type, title, description, onClose }: { type: ToastType; title: string; description?: string; onClose: () => void }) {
  const s = toastStyles[type];
  React.useEffect(() => {
    const t = setTimeout(onClose, 5000); // 自動消失5秒
    return () => clearTimeout(t);
  }, [onClose]);
  return (
    <div className={`fixed right-5 top-20 z-50 flex w-[380px] items-center gap-3 rounded-card border bg-card p-3.5 shadow-lg ${s.border}`}>
      <span className={`flex h-[26px] w-[26px] items-center justify-center rounded-full text-sm font-bold ${s.iconBg} ${s.iconText}`}>{s.icon}</span>
      <span className="flex-1">
        <span className="block text-md font-semibold text-text-primary">{title}</span>
        {description && <span className="block text-sm text-text-tertiary">{description}</span>}
      </span>
      <button onClick={onClose} className="text-lg text-text-tertiary" aria-label="閉じる">×</button>
    </div>
  );
}

/* ---------- AppFooter: 監査表示＋著作権（Shineos Inc.は新規タブリンク）。
   幅が狭いときは折り返す（著作権を極端に見えなくしないため）。 ---------- */
export function AppFooter({ statusText = '稼働中', ok = true }: { statusText?: string; ok?: boolean }) {
  return (
    <footer className="flex min-h-footer flex-wrap items-center gap-x-4 gap-y-1 border-t border-border-light bg-hover px-3 py-1 text-xs text-text-tertiary">
      <span className="inline-flex items-center gap-2">
        <span className={`h-2 w-2 rounded-[4px] ${ok ? 'bg-success' : 'bg-warning'}`} aria-hidden />
        <span className="whitespace-nowrap">{statusText}</span>
      </span>
      <span className="h-4 w-px bg-border-default" aria-hidden />
      <span>監査証跡: 全操作を記録</span>
      <span className="flex-1" />
      <span className="whitespace-nowrap">
        © 2026{' '}
        <a
          href="https://shineos.com"
          target="_blank"
          rel="noopener noreferrer"
          className="underline underline-offset-2 text-text-secondary hover:text-text-primary"
        >
          Shineos Inc.
        </a>{' '}
        All rights reserved.
      </span>
    </footer>
  );
}
