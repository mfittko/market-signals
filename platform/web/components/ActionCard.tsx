'use client';
import { useEffect, useRef, useState, type FormEvent, type ReactNode } from 'react';
import { api, type ApiError } from '@/lib/api';
import { RULES_CHANGED } from '@/lib/alerts';
import { returnFocus } from '@/components/ui';
import type { Action } from '@/lib/chat-stream';
import { firesWhen, modeText } from '@/lib/rule-text';
import { loadSettings } from '@/lib/settings';
import { when } from '@/lib/time';

// a new tab, because this link loads the console again, which removes the card
export const alertsPage = <a href="/alerts" target="_blank" rel="noopener">Alerts page</a>;

type StoredRule = Exclude<Action['old'], string | null>;
export const ruleHistory = (r: StoredRule) => `${r.muted ? 'Muted. ' : ''}${r.lastFire ? `Last fire: bar of ${when(r.lastFire)}. ` : ''}`;
const ruleText = (r: StoredRule) => `${firesWhen(r)} ${modeText(r)}. ${ruleHistory(r)}Expires ${when(r.expiresAt)}.`;

type Frame = {
  id: string; threadId: string | null;
  name: string; // of the card for a screen reader
  title: string; button: string;
  expiresAt?: () => string; // only for an action whose expiry the operator can edit
  setting?: boolean; // the click changes a setting of a pair, which has no number, and an open Settings page shows the settings that this tab holds
  done: (number: number) => ReactNode;
  unknown: ReactNode; // where the operator can check whether the change ran
  children: ReactNode; // what the server read
  fields?: ReactNode; // until the card has a result
};

// A change that waits for the operator. The object, the values and the notes come from the server, and only the click on its button runs it.
export function CardFrame({ id, threadId, name, title, button, expiresAt, setting, done, unknown, children, fields }: Frame) {
  const [problem, setProblem] = useState(''); // nothing is stored, and the card works again
  const [result, setResult] = useState<{ ok: boolean; text: ReactNode } | null>(null); // it ends the card
  const busy = useRef(false); // a guard instead of disabled buttons, because a disabled button loses the focus
  const said = useRef<HTMLParagraphElement>(null);
  useEffect(() => { if (result) returnFocus(said.current); }, [result]); // the clicked button is gone
  const buttons = useRef<HTMLDivElement>(null);
  // The message pushes the buttons out of the conversation box. Their scroll margin holds the end of the card.
  useEffect(() => { if (problem) buttons.current?.scrollIntoView({ block: 'nearest' }); }, [problem]);

  const run = async (e: FormEvent) => {
    e.preventDefault();
    if (busy.current) return;
    busy.current = true; setProblem('');
    try {
      const answer = await api<{ ok?: boolean; id?: number }>('/chat/confirm', { method: 'POST', body: JSON.stringify({ id, threadId, expiresAt: expiresAt?.() }) });
      if (answer.ok !== true || !setting && typeof answer.id !== 'number') throw new Error('no result');
      setResult({ ok: true, text: done(answer.id!) });
    } catch (e) {
      const { status = 0, message } = e as ApiError;
      if (status === 404 || status === 412) setResult({ ok: false, text: message }); // expired, or the state changed
      else if (status >= 400 && status < 500 && status !== 410) setProblem(message);
      else setResult({ ok: false, text: <>The result is unknown. {unknown}</> }); // also after a card that was already used
    } finally { busy.current = false; if (setting) void loadSettings(); else dispatchEvent(new Event(RULES_CHANGED)); }
  };

  return (
    // a new value of a field answers the refusal
    <form className="bubble form small" style={{ marginTop: 8, overflowWrap: 'anywhere' }} aria-label={name} onSubmit={run} onChange={() => setProblem('')}>
      {result ? <p ref={said} tabIndex={-1} role="status" className={`msg ${result.ok ? 'ok' : 'err'}`} style={{ margin: 0 }}>{result.text}</p> : <strong>{title}</strong>}
      {children}
      {!result && <>
        {fields}
        {problem && <p className="msg err" role="alert" style={{ margin: 0 }}>{problem}</p>}
        <div ref={buttons} className="chips" style={{ scrollMarginBottom: 16 }}>
          <button type="submit">{button}</button>
          <button type="button" className="ghost" onClick={() => { if (!busy.current) setResult({ ok: true, text: 'Discarded. Nothing changed.' }); }}>Discard</button>
        </div>
      </>}
    </form>
  );
}

const inSettings = (tab: 'bots' | 'alerts') => <>Check the <a href={`/settings#${tab}`} target="_blank" rel="noopener">Settings page</a>.</>;

// next is the new value of the card, "on" or "off" for a switch
const ACTIONS: Record<Action['action'], (next: string) => Pick<Frame, 'name' | 'title' | 'button' | 'done' | 'unknown' | 'setting'>> = {
  delete_alert_rule: () => ({ name: 'Delete an alert rule', title: 'Delete this alert rule?', button: 'Delete rule', done: () => 'The rule is deleted.', unknown: <>Check the {alertsPage}.</> }),
  save_memory: () => ({ name: 'Save a memory', title: 'Memory, not saved', button: 'Save memory', done: () => 'The memory is saved.', unknown: 'No page lists the memories. Ask the copilot which memories it has.' }),
  switch_bot: (next) => ({ name: `Switch a bot ${next}`, title: `Switch this bot ${next}?`, button: `Switch ${next}`, done: () => `The bot is ${next}.`, unknown: inSettings('bots'), setting: true }),
  switch_pair_messages: (next) => ({
    name: `Switch flip and impulse messages ${next}`, title: `Switch the flip and impulse messages of this pair ${next}?`, button: `Switch ${next}`,
    done: () => `The flip and impulse messages are ${next}.`, unknown: inSettings('alerts'), setting: true,
  }),
};

export function ActionCard({ card, threadId }: { card: Action; threadId: string | null }) {
  return (
    <CardFrame id={card.id} threadId={threadId} {...ACTIONS[card.action](card.new)}>
      <strong>{card.object}</strong>
      <div>Now: {card.old === null ? 'none' : typeof card.old === 'string' ? card.old : ruleText(card.old)}</div>
      <div>New: {card.new}</div>
      {card.notes.map((note, i) => <div key={i} className="muted">{note}</div>)}
    </CardFrame>
  );
}
