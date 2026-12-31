'use client';
import Link from 'next/link';
import { useCallback, useEffect, useRef, useState, type FormEvent, type ReactNode } from 'react';
import { api, type ApiError } from '@/lib/api';
import { alertRulesSchema, type AlertRule } from '@/lib/contract';
import { chartLink, pairsOf, RULES_CHANGED, useStoredSettings } from '@/lib/alerts';
import { conditionText, DELIVERY, firesWhen, localInput, modeText, ruleBody, ruleState, THRESHOLD_LABEL, UNWATCHED } from '@/lib/rule-text';
import { timeMs, when } from '@/lib/time';
import { useCopilot } from '@/components/Copilot';
import { PhoneMessages } from '@/components/MoreSettings';
import { Card, ConfirmDialog, Loading } from '@/components/ui';

const message = (e: unknown) => (e instanceof Error ? e.message : String(e));

// The operator's alert rules with their state. A new rule comes from a chat draft or the api, so "Add a rule" opens the copilot.
export function AlertRules() {
  const { show } = useCopilot();
  const settings = useStoredSettings();
  // a failed read keeps the last pairs, so an open list stays open
  const [pairs, setPairs] = useState<string[][] | null>(null);
  useEffect(() => { if (settings) setPairs(pairsOf(settings)); }, [settings]);
  const [rules, setRules] = useState<AlertRule[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [deleted, setDeleted] = useState('');
  const status = useRef<HTMLParagraphElement>(null);
  const latest = useRef(0);
  const load = useCallback(async () => {
    const n = ++latest.current;
    const [list, err] = await api('/alert-rules', undefined, alertRulesSchema).then((r) => [r.rules, null] as const, (e: ApiError) => [null, e.status === 500 && e.body?.error // the console proxy answers a 500 without one while the api is down
      ? 'The rules cannot be loaded. A stored rule that the api cannot read is a possible cause. The api log holds the error. The other alerts still load.'
      : `The rules cannot be loaded: ${message(e)}`] as const);
    if (n === latest.current) { // else a later request owns the list
      if (list) setRules(list);
      setError(err);
    }
    return !err;
  }, []);
  useEffect(() => {
    void load();
    const id = setInterval(() => { if (document.visibilityState === 'visible') void load(); }, 30000);
    addEventListener(RULES_CHANGED, load);
    return () => { clearInterval(id); removeEventListener(RULES_CHANGED, load); };
  }, [load]);
  // the deleted row held the focus
  useEffect(() => { if (deleted) status.current?.focus(); }, [deleted]);
  return (
    <Card title="Alert rules">
      <p className="small muted" style={{ marginTop: 0 }}>
        A rule records its fires and shows the last one here. {DELIVERY} Rules are checked on completed bars only. When the checks are further apart than
        one bar, a bar that opened more than three bars before the check is never evaluated.
      </p>
      <PhoneMessages s={settings} />
      {pairs && <details>
        <summary style={{ cursor: 'pointer' }}>Add a rule</summary>
        <p className="small muted" style={{ margin: 0 }}>Choose a watched instrument. Its chart opens with the copilot. Describe the alert there, then check the draft and create it.</p>
        <div className="chips" style={{ columnGap: 16 }}>{pairs.map(([i, g]) => <Link key={`${i}|${g}`} style={{ lineHeight: '40px' }} href={chartLink(i, g)} onNavigate={show}>{i} {g}</Link>)}</div>
      </details>}
      <p ref={status} tabIndex={-1} role="status" className={deleted ? 'msg ok' : 'sr-only'}>{deleted}</p>
      {error && <p className="msg err" role="alert">{error}{rules && ' The list shows the last loaded rules.'}</p>}
      {!rules ? !error && <Loading /> : rules.length === 0 ? <div className="empty">No alert rules.</div> : (
        <ul style={{ listStyle: 'none', margin: 0, padding: 0 }}>
          {rules.map((r) => <RuleRow key={r.id} rule={r} load={load} onDeleted={() => { setDeleted(`Rule ${r.id} is deleted.`); setRules((now) => now && now.filter((o) => o.id !== r.id)); void load(); }} />)}
        </ul>
      )}
    </Card>
  );
}

const NOT_RELOADED = 'The change is saved, but the list did not reload.';

// Stable, so it scrolls once per message and not on each render.
const reveal = (el: HTMLElement | null) => { el?.scrollIntoView({ block: 'nearest' }); };

function RuleRow({ rule: r, load, onDeleted }: { rule: AlertRule; load: () => Promise<boolean>; onDeleted: () => void }) {
  const [editing, setEditing] = useState(false);
  const [error, setError] = useState<{ text: string; inForm: boolean } | null>(null);
  const busy = useRef(false); // a guard instead of disabled buttons, because a disabled button loses the focus
  const editButton = useRef<HTMLButtonElement>(null);
  const dialog = useRef<HTMLDialogElement>(null);
  const refused = (inForm: boolean) => {
    if (busy.current) setError({ text: 'Another change of this rule was still running, so this action was not done. Try again.', inForm });
    return busy.current;
  };
  const send = async (init: RequestInit, inForm: boolean, done?: () => void) => {
    if (refused(inForm)) return;
    busy.current = true; setError(null);
    try {
      await api(`/alert-rules/${r.id}`, init);
      if (init.method === 'DELETE') onDeleted(); // also when the reload fails, because a second delete answers 404
      else if (await load()) { setError(null); done?.(); }
      else setError({ text: NOT_RELOADED, inForm });
    } catch (e) { setError({ text: message(e), inForm }); }
    finally { busy.current = false; }
  };
  // each loaded list brings a new rule object
  useEffect(() => setError((e) => (e?.text === NOT_RELOADED ? null : e)), [r]);
  const close = () => { setEditing(false); setError(null); editButton.current?.focus(); };
  const { label, cls, note } = ruleState(r);
  const ended = r.state === 'fired' || r.state === 'expired';
  const edit = ended ? 'Use again' : 'Edit';
  const problem = error && <p key={error.text} ref={reveal} className="msg err" role="alert" style={{ gridColumn: '1 / -1', margin: 0 }}>{error.text}</p>;
  return (
    <li className="agent">
      <div style={{ minWidth: 0, overflowWrap: 'anywhere' }}><strong>{r.instrument} {r.timeframe}</strong> {firesWhen(r)}</div>
      <div><span className={`pill ${cls}`}>{label}</span></div>
      <div className="small muted" style={{ gridColumn: '1 / -1' }}>
        Rule {r.id} · {modeText(r)} · {r.lastFire ? <>Last fire: bar of {when(r.lastFire.barTime)}, close {r.lastFire.close}, <span className={r.lastFire.delivery === 'failed' ? 'bad-t' : undefined}>message {r.lastFire.delivery || 'not sent'}</span></> : 'No fire yet'} · {r.state === 'fired' ? 'Ended' : r.state === 'expired' ? 'Expired' : 'Expires'} {when(r.expiresAt)}
        {r.mutedByCopilot && <div>Muted by the copilot</div>}
        {note && <div>{note}{note === UNWATCHED && <> <Link href={chartLink(r.instrument, r.timeframe)}>Watch {r.instrument} {r.timeframe}</Link></>}</div>}
      </div>
      <div className="chips" style={{ gridColumn: '1 / -1' }}>
        <button ref={editButton} type="button" className="ghost" aria-label={`${edit} rule ${r.id}`} aria-expanded={editing} onClick={() => { if (refused(false)) return; if (editing) close(); else { setError(null); setEditing(true); } }}>{edit}</button>
        {/* Unmute of an ended rule removes this button, which held the focus */}
        {(r.muted || !ended) && <button type="button" className="ghost" aria-label={`${r.muted ? 'Unmute' : 'Mute'} rule ${r.id}`} onClick={() => void send({ method: 'PATCH', body: JSON.stringify({ muted: !r.muted }) }, false, () => { if (ended) editButton.current?.focus(); })}>{r.muted ? 'Unmute' : 'Mute'}</button>}
        <button type="button" className="ghost" aria-label={`Delete rule ${r.id}`} onClick={(e) => { e.currentTarget.focus(); dialog.current?.showModal(); }}>Delete</button>
      </div>
      {!error?.inForm && problem}
      {editing && <RuleForm current={r} problem={error?.inForm && problem} onCancel={() => { if (!refused(true)) close(); }} onSave={(body) => void send({ method: 'PUT', body: JSON.stringify(body) }, true, close)} />}
      <ConfirmDialog ref={dialog} title={`Delete rule ${r.id}?`} confirmLabel="Delete" onConfirm={() => void send({ method: 'DELETE' }, false)}>
        This deletes the rule for {r.instrument} {r.timeframe} and its recorded fires. You cannot undo it.
      </ConfirmDialog>
    </li>
  );
}

// The form keeps the rule it opened with, so a refresh of the list changes no field.
function RuleForm({ current, problem, onSave, onCancel }: { current: AlertRule; problem: ReactNode; onSave: (body: ReturnType<typeof ruleBody>) => void; onCancel: () => void }) {
  const [rule] = useState(current);
  // a past expiry is always refused, so the form offers a new one
  const [edits, setEdits] = useState((): Record<string, string> => (timeMs(rule.expiresAt) > Date.now() ? {} : { expires: localInput(Date.now() + 7 * 86400_000) }));
  const field = (key: string, stored: string) => ({ value: edits[key] ?? stored, onChange: (e: { target: { value: string } }) => setEdits({ ...edits, [key]: e.target.value }), required: true });
  const submit = (e: FormEvent) => { e.preventDefault(); onSave(ruleBody(rule, edits)); };
  return (
    <form className="form" style={{ gridColumn: '1 / -1', maxWidth: 480 }} aria-label={`Edit rule ${rule.id}`} onSubmit={submit}>
      {rule.conditions.map((c, i) => (
        <div key={i} className="form">
          {c.level != null && <label>Price level: {conditionText(c)}<input type="number" step="any" {...field(`level${i}`, String(c.level))} /></label>}
          {Object.hasOwn(THRESHOLD_LABEL, c.kind) && <label>{THRESHOLD_LABEL[c.kind]}: {conditionText(c)}<input type="number" step="any" {...field(`threshold${i}`, String(c.threshold))} /></label>}
        </div>
      ))}
      <label>Mode<select {...field('mode', rule.mode)}><option value="once">Fire once</option><option value="repeat">Repeat</option></select></label>
      <label>Cooldown in bars, for Repeat only<input type="number" min={0} step={1} {...field('cooldown', String(rule.cooldownBars))} /></label>
      <label>Expiry, at most 30 days ahead<input type="datetime-local" max="9999-12-31T23:59" {...field('expires', localInput(timeMs(rule.expiresAt)))} /></label>
      <div className="chips"><button type="submit">Save</button><button type="button" className="ghost" onClick={onCancel}>Cancel</button></div>
      {problem}
    </form>
  );
}
