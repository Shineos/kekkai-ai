/**
 * 社内デザインテンプレート — レイアウト骨格（テンプレートの参考実装を Kekkai-AI 用に調整）。
 * 構成: ヘッダー64px（テナント・ユーザー情報はここに集約）
 *      + サイドバー240px（ナビ専用・組織/ユーザー情報は置かない）
 *      + メイン + フッター48px（監査表示＋著作権）。
 */
import React from 'react';
import { AppFooter } from './ui';

export interface NavItem {
  key: string;
  label: string;
  active?: boolean;
  count?: number;
  disabled?: boolean;
  tag?: string;
}

export function SideMenu({ items }: { items: NavItem[] }) {
  return (
    <nav className="flex w-sidebar flex-col gap-1 border-r border-border-light bg-card p-3">
      <p className="px-1 pb-1 text-xs font-semibold text-text-tertiary">メインメニュー</p>
      {items.map((it) => (
        <a
          key={it.key}
          href={`#${it.key}`}
          className={`flex h-10 items-center gap-2 rounded-[8px] px-3 text-md ${
            it.active
              ? 'bg-active font-semibold text-text-primary'
              : it.disabled
                ? 'text-text-tertiary'
                : 'text-text-secondary hover:bg-hover'
          }`}
        >
          {it.active && <span className="h-[18px] w-[3px] rounded-[2px] bg-primary" aria-hidden />}
          <span>{it.label}</span>
          <span className="flex-1" />
          {it.count != null && (
            <span className={`rounded-full px-2 py-0.5 text-xs font-bold ${it.active ? 'bg-primary text-white' : 'bg-hover text-text-secondary'}`}>
              {it.count}
            </span>
          )}
          {it.tag && <span className="rounded-full bg-hover px-2 py-0.5 text-[9px] text-text-tertiary">{it.tag}</span>}
        </a>
      ))}
    </nav>
  );
}

export function AppLayout({
  screenTitle,
  navItems,
  user = { name: 'ユーザー', role: '担当' },
  tenant = 'Kekkai-AI',
  systemStatus,
  systemOk = true,
  onSignOut,
  children
}: {
  screenTitle: string;
  navItems: NavItem[];
  user?: { name: string; role: string };
  tenant?: string;
  systemStatus?: React.ReactNode;
  systemOk?: boolean;
  onSignOut?: () => void;
  children: React.ReactNode;
}) {
  return (
    <div className="flex h-screen flex-col overflow-hidden bg-background">
      {/* Header 64px — テナント・ユーザー情報はここ「のみ」に表示 */}
      <header className="flex h-header items-center gap-3.5 border-b border-border-light bg-card px-4">
        <span className="flex h-8 w-8 items-center justify-center rounded-card bg-primary text-base font-bold text-white">結</span>
        <span className="text-lg font-semibold text-text-primary">Kekkai-AI</span>
        <span className="h-6 w-px bg-border-default" aria-hidden />
        <span className="text-md font-semibold text-text-secondary">{screenTitle}</span>
        <span className="flex-1" />
        <span className="rounded-full bg-hover px-3 py-1.5 text-xs font-semibold text-text-secondary">{user.role}</span>
        <span className="flex h-8 w-8 items-center justify-center rounded-full bg-card text-sm font-bold text-text-primary ring-1 ring-border-default">
          {user.name.slice(0, 1)}
        </span>
        <span className="text-xs text-text-tertiary">{user.name}</span>
        <span className="text-sm text-text-secondary">{tenant}</span>
        <button
          onClick={onSignOut}
          className="inline-flex h-8 items-center rounded-button border border-border-default bg-card px-3 text-base text-text-primary transition-colors hover:bg-hover"
        >
          サインアウト
        </button>
      </header>

      <div className="flex min-h-0 flex-1">
        <SideMenu items={navItems} />
        <main className="flex-1 overflow-auto">{children}</main>
      </div>

      {/* フッター。システム状態は readyz の結果（App が渡す）。 */}
      <AppFooter statusText={systemStatus ? String(systemStatus) : '確認中…'} ok={systemOk} />
    </div>
  );
}
