import React from 'react';
import { AppLayout, NavItem } from './components/AppLayout';
import { Button, Card, StatusBadge, Toast, ToastType } from './components/ui';

/* Kekkai-AI 軽量Web管理画面。
   認証: APIキーを sessionStorage に置き、同一オリジンの /v1/* を Authorization ヘッダーつきで呼ぶ。
   権限はキーの種類で決まる（承認用キー=一覧・承認・却下、審査用キー=ダッシュボード・取り消し・監査ログ）。 */

// ---- 応答の型（docs/openapi.yaml と同じ形） ----
type Summary = {
  pending: number;
  decisions: Record<string, number>;
  evaluations: number;
  latency_p50_ms: number;
  latency_p99_ms: number;
  reviews_by_status: Record<string, number>;
  notifications: Record<string, number>;
  audit_write_failures: number;
};
type ReviewItem = {
  kind?: string;
  tool?: string;
  decision?: string;
  summary?: string;
  matched_rules?: string[];
};
type Review = {
  review_id: string;
  status: string;
  created_at?: string;
  expires_at?: string;
  decided_at?: string | null;
  decided_by?: string | null;
  context?: { user_id?: string };
  items?: ReviewItem[];
};
type ReviewDetail = Review & {
  reasons?: { rule: string; reason: string }[];
  policy_version?: string;
};
type AuditEvent = {
  seq: number;
  occurred_at: string;
  event_type: string;
  review_id?: string;
  payload: unknown;
  hash: string;
};

type Session = { key: string; role: 'approver' | 'evaluator'; name: string };

// ---- 時刻の表示（API は UTC の RFC3339 で返す。画面では JST に変換して見せる） ----
const jstFormatter = new Intl.DateTimeFormat('ja-JP', {
  timeZone: 'Asia/Tokyo', year: 'numeric', month: '2-digit', day: '2-digit',
  hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false,
});
function fmtJST(iso?: string | null): string {
  if (!iso) return '';
  const d = new Date(iso);
  if (isNaN(d.getTime())) return iso; // 予期しない形式はそのまま出す
  return jstFormatter.format(d).replace(/^(\d{4})\/(\d{2})\/(\d{2})/, '$1-$2-$3') + ' JST';
}

// ---- API 呼び出し（同一オリジン。Authorization ヘッダー。Cookie を使わないため CSRF は成立しない） ----
class ApiError extends Error {
  status: number;
  constructor(status: number, message: string) {
    super(message);
    this.status = status;
  }
}

async function api(session: Session, method: string, path: string, body?: unknown) {
  const opt: RequestInit = { method, headers: { Authorization: 'Bearer ' + session.key } };
  if (body !== undefined) {
    opt.headers = { ...opt.headers, 'Content-Type': 'application/json' };
    opt.body = JSON.stringify(body);
  }
  const resp = await fetch(path, opt);
  if (resp.status === 401) throw new ApiError(401, 'APIキーが無効になりました。サインインし直してください。');
  let data: unknown = null;
  try {
    data = await resp.json();
  } catch {
    /* 本文なし */
  }
  if (!resp.ok) {
    const err = (data as { error?: { code?: string; message?: string } })?.error ?? {};
    throw new ApiError(resp.status, err.message ?? 'HTTP ' + resp.status);
  }
  return data;
}

// キーの権限を確かめる。GET /v1/reviews は承認用キー専用のため、
// 200 なら承認用キー、403 なら審査用キー（権限の種類を教えてくれる）、それ以外は無効。
async function probe(key: string): Promise<Session['role']> {
  const resp = await fetch('/v1/reviews?limit=1', { headers: { Authorization: 'Bearer ' + key } });
  if (resp.status === 200) return 'approver';
  if (resp.status === 403) return 'evaluator';
  throw new ApiError(resp.status, 'APIキーが一致しません。審査用キーか承認用キーを指定してください。');
}

// ---- 表示の小部品 ----

const STATUS_BADGE: Record<string, { status: 'success' | 'warning' | 'error' | 'info'; label: string }> = {
  pending: { status: 'warning', label: '承認待ち' },
  approved: { status: 'success', label: '承認済み' },
  rejected: { status: 'error', label: '却下済み' },
  expired: { status: 'info', label: '期限切れ' },
  cancelled: { status: 'info', label: '取り消し' }
};

function ReviewBadge({ status }: { status: string }) {
  const b = STATUS_BADGE[status] ?? { status: 'info' as const, label: status };
  return <StatusBadge status={b.status} label={b.label} />;
}

const fmt = (n: number) => (Number.isInteger(n) ? String(n) : n.toFixed(1));
const ms = (n: number) => (n < 1 ? n.toFixed(2) : String(Math.round(n))) + ' ms';

// StatRow は、内訳の1行（ラベル左・値右）。「／」での区切りよりも読みやすい。
function StatRow({ label, value, danger }: { label: string; value: string; danger?: boolean }) {
  return (
    <div className="flex items-center justify-between gap-3 py-0.5">
      <span className="text-base text-text-secondary">{label}</span>
      <span className="text-md font-semibold" style={danger ? { color: 'var(--color-error)' } : undefined}>
        {value}
      </span>
    </div>
  );
}

// ---- ログイン画面 ----

function Login({ onSignIn }: { onSignIn: (s: Session) => void }) {
  const [key, setKey] = React.useState('');
  const [name, setName] = React.useState('');
  const [error, setError] = React.useState('');
  const [busy, setBusy] = React.useState(false);

  const submit = async (ev: React.FormEvent) => {
    ev.preventDefault();
    setError('');
    if (!key.trim()) {
      setError('APIキーを入力してください。');
      return;
    }
    setBusy(true);
    try {
      const role = await probe(key.trim());
      onSignIn({ key: key.trim(), role, name: name.trim() });
    } catch (e) {
      setError(e instanceof Error ? e.message : 'サインインできませんでした。');
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="flex min-h-screen items-center justify-center bg-background p-6">
      <div className="w-[420px] max-w-full rounded-large border border-border-default bg-card p-8 shadow-sm">
        <div className="mb-4 flex items-center gap-3.5">
          <span className="flex h-8 w-8 items-center justify-center rounded-card bg-primary text-base font-bold text-white">結</span>
          <span className="text-xl font-semibold text-text-primary">Kekkai-AI</span>
          <span className="h-6 w-px bg-border-default" aria-hidden />
          <span className="text-md font-semibold text-text-secondary">管理画面</span>
        </div>
        <p className="mb-5 text-base text-text-secondary">
          導入時に設定したAPIキーでサインインします。キーはこのタブのあいだだけ保持されます。
        </p>
        <form onSubmit={submit} className="flex flex-col gap-2">
          <label htmlFor="login-key" className="text-base text-text-secondary">APIキー</label>
          <input
            id="login-key"
            type="password"
            autoComplete="off"
            required
            value={key}
            onChange={(e) => setKey(e.target.value)}
            placeholder="KEKKAI_APPROVER_KEY または KEKKAI_API_KEY の値"
            className="h-10 rounded-button border border-border-default bg-card px-3 text-md text-text-primary placeholder:text-text-tertiary focus:outline-none focus:ring-2 focus:ring-border-focus"
          />
          <label htmlFor="login-name" className="text-base text-text-secondary">
            承認者名（承認・却下の記録に使用）
          </label>
          <input
            id="login-name"
            type="text"
            autoComplete="off"
            value={name}
            onChange={(e) => setName(e.target.value)}
            placeholder="例: yamada.taro"
            className="h-10 rounded-button border border-border-default bg-card px-3 text-md text-text-primary placeholder:text-text-tertiary focus:outline-none focus:ring-2 focus:ring-border-focus"
          />
          <div className="mt-3">
            <button
              type="submit"
              disabled={busy}
              className="inline-flex h-10 w-full items-center justify-center rounded-button bg-primary px-5 text-md font-semibold text-white transition-colors hover:bg-primary-hover disabled:opacity-50"
            >
              サインイン
            </button>
          </div>
          {error && (
            <p className="mt-2 rounded-button bg-error-bg px-3 py-2 text-base text-error" role="alert">
              {error}
            </p>
          )}
        </form>
      </div>
    </div>
  );
}

// ---- ダッシュボード（集計は App が 15 秒ごとに更新して渡す） ----

function Dashboard({ snap, error, onReload }: { snap: Summary | null; error: string; onReload: () => void }) {
  if (error) {
    return (
      <div className="flex items-center justify-between gap-3 rounded-card bg-error-bg px-4 py-3 text-md text-error" role="alert">
        <span>{error}</span>
        <Button variant="secondary" onClick={onReload}>
          再読み込み
        </Button>
      </div>
    );
  }
  if (!snap) {
    return (
      <div className="flex flex-col gap-2.5">
        <span className="h-7 rounded-button bg-hover" />
        <span className="h-7 rounded-button bg-hover" />
        <span className="h-7 rounded-button bg-hover" />
      </div>
    );
  }
  const d = snap.decisions ?? {};
  const rs = snap.reviews_by_status ?? {};
  const n = snap.notifications ?? {};
  return (
    <div className="grid grid-cols-[repeat(auto-fill,minmax(240px,1fr))] gap-3">
      <Card>
        <p className="mb-2 text-base text-text-secondary">承認待ち</p>
        <p className="text-2xl font-bold">{fmt(snap.pending)}</p>
      </Card>
      <Card>
        <p className="mb-2 text-base text-text-secondary">審査件数</p>
        <p className="text-2xl font-bold">{fmt(snap.evaluations)}</p>
      </Card>
      <Card>
        <p className="mb-2 text-base text-text-secondary">判定の内訳</p>
        <StatRow label="ALLOW（許可）" value={fmt(d.ALLOW ?? 0)} />
        <StatRow label="BLOCK（遮断）" value={fmt(d.BLOCK ?? 0)} />
        <StatRow label="承認待ち" value={fmt(d.HUMAN_REVIEW ?? 0)} />
      </Card>
      <Card>
        <p className="mb-2 text-base text-text-secondary">処理時間（p50 / p99）</p>
        {snap.evaluations > 0 ? (
          <>
            <StatRow label="p50" value={ms(snap.latency_p50_ms)} />
            <StatRow label="p99" value={ms(snap.latency_p99_ms)} />
          </>
        ) : (
          <p className="m-0 text-md text-text-tertiary">まだ審査がありません</p>
        )}
      </Card>
      <Card>
        <p className="mb-2 text-base text-text-secondary">通知</p>
        <StatRow label="送信" value={fmt(n.sent ?? 0)} />
        <StatRow label="失敗" value={fmt(n.failed ?? 0)} danger={(n.failed ?? 0) > 0} />
      </Card>
      <Card>
        <p className="mb-2 text-base text-text-secondary">監査ログの書き込み失敗</p>
        <p className="text-2xl font-bold" style={snap.audit_write_failures > 0 ? { color: 'var(--color-error)' } : undefined}>
          {fmt(snap.audit_write_failures)}
        </p>
      </Card>
      <Card>
        <p className="mb-2 text-base text-text-secondary">承認レコード（状態ごとの累積）</p>
        <StatRow label="承認待ち" value={fmt(snap.pending)} />
        <StatRow label="承認" value={fmt(rs.approved ?? 0)} />
        <StatRow label="却下" value={fmt(rs.rejected ?? 0)} />
        <StatRow label="期限切れ" value={fmt(rs.expired ?? 0)} />
        <StatRow label="取り消し" value={fmt(rs.cancelled ?? 0)} />
      </Card>
    </div>
  );
}

// ---- 承認待ち・履歴の一覧 ----

const PAGE_SIZE = 10;

// Pager は、テーブル共通のページャー（前へ ／ 範囲（全N件） ／ 次へ）。
// 移動できない方向のボタンは無効化し、ハンドラー内にもガードを置く（二重防御）。
function Pager({
  total,
  offset,
  pageSize,
  hasNext: hasNextProp,
  range,
  onPrev,
  onNext
}: {
  total: number;
  offset: number;
  pageSize: number;
  // hasNext は、API の応答（has_more）を優先したいときに渡す。省略時は件数から計算する。
  hasNext?: boolean;
  // range は、カーソルが数字でない（ID など）ために表示範囲を自分で計算するときに渡す。
  range?: { start: number; end: number };
  onPrev: () => void;
  onNext: () => void;
}) {
  const hasPrev = offset > 0;
  const hasNext = hasNextProp ?? offset + pageSize < total;
  const start = range ? range.start : offset + 1;
  const end = range ? range.end : Math.min(offset + pageSize, total);
  return (
    <div className="mt-3 flex items-center gap-3">
      <Button
        variant="secondary"
        onClick={() => {
          if (!hasPrev) return;
          onPrev();
        }}
        disabled={!hasPrev}
      >
        前へ
      </Button>
      <span className="text-sm text-text-tertiary">
        {total === 0 ? '0件' : `${start}〜${end}件（全${total}件）`}
      </span>
      <Button
        variant="secondary"
        onClick={() => {
          if (!hasNext) return;
          onNext();
        }}
        disabled={!hasNext}
      >
        次へ
      </Button>
    </div>
  );
}

function firstTool(rv: Review): string {
  return rv.items && rv.items.length > 0 && rv.items[0].tool ? String(rv.items[0].tool) : '—';
}

function ReviewTable({
  session,
  status,
  requester,
  tool,
  refreshKey,
  onOpen,
  columns
}: {
  session: Session;
  status: string;
  requester?: string;
  tool?: string;
  refreshKey: number;
  onOpen: (reviewID: string) => void;
  columns: 'pending' | 'history';
}) {
  const [rows, setRows] = React.useState<Review[] | null>(null);
  const [total, setTotal] = React.useState(0);
  const [offset, setOffset] = React.useState(0);
  const [error, setError] = React.useState('');

  React.useEffect(() => {
    setOffset(0);
  }, [status, requester, tool, refreshKey]);

  React.useEffect(() => {
    let alive = true;
    setError('');
    const params = new URLSearchParams({
      status,
      limit: String(PAGE_SIZE),
      offset: String(offset),
      // 表の「対象」列にツール名を出すため、items つきの応答にする（1ページ20件のため応答は十分小さい）。
      include_items: 'true'
    });
    if (requester) params.set('requester', requester);
    if (tool) params.set('tool', tool);
    api(session, 'GET', '/v1/reviews?' + params)
      .then((d) => {
        if (!alive) return;
        const list = (d as { reviews?: Review[] }).reviews ?? [];
        setRows(list);
        setTotal((d as { total?: number }).total ?? 0);
      })
      .catch((e) => {
        if (alive && (e as ApiError).status !== 401) setError(e.message);
      });
    return () => {
      alive = false;
    };
  }, [session, status, requester, tool, offset, refreshKey]);

  if (error) {
    return (
      <div className="rounded-card bg-error-bg px-4 py-3 text-md text-error" role="alert">
        {error}
      </div>
    );
  }
  return (
    <>
      <Card className="!p-0 overflow-hidden">
        <table className="w-full border-collapse">
          <thead>
            <tr className="bg-table-header text-left text-base font-semibold text-text-secondary">
              <th className="whitespace-nowrap border-b border-border-default px-3.5 py-2.5">状態</th>
              <th className="border-b border-border-default px-3.5 py-2.5">承認ID</th>
              <th className="border-b border-border-default px-3.5 py-2.5">対象</th>
              <th className="border-b border-border-default px-3.5 py-2.5">依頼者</th>
              {columns === 'pending' ? (
                <>
                  <th className="border-b border-border-default px-3.5 py-2.5">作成時刻</th>
                  <th className="border-b border-border-default px-3.5 py-2.5">期限</th>
                </>
              ) : (
                <>
                  <th className="border-b border-border-default px-3.5 py-2.5">確定時刻</th>
                  <th className="border-b border-border-default px-3.5 py-2.5">承認者</th>
                </>
              )}
              <th className="border-b border-border-default px-3.5 py-2.5" />
            </tr>
          </thead>
          <tbody>
            {(rows ?? []).map((rv) => (
              <tr key={rv.review_id} className="h-12 cursor-pointer hover:bg-background" onClick={() => onOpen(rv.review_id)}>
                <td className="border-b border-border-light px-3.5 py-2.5 align-top">
                  <ReviewBadge status={rv.status} />
                </td>
                <td className="border-b border-border-light px-3.5 py-2.5 font-mono text-sm align-top">{rv.review_id}</td>
                <td className="border-b border-border-light px-3.5 py-2.5 align-top">{firstTool(rv)}</td>
                <td className="border-b border-border-light px-3.5 py-2.5 align-top">{rv.context?.user_id ?? '—'}</td>
                {columns === 'pending' ? (
                  <>
                    <td className="border-b border-border-light px-3.5 py-2.5 text-sm text-text-tertiary align-top">{fmtJST(rv.created_at)}</td>
                    <td className="border-b border-border-light px-3.5 py-2.5 text-sm text-text-tertiary align-top">{fmtJST(rv.expires_at)}</td>
                  </>
                ) : (
                  <>
                    <td className="border-b border-border-light px-3.5 py-2.5 text-sm text-text-tertiary align-top">{fmtJST(rv.decided_at)}</td>
                    <td className="border-b border-border-light px-3.5 py-2.5 align-top">{rv.decided_by ?? '—'}</td>
                  </>
                )}
                <td className="border-b border-border-light px-3.5 py-2.5 text-sm text-text-tertiary align-top">詳細</td>
              </tr>
            ))}
          </tbody>
        </table>
        {rows !== null && rows.length === 0 && (
          <div className="p-12 text-center text-md text-text-tertiary">該当する承認レコードはありません。</div>
        )}
        {rows === null && (
          <div className="flex flex-col gap-2.5 p-4">
            <span className="h-7 rounded-button bg-hover" />
            <span className="h-7 rounded-button bg-hover" />
          </div>
        )}
      </Card>
      <Pager
        total={total}
        offset={offset}
        pageSize={PAGE_SIZE}
        onPrev={() => setOffset(Math.max(0, offset - PAGE_SIZE))}
        onNext={() => setOffset(offset + PAGE_SIZE)}
      />
    </>
  );
}

// ---- 監査ログ ----

function AuditView({ session, refreshKey }: { session: Session; refreshKey: number }) {
  // 1ページ10件。読み始めの位置（seq）を積み重ねており、「前へ」で1ページ戻れる。
  const [events, setEvents] = React.useState<AuditEvent[] | null>(null);
  const [cursors, setCursors] = React.useState<number[]>([0]);
  const [nextAfter, setNextAfter] = React.useState(0);
  const [hasMore, setHasMore] = React.useState(false);
  const [total, setTotal] = React.useState(0);
  const [error, setError] = React.useState('');
  const after = cursors[cursors.length - 1];

  React.useEffect(() => {
    let alive = true;
    setError('');
    api(session, 'GET', '/v1/audit?after=' + after + '&limit=10')
      .then((d) => {
        if (!alive) return;
        const v = d as { events?: AuditEvent[]; next_after?: number; has_more?: boolean; total?: number };
        setEvents(v.events ?? []);
        setNextAfter(v.next_after ?? after);
        setHasMore(v.has_more ?? false);
        setTotal(v.total ?? 0);
      })
      .catch((e) => {
        if (alive && (e as ApiError).status !== 401) setError(e.message);
      });
    return () => {
      alive = false;
    };
  }, [session, after, refreshKey]);

  if (error) {
    return (
      <div className="rounded-card bg-error-bg px-4 py-3 text-md text-error" role="alert">
        {error}
      </div>
    );
  }
  return (
    <>
      <Card className="!p-0 overflow-hidden">
        <table className="w-full border-collapse">
          <thead>
            <tr className="bg-table-header text-left text-base font-semibold text-text-secondary">
              <th className="border-b border-border-default px-3.5 py-2.5">#</th>
              <th className="border-b border-border-default px-3.5 py-2.5">時刻</th>
              <th className="border-b border-border-default px-3.5 py-2.5">種別</th>
              <th className="border-b border-border-default px-3.5 py-2.5">承認ID</th>
              <th className="border-b border-border-default px-3.5 py-2.5">内容</th>
            </tr>
          </thead>
          <tbody>
            {(events ?? []).map((ev) => (
              <tr key={ev.seq} className="hover:bg-background">
                <td className="border-b border-border-light px-3.5 py-2.5 font-mono text-sm text-text-tertiary">{ev.seq}</td>
                <td className="border-b border-border-light px-3.5 py-2.5 font-mono text-sm text-text-tertiary">{fmtJST(ev.occurred_at)}</td>
                <td className="border-b border-border-light px-3.5 py-2.5 font-mono text-md">{ev.event_type}</td>
                <td className="border-b border-border-light px-3.5 py-2.5 font-mono text-sm text-text-tertiary">{ev.review_id ?? ''}</td>
                <td className="border-b border-border-light px-3.5 py-2.5">
                  <pre className="m-0 whitespace-pre-wrap break-all rounded-button bg-hover px-3 py-2.5 text-sm">{JSON.stringify(ev.payload)}</pre>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
        {events !== null && events.length === 0 && (
          <div className="p-12 text-center text-md text-text-tertiary">監査イベントはまだありません。</div>
        )}
        {events === null && (
          <div className="flex flex-col gap-2.5 p-4">
            <span className="h-7 rounded-button bg-hover" />
            <span className="h-7 rounded-button bg-hover" />
          </div>
        )}
      </Card>
      <Pager
        total={total}
        offset={after}
        pageSize={10}
        hasNext={hasMore}
        onPrev={() => setCursors((s) => (s.length > 1 ? s.slice(0, -1) : s))}
        onNext={() => setCursors((s) => [...s, nextAfter])}
      />
    </>
  );
}

// ---- 判定一覧 ----

type EvaluationEntry = {
  evaluation_id: string;
  decision: string;
  phase: string;
  degraded: boolean;
  items?: { kind?: string; tool?: string; decision?: string; summary?: string; matched_rules?: string[] }[];
  reasons?: { rule: string; reason: string }[];
  review_id?: string;
  policy_version?: string;
  request_hash?: string;
  created_at: string;
  latency_ms: number;
};

// 判定のバッジ。ALLOW は緑、BLOCK は赤、承認待ちは黄色（StatusBadge は承認レコードの状態用なので別に置く）。
function DecisionBadge({ decision }: { decision: string }) {
  const cls =
    decision === 'ALLOW'
      ? 'bg-success-bg text-success'
      : decision === 'BLOCK'
        ? 'bg-error-bg text-error'
        : 'bg-warning-bg text-warning';
  const label = decision === 'HUMAN_REVIEW' ? '承認待ち' : decision;
  return <span className={`inline-block rounded-full px-2.5 py-0.5 text-sm font-medium ${cls}`}>{label}</span>;
}

function EvaluationsView({ session, refreshKey }: { session: Session; refreshKey: number }) {
  // 1ページ10件。カーソル（evaluation_id）を積み重ねており、「前へ」で1ページ戻れる。
  const pageSize = 10;
  const [decision, setDecision] = React.useState('');
  const [applied, setApplied] = React.useState('');
  const [rows, setRows] = React.useState<EvaluationEntry[] | null>(null);
  const [cursors, setCursors] = React.useState<string[]>(['']);
  const [hasMore, setHasMore] = React.useState(false);
  const [total, setTotal] = React.useState(0);
  const [error, setError] = React.useState('');
  const [detail, setDetail] = React.useState<EvaluationEntry | null>(null);
  const after = cursors[cursors.length - 1];

  React.useEffect(() => {
    let alive = true;
    setError('');
    const q = new URLSearchParams({ after, limit: String(pageSize) });
    if (applied) q.set('decision', applied);
    api(session, 'GET', '/v1/evaluations?' + q.toString())
      .then((d) => {
        if (!alive) return;
        const v = d as { evaluations?: EvaluationEntry[]; next_after?: string; has_more?: boolean; total?: number };
        setRows(v.evaluations ?? []);
        setHasMore(v.has_more ?? false);
        setTotal(v.total ?? 0);
      })
      .catch((e) => {
        if (alive && (e as ApiError).status !== 401) setError(e.message);
      });
    return () => {
      alive = false;
    };
  }, [session, after, applied, refreshKey]);

  if (error) {
    return (
      <div className="rounded-card bg-error-bg px-4 py-3 text-md text-error" role="alert">
        {error}
      </div>
    );
  }
  const start = (cursors.length - 1) * pageSize + 1;
  const end = start - 1 + (rows?.length ?? 0);
  return (
    <>
      <div className="mb-3 flex flex-wrap gap-2">
        <select
          value={decision}
          onChange={(e) => {
            setDecision(e.target.value);
            setApplied(e.target.value);
            setCursors(['']);
          }}
          className="h-10 rounded-button border border-border-default bg-card px-2 text-md text-text-primary"
        >
          <option value="">すべての判定</option>
          <option value="ALLOW">ALLOW（許可）</option>
          <option value="BLOCK">BLOCK（遮断）</option>
          <option value="HUMAN_REVIEW">承認待ち</option>
        </select>
      </div>
      <Card className="!p-0 overflow-hidden">
        <table className="w-full border-collapse">
          <thead>
            <tr className="bg-table-header text-left text-base font-semibold text-text-secondary">
              <th className="border-b border-border-default px-3.5 py-2.5">時刻</th>
              <th className="border-b border-border-default px-3.5 py-2.5">判定</th>
              <th className="border-b border-border-default px-3.5 py-2.5">タイミング</th>
              <th className="border-b border-border-default px-3.5 py-2.5">該当ルール</th>
              <th className="border-b border-border-default px-3.5 py-2.5">処理時間</th>
              <th className="border-b border-border-default px-3.5 py-2.5" />
            </tr>
          </thead>
          <tbody>
            {(rows ?? []).map((ev) => {
              const rules = Array.from(new Set((ev.items ?? []).flatMap((it) => it.matched_rules ?? [])));
              return (
                <tr key={ev.evaluation_id} className="h-12 cursor-pointer hover:bg-background" onClick={() => setDetail(ev)}>
                  <td className="border-b border-border-light px-3.5 py-2.5 text-sm text-text-tertiary align-top">{fmtJST(ev.created_at)}</td>
                  <td className="border-b border-border-light px-3.5 py-2.5 align-top">
                    <DecisionBadge decision={ev.decision} />
                  </td>
                  <td className="border-b border-border-light px-3.5 py-2.5 text-sm text-text-tertiary align-top">
                    {ev.phase === 'pre_llm' ? 'LLMの前' : 'LLMの後'}
                  </td>
                  <td className="border-b border-border-light px-3.5 py-2.5 font-mono text-sm align-top">{rules.join(', ') || '—'}</td>
                  <td className="border-b border-border-light px-3.5 py-2.5 font-mono text-sm text-text-tertiary align-top">
                    {ev.latency_ms >= 1 ? `${Math.round(ev.latency_ms)} ms` : `${ev.latency_ms.toFixed(2)} ms`}
                  </td>
                  <td className="border-b border-border-light px-3.5 py-2.5 text-sm text-text-tertiary align-top">詳細</td>
                </tr>
              );
            })}
          </tbody>
        </table>
        {rows !== null && rows.length === 0 && (
          <div className="p-12 text-center text-md text-text-tertiary">該当する審査の記録はありません。</div>
        )}
        {rows === null && (
          <div className="flex flex-col gap-2.5 p-4">
            <span className="h-7 rounded-button bg-hover" />
            <span className="h-7 rounded-button bg-hover" />
          </div>
        )}
      </Card>
      <Pager
        total={total}
        offset={cursors.length - 1}
        pageSize={pageSize}
        hasNext={hasMore}
        range={{ start, end }}
        onPrev={() => setCursors((s) => (s.length > 1 ? s.slice(0, -1) : s))}
        onNext={() => setCursors((s) => [...s, after])}
      />
      {detail && <EvaluationModal entry={detail} onClose={() => setDetail(null)} />}
    </>
  );
}

// 判定1件の詳細モーダル。items（マスク済みの要約）と理由文を表示する。
function EvaluationModal({ entry, onClose }: { entry: EvaluationEntry; onClose: () => void }) {
  return (
    <div className="fixed inset-0 z-40 flex items-center justify-center bg-black/40 px-4" onClick={onClose}>
      <div
        className="max-h-[85vh] w-full max-w-[760px] overflow-y-auto rounded-card bg-card p-5 shadow-lg"
        onClick={(e) => e.stopPropagation()}
      >
        <div className="mb-3 flex items-start justify-between gap-3">
          <h2 className="m-0 break-all text-lg font-semibold text-text-primary">{entry.evaluation_id}</h2>
          <button onClick={onClose} className="border-0 bg-transparent p-0 text-xl text-text-tertiary" aria-label="閉じる">
            ×
          </button>
        </div>
        <dl className="mb-4 grid grid-cols-[140px_1fr] gap-x-4 gap-y-2">
          <dt className="text-base text-text-secondary">判定</dt>
          <dd className="m-0 text-md">
            <DecisionBadge decision={entry.decision} />
          </dd>
          <dt className="text-base text-text-secondary">タイミング</dt>
          <dd className="m-0 text-md">{entry.phase === 'pre_llm' ? 'LLMの前' : 'LLMの後'}</dd>
          <dt className="text-base text-text-secondary">時刻</dt>
          <dd className="m-0 text-md">{fmtJST(entry.created_at)}</dd>
          <dt className="text-base text-text-secondary">処理時間</dt>
          <dd className="m-0 text-md">{entry.latency_ms >= 1 ? `${Math.round(entry.latency_ms)} ms` : `${entry.latency_ms.toFixed(2)} ms`}</dd>
          <dt className="text-base text-text-secondary">ポリシー</dt>
          <dd className="m-0 font-mono text-md">{entry.policy_version ?? ''}</dd>
          {entry.review_id && (
            <>
              <dt className="text-base text-text-secondary">承認ID</dt>
              <dd className="m-0 font-mono text-md">{entry.review_id}</dd>
            </>
          )}
          {entry.degraded && (
            <>
              <dt className="text-base text-text-secondary">注意</dt>
              <dd className="m-0 text-md text-error">意味判定を完了できませんでした（フォールバック）</dd>
            </>
          )}
        </dl>
        {entry.reasons && entry.reasons.length > 0 && (
          <>
            <h3 className="mb-2 text-lg font-medium text-text-primary">理由</h3>
            {entry.reasons.map((rr, i) => (
              <p key={i} className="m-0 mb-1 text-md">
                • {rr.reason} <span className="font-mono text-sm text-text-tertiary">({rr.rule})</span>
              </p>
            ))}
          </>
        )}
        {entry.items && entry.items.length > 0 && (
          <>
            <h3 className="mb-2 mt-4 text-lg font-medium text-text-primary">項目（要約は個人情報をマスク済みです）</h3>
            {entry.items.map((it, i) => (
              <div key={i} className="mb-3 rounded-card border border-border-light p-3">
                <h4 className="m-0 mb-1 text-md font-semibold text-text-primary">
                  {it.tool ?? it.kind ?? ''} — {it.decision ?? ''}
                </h4>
                {it.summary && (
                  <div className="rounded-button bg-hover px-3 py-2 text-sm">
                    {it.summary.split(' / ').map((seg, j) => (
                      <div key={j} className="break-all py-0.5">{seg}</div>
                    ))}
                  </div>
                )}
                {it.matched_rules && it.matched_rules.length > 0 && (
                  <p className="m-0 mt-1 text-sm text-text-tertiary">一致したルール: {it.matched_rules.join(', ')}</p>
                )}
              </div>
            ))}
          </>
        )}
      </div>
    </div>
  );
}

// ---- 詳細モーダル ----

function DetailModal({
  session,
  reviewID,
  onClose,
  onDecided
}: {
  session: Session;
  reviewID: string;
  onClose: () => void;
  onDecided: () => void;
}) {
  const [rv, setRv] = React.useState<ReviewDetail | null>(null);
  const [error, setError] = React.useState('');
  const [comment, setComment] = React.useState('');

  React.useEffect(() => {
    let alive = true;
    api(session, 'GET', '/v1/reviews/' + encodeURIComponent(reviewID))
      .then((d) => {
        if (alive) setRv(d as ReviewDetail);
      })
      .catch((e) => {
        if (alive) setError(e.message);
      });
    return () => {
      alive = false;
    };
  }, [session, reviewID]);

  const decide = async (approve: boolean) => {
    try {
      await api(session, 'POST', '/v1/reviews/' + encodeURIComponent(reviewID) + (approve ? '/approve' : '/reject'), {
        approver: session.name || 'unknown',
        comment
      });
      onDecided();
      onClose();
    } catch (e) {
      setError(e instanceof Error ? e.message : '確定できませんでした。');
    }
  };
  const cancel = async () => {
    try {
      await api(session, 'POST', '/v1/reviews/' + encodeURIComponent(reviewID) + '/cancel', {});
      onDecided();
      onClose();
    } catch (e) {
      setError(e instanceof Error ? e.message : '取り消せませんでした。');
    }
  };

  return (
    <div className="fixed inset-0 z-40 flex items-center justify-center bg-[rgba(26,26,26,0.4)] p-6" onClick={onClose}>
      <div
        className="max-h-[85vh] w-[720px] max-w-full overflow-auto rounded-modal bg-card shadow-lg"
        onClick={(e) => e.stopPropagation()}
        role="dialog"
        aria-modal="true"
      >
        <div className="sticky top-0 flex items-center justify-between border-b border-border-light bg-card px-5 py-4">
          <h2 className="m-0 text-xl font-semibold text-text-primary">{reviewID}</h2>
          <button onClick={onClose} className="text-2xl leading-none text-text-tertiary" aria-label="閉じる">
            ×
          </button>
        </div>
        <div className="px-5 py-4">
          {error && (
            <div className="rounded-card bg-error-bg px-4 py-3 text-md text-error" role="alert">
              {error}
            </div>
          )}
          {!rv && !error && (
            <div className="flex flex-col gap-2.5">
              <span className="h-6 rounded-button bg-hover" />
              <span className="h-6 rounded-button bg-hover" />
            </div>
          )}
          {rv && (
            <>
              <dl className="mb-4 grid grid-cols-[140px_1fr] gap-x-4 gap-y-2">
                <dt className="text-base text-text-secondary">状態</dt>
                <dd className="m-0 text-md">
                  <ReviewBadge status={rv.status} />
                </dd>
                <dt className="text-base text-text-secondary">作成時刻</dt>
                <dd className="m-0 text-md">{fmtJST(rv.created_at)}</dd>
                <dt className="text-base text-text-secondary">期限</dt>
                <dd className="m-0 text-md">{fmtJST(rv.expires_at)}</dd>
                <dt className="text-base text-text-secondary">依頼者</dt>
                <dd className="m-0 text-md">{rv.context?.user_id ?? '—'}</dd>
                <dt className="text-base text-text-secondary">ポリシー</dt>
                <dd className="m-0 font-mono text-md">{rv.policy_version ?? ''}</dd>
                <dt className="text-base text-text-secondary">承認者</dt>
                <dd className="m-0 text-md">{rv.decided_by ?? '—'}</dd>
              </dl>
              {rv.reasons && rv.reasons.length > 0 && (
                <>
                  <h3 className="mb-2 text-lg font-medium text-text-primary">理由</h3>
                  {rv.reasons.map((rr, i) => (
                    <p key={i} className="m-0 mb-1 text-md">
                      • {rr.reason} <span className="font-mono text-sm text-text-tertiary">({rr.rule})</span>
                    </p>
                  ))}
                </>
              )}
              {rv.items && rv.items.length > 0 && (
                <>
                  <h3 className="mb-2 text-lg font-medium text-text-primary">
                    項目（要約は個人情報をマスク済み。内容は照会 API の応答そのものです）
                  </h3>
                  {rv.items.map((it, i) => (
                    <div key={i} className="mb-3 rounded-card border border-border-light p-3">
                      <h4 className="m-0 mb-2 text-lg font-medium">
                        {it.tool ?? it.kind ?? ''}
                        {it.tool && it.kind && it.tool !== it.kind && (
                          <span className="text-sm font-normal text-text-tertiary">（{it.kind}）</span>
                        )}
                        {' — '}
                        {it.decision ?? ''}
                      </h4>
                      {it.summary && (
                        <div className="rounded-button bg-hover px-3 py-2 text-sm">
                          {/* 要約は「ラベル: 値」を「 / 」で繋いだ形（本体が生成）。区切りごとに行に分けて出す。 */}
                          {it.summary.split(' / ').map((seg, j) => {
                            const idx = seg.indexOf(': ');
                            const label = idx > 0 ? seg.slice(0, idx) : seg;
                            const value = idx > 0 ? seg.slice(idx + 2) : '';
                            return value ? (
                              <div key={j} className="flex items-start justify-between gap-3 py-0.5">
                                <span className="text-text-secondary">{label}</span>
                                <span className="break-all text-right">{value}</span>
                              </div>
                            ) : (
                              <div key={j} className="break-all py-0.5">{seg}</div>
                            );
                          })}
                        </div>
                      )}
                      {it.matched_rules && it.matched_rules.length > 0 && (
                        <p className="m-0 mt-1 text-sm text-text-tertiary">一致したルール: {it.matched_rules.join(', ')}</p>
                      )}
                    </div>
                  ))}
                </>
              )}
              {rv.status === 'pending' && session.role === 'approver' && (
                <textarea
                  value={comment}
                  onChange={(e) => setComment(e.target.value)}
                  placeholder="コメント（任意。承認レコードに残ります）"
                  className="mb-3 h-16 w-full resize-y rounded-button border border-border-default bg-card px-3 py-2 text-md text-text-primary placeholder:text-text-tertiary focus:outline-none focus:ring-2 focus:ring-border-focus"
                />
              )}
            </>
          )}
        </div>
        {rv && rv.status === 'pending' && (
          <div className="flex justify-end gap-2 px-5 pb-5">
            {session.role === 'approver' ? (
              <>
                <Button onClick={() => decide(true)}>承認</Button>
                <Button variant="danger" onClick={() => decide(false)}>
                  却下
                </Button>
              </>
            ) : (
              <>
                <Button variant="danger" onClick={cancel}>
                  取り消し
                </Button>
                <span className="self-center text-sm text-text-tertiary">承認・却下には承認用キーでサインインしてください。</span>
              </>
            )}
          </div>
        )}
      </div>
    </div>
  );
}

// ---- アプリ本体 ----

const VIEW_TITLES: Record<string, string> = { dashboard: 'ダッシュボード', pending: '承認待ち', history: '履歴', evaluations: '判定一覧', audit: '監査ログ' };

function sessionFromStorage(): Session | null {
  try {
    const saved = JSON.parse(sessionStorage.getItem('kekkai-admin') ?? 'null') as Session | null;
    if (saved && saved.key) return saved;
  } catch {
    /* 壊れていたらログインからやり直す */
  }
  return null;
}

export function App() {
  const [session, setSession] = React.useState<Session | null>(sessionFromStorage);
  const [view, setView] = React.useState<string>(() => location.hash.replace('#', '') || 'dashboard');
  const [toasts, setToasts] = React.useState<{ id: number; type: ToastType; title: string; description?: string }[]>([]);
  const [refreshKey, setRefreshKey] = React.useState(0);
  const [detail, setDetail] = React.useState('');
  const [systemStatus, setSystemStatus] = React.useState('確認中…');
  const [systemOk, setSystemOk] = React.useState(false);
  const [pendingCount, setPendingCount] = React.useState<number | null>(null);
  const [summary, setSummary] = React.useState<Summary | null>(null);
  const [summaryError, setSummaryError] = React.useState('');

  const toastId = React.useRef(0);
  const toast = (type: ToastType, title: string, description?: string) => {
    toastId.current += 1;
    const id = toastId.current;
    setToasts((t) => [...t, { id, type, title, description }]);
  };

  const refresh = () => setRefreshKey((k) => k + 1);

  // システム状態（フッター左）と、集計（ダッシュボードとサイドバーの承認待ちバッジ）。
  // 集計は 15 秒ごとに更新する。
  React.useEffect(() => {
    if (!session) return;
    fetch('/readyz')
      .then((r) => {
        const ok = r.status === 200;
        setSystemOk(ok);
        setSystemStatus(ok ? '稼働中' : '準備中');
      })
      .catch(() => {
        setSystemOk(false);
        setSystemStatus('応答なし');
      });
    const loadSummary = () => {
      api(session, 'GET', '/v1/summary')
        .then((d) => {
          const s = d as Summary;
          setSummary(s);
          setPendingCount(s.pending);
          setSummaryError('');
        })
        .catch((e) => {
          if ((e as ApiError).status !== 401) setSummaryError(e.message);
        });
    };
    loadSummary();
    const t = setInterval(loadSummary, 15000);
    return () => clearInterval(t);
  }, [session, refreshKey]);

  React.useEffect(() => {
    const onHash = () => setView(location.hash.replace('#', '') || 'dashboard');
    window.addEventListener('hashchange', onHash);
    return () => window.removeEventListener('hashchange', onHash);
  }, []);

  const signOut = () => {
    sessionStorage.removeItem('kekkai-admin');
    setSession(null);
  };

  if (!session) {
    return (
      <Login
        onSignIn={(s) => {
          sessionStorage.setItem('kekkai-admin', JSON.stringify(s));
          setSession(s);
          setView('dashboard');
          toast('success', 'サインインしました', s.role === 'approver' ? '承認用キー' : '審査用キー');
        }}
      />
    );
  }

  const navItems: NavItem[] = [
    { key: 'dashboard', label: 'ダッシュボード', active: view === 'dashboard' },
    { key: 'pending', label: '承認待ち', active: view === 'pending', count: pendingCount ?? 0 },
    { key: 'history', label: '履歴', active: view === 'history' },
    { key: 'evaluations', label: '判定一覧', active: view === 'evaluations' },
    { key: 'audit', label: '監査ログ', active: view === 'audit' }
  ];

  return (
    <AppLayout
      screenTitle={VIEW_TITLES[view] ?? view}
      navItems={navItems}
      user={{ name: session.name || (session.role === 'approver' ? '承認者' : '運用者'), role: session.role === 'approver' ? '承認用キー' : '審査用キー' }}
      systemStatus={systemStatus}
      systemOk={systemOk}
      onSignOut={signOut}
    >
      <div className="mx-auto max-w-[1100px] px-6 py-5">
        {view === 'dashboard' && (
          <>
            <h1 className="mb-4 text-2xl font-semibold text-text-primary">ダッシュボード</h1>
            <p className="mb-4 text-base text-text-secondary">審査の件数と、承認待ちの状況をまとめて表示します。</p>
            <Dashboard snap={summary} error={summaryError} onReload={refresh} />
          </>
        )}
        {view === 'pending' && (
          <>
            <h1 className="mb-4 text-2xl font-semibold text-text-primary">承認待ち</h1>
            <p className="mb-4 text-base text-text-secondary">承認が必要な操作の一覧です。行を選ぶと内容を確認して、承認・却下ができます。</p>
            <PendingFilters session={session} refreshKey={refreshKey} onOpen={setDetail} />
          </>
        )}
        {view === 'history' && (
          <>
            <h1 className="mb-4 text-2xl font-semibold text-text-primary">履歴</h1>
            <p className="mb-4 text-base text-text-secondary">確定した承認レコードの履歴です。</p>
            <HistoryView session={session} refreshKey={refreshKey} onOpen={setDetail} />
          </>
        )}
        {view === 'audit' && (
          <>
            <h1 className="mb-2 text-2xl font-semibold text-text-primary">監査ログ</h1>
            <p className="mb-4 text-base text-text-secondary">すべての操作の記録です。古いものから順に表示し、原文は保存しません。</p>
            <AuditView session={session} refreshKey={refreshKey} />
          </>
        )}
        {view === 'evaluations' && (
          <>
            <h1 className="mb-2 text-2xl font-semibold text-text-primary">判定一覧</h1>
            <p className="mb-4 text-base text-text-secondary">すべての審査の結果の一覧です。判定で絞り込め、行を選ぶと該当ルールなどの詳細を確認できます。</p>
            <EvaluationsView session={session} refreshKey={refreshKey} />
          </>
        )}
        {view !== 'dashboard' && view !== 'pending' && view !== 'history' && view !== 'evaluations' && view !== 'audit' && (
          <Dashboard snap={summary} error={summaryError} onReload={refresh} />
        )}
      </div>

      {detail && (
        <DetailModal
          session={session}
          reviewID={detail}
          onClose={() => setDetail('')}
          onDecided={() => {
            refresh();
            toast('success', '承認レコードを更新しました');
          }}
        />
      )}

      <div className="fixed right-5 top-20 z-50 flex flex-col gap-2">
        {toasts.map((t) => (
          <Toast key={t.id} type={t.type} title={t.title} description={t.description} onClose={() => setToasts((x) => x.filter((x2) => x2.id !== t.id))} />
        ))}
      </div>
    </AppLayout>
  );
}

// ---- 承認待ちの絞り込み ----

function PendingFilters({
  session,
  refreshKey,
  onOpen
}: {
  session: Session;
  refreshKey: number;
  onOpen: (reviewID: string) => void;
}) {
  const [status, setStatus] = React.useState('pending');
  const [requester, setRequester] = React.useState('');
  const [tool, setTool] = React.useState('');
  const [applied, setApplied] = React.useState({ status: 'pending', requester: '', tool: '' });
  return (
    <>
      <div className="mb-3 flex flex-wrap gap-2">
        <select
          value={status}
          onChange={(e) => setStatus(e.target.value)}
          className="h-10 rounded-button border border-border-default bg-card px-2 text-md text-text-primary"
        >
          <option value="pending">承認待ち</option>
          <option value="approved">承認済み</option>
          <option value="rejected">却下済み</option>
        </select>
        <input
          value={requester}
          onChange={(e) => setRequester(e.target.value)}
          placeholder="依頼者で絞り込み"
          autoComplete="off"
          className="h-10 rounded-button border border-border-default bg-card px-3 text-md text-text-primary placeholder:text-text-tertiary"
        />
        <input
          value={tool}
          onChange={(e) => setTool(e.target.value)}
          placeholder="ツール名で絞り込み"
          autoComplete="off"
          className="h-10 rounded-button border border-border-default bg-card px-3 text-md text-text-primary placeholder:text-text-tertiary"
        />
        <Button variant="secondary" onClick={() => setApplied({ status, requester: requester.trim(), tool: tool.trim() })}>
          絞り込む
        </Button>
      </div>
      <ReviewTable
        session={session}
        status={applied.status}
        requester={applied.requester}
        tool={applied.tool}
        refreshKey={refreshKey}
        onOpen={onOpen}
        columns="pending"
      />
    </>
  );
}

function HistoryView({
  session,
  refreshKey,
  onOpen
}: {
  session: Session;
  refreshKey: number;
  onOpen: (reviewID: string) => void;
}) {
  const [status, setStatus] = React.useState('approved');
  return (
    <>
      <div className="mb-3 flex flex-wrap gap-2">
        <select
          value={status}
          onChange={(e) => setStatus(e.target.value)}
          className="h-10 rounded-button border border-border-default bg-card px-2 text-md text-text-primary"
        >
          <option value="approved">承認済み</option>
          <option value="rejected">却下済み</option>
          <option value="expired">期限切れ</option>
          <option value="cancelled">取り消し</option>
          <option value="all">すべて</option>
        </select>
      </div>
      <ReviewTable session={session} status={status} refreshKey={refreshKey} onOpen={onOpen} columns="history" />
    </>
  );
}
