'use client';
import { useEffect, useId, useState, type ReactNode, type Ref } from 'react';
import { modeLabel, type Decision, type Run, type Status } from '@/lib/api';
import { useNow } from '@/lib/live';
import { when } from '@/lib/time';

const STATUS_LABEL: Record<Status, string> = {
  queued: 'Queued', running: 'Running', waiting_for_event: 'Waiting', awaiting_approval: 'Needs approval',
  succeeded: 'Done', failed: 'Failed', cancelled: 'Cancelled', expired: 'Expired',
};

export function StatusPill({ status, cancelRequested, label }: { status: Status; cancelRequested?: boolean; label?: string }) {
  const text = label ?? (cancelRequested && status === 'running' ? 'Cancelling' : STATUS_LABEL[status] ?? status);
  return <span className={`pill s-${status}`}>{text}</span>;
}

type Outcome = Pick<Run, 'status' | 'proposal' | 'validation'>;
// the platform records this hold when the agent gave no usable answer; a model can write the same text into another action
export const isFailSafe = (d?: Decision) => d?.action === 'hold' && !!d.reasoning?.startsWith('fail-safe hold:');
export const noDecision = (r: Outcome) => r.status === 'failed' || r.status === 'expired' || (r.status === 'succeeded' && isFailSafe(r.proposal));
export const isRejected = (r: Outcome) => r.status === 'succeeded' && !isFailSafe(r.proposal) && r.validation?.valid === false;

// The status of a run, but a succeeded run without a usable decision is red instead of a green "Done".
export function RunPill({ run }: { run: Outcome & Partial<Pick<Run, 'cancelRequested'>> }) {
  if (isRejected(run)) return <StatusPill status="failed" label="Rejected" />;
  if (run.status === 'succeeded' && noDecision(run)) return <StatusPill status="failed" label="No decision" />;
  return <StatusPill status={run.status} cancelRequested={run.cancelRequested} />;
}

// comparison is display data: an unknown value shows as a neutral pill
const CMP: Record<string, [string, string]> = {
  agree: ['Agrees with engine', 'c-agree'],
  differ: ['Differs from engine', 'c-pending'],
  pending: ['Not compared', 'c-pending'],
  no_legacy: ['No engine decision', 'c-pending'],
};

export function ComparisonPill({ value, status }: { value: string; status?: Status }) {
  if (status === 'cancelled') return <span className="muted">–</span>;
  const [label, cls] = Object.hasOwn(CMP, value) ? CMP[value] : [value, 'c-pending'];
  return <span className={`pill ${cls}`}>{label}</span>;
}

export function ModeChip({ mode }: { mode?: string }) {
  const title = mode === 'shadow'
    ? 'Shadow mode: agents record what they would do, next to the paper bot. They never place orders on your paper portfolio.'
    : 'The console cannot read the api mode. Check that the control plane is reachable on the Runs page, then reload.';
  return <span className="chip mode" title={title}>{modeLabel(mode)}</span>;
}

export function Card({ title, aside, children, className = '' }: { title?: string; aside?: ReactNode; children: ReactNode; className?: string }) {
  return (
    <section className={`card ${className}`}>
      {(title || aside) && (
        <header className="card-h">
          {title && <h2>{title}</h2>}
          {aside}
        </header>
      )}
      {children}
    </section>
  );
}

export function Stat({ label, value, hint, tone }: { label: string; value: ReactNode; hint?: string; tone?: 'good' | 'warn' | 'bad' }) {
  return (
    <div className={`stat ${tone ?? ''}`}>
      <div className="stat-v">{value}</div>
      <div className="stat-l">{label}</div>
      {hint && <div className="stat-h">{hint}</div>}
    </div>
  );
}

export function ago(iso: string | undefined, now: number): string {
  if (!iso) return '';
  const s = Math.max(0, Math.round((now - new Date(iso).getTime()) / 1000));
  if (s < 5) return 'just now';
  if (s < 60) return `${s}s ago`;
  if (s < 3600) return `${Math.floor(s / 60)}m ago`;
  if (s < 86400) return `${Math.floor(s / 3600)}h ago`;
  return `${Math.floor(s / 86400)}d ago`;
}

export function Ago({ iso }: { iso?: string }) {
  const now = useNow();
  if (!iso) return null;
  return <time dateTime={iso} title={when(iso)}>{ago(iso, now)}</time>;
}

export function Json({ value, max = 40 }: { value: unknown; max?: number }) {
  const text = JSON.stringify(value, null, 2) ?? '';
  const lines = text.split('\n');
  return (
    <details className="json">
      <summary>{lines.length > max ? `${lines.length} lines` : 'JSON'}</summary>
      <pre>{text}</pre>
    </details>
  );
}

// For a focus that moves after a wait, when the operator may use the page beside the panel. It moves only if it is lost, in the
// panel or on the button that opened the panel: while the message field is disabled, the opening leaves the focus there.
export const returnFocus = (target: HTMLElement | null) => {
  if (document.activeElement?.matches('body, #copilot, #copilot *, .copilot-button') ?? true) target?.focus();
};

// The opener focuses itself, because Safari does not focus a clicked button, and calls ref.current.showModal().
// The browser then keeps the focus inside, closes on Escape and returns the focus. The dialog closes before onConfirm runs, so an opener that onConfirm disables gets the focus first.
// With fields the dialog stays open after the confirm, so it can show a refusal, and the caller closes it. While busy, neither Cancel nor Escape closes it.
// Browsers close on a repeated Escape despite preventDefault, so closedby blocks it; onCancel covers browsers without closedby.
export function ConfirmDialog({ ref, title, confirmLabel, onConfirm, children, fields, busy, onClose }: { ref: Ref<HTMLDialogElement>; title: string; confirmLabel: string; onConfirm: () => void; children: ReactNode; fields?: ReactNode; busy?: boolean; onClose?: () => void }) {
  const id = useId();
  return (
    <dialog ref={ref} aria-labelledby={`${id}-title`} aria-describedby={`${id}-text`} onClose={onClose} closedby={busy ? 'none' : undefined} onCancel={(e) => { if (busy) e.preventDefault(); }}>
      <h2 id={`${id}-title`}>{title}</h2>
      <p id={`${id}-text`}>{children}</p>
      {fields}
      <div className="dialog-actions">
        <button type="button" className="ghost" disabled={busy} onClick={(e) => e.currentTarget.closest('dialog')!.close()}>Cancel</button>
        <button type="button" disabled={busy} onClick={(e) => { if (!fields) e.currentTarget.closest('dialog')!.close(); onConfirm(); }}>{confirmLabel}</button>
      </div>
    </dialog>
  );
}

// Centered loading state. It stays blank for 200 ms, so a fast load never flashes text.
export function Loading({ full = false }: { full?: boolean }) {
  const [show, setShow] = useState(false);
  useEffect(() => { const t = setTimeout(() => setShow(true), 200); return () => clearTimeout(t); }, []);
  return <div className={`loading${full ? ' full' : ''}`} role="status" aria-live="polite">{show ? 'Loading…' : ''}</div>;
}
