'use client';
import { useEffect, useRef, useState, type FormEvent, type ReactNode } from 'react';
import { api, type ApiError } from '@/lib/api';
import { chartLink, pairsOf, timeMs, useStoredSettings } from '@/lib/alerts';
import { PhoneMessages } from '@/components/MoreSettings';
import { returnFocus } from '@/components/ui';
import type { Draft } from '@/lib/chat-stream';
import { DELIVERY, firesWhen, localInput, modeText, ruleBody, UNWATCHED } from '@/lib/rule-text';
import { when } from '@/lib/time';

// a new tab, because this link loads the console again, which removes the card
const alertsPage = <a href="/alerts" target="_blank" rel="noopener">Alerts page</a>;

// A rule that chat drafted. Every word comes from the structured draft, and only Create sends it to the api.
export function RuleDraft({ draft: { rule, watched } }: { draft: Draft }) {
  const [edits, setEdits] = useState<Record<string, string>>({});
  const [problem, setProblem] = useState<ReactNode>(null);
  const [created, setCreated] = useState<{ id: number; expiresAt: string } | null>(null);
  const [discarded, setDiscarded] = useState(false);
  const settings = useStoredSettings();
  // a failed read keeps the last pairs, so the older flag of the draft counts only before the first good read
  const [pairs, setPairs] = useState<string[][] | null>(null);
  useEffect(() => { if (settings) setPairs(pairsOf(settings)); }, [settings]);
  const isWatched = pairs ? pairs.some(([i, g]) => i === rule.instrument && g === rule.timeframe) : watched;
  const busy = useRef(false); // a guard instead of disabled buttons, because a disabled button loses the focus
  const status = useRef<HTMLParagraphElement>(null);
  // the clicked button is gone
  useEffect(() => { if (created || discarded) returnFocus(status.current); }, [created, discarded]);
  const buttons = useRef<HTMLDivElement>(null);
  // The message pushes the buttons out of the conversation box. Their scroll margin holds the end of the card.
  useEffect(() => { if (problem) buttons.current?.scrollIntoView({ block: 'nearest' }); }, [problem]);

  const create = async (e: FormEvent) => {
    e.preventDefault();
    if (busy.current) return;
    const body = ruleBody(rule, edits);
    busy.current = true; setProblem(null);
    try {
      const { id } = await api<{ id?: number }>('/alert-rules', { method: 'POST', body: JSON.stringify(body) });
      if (typeof id !== 'number') throw new Error('no rule number');
      setCreated({ id, expiresAt: body.expiresAt });
    } catch (e) {
      const { status, message } = e as ApiError;
      // only a 4xx proves that nothing is stored
      setProblem(status && status >= 400 && status < 500 ? message
        : <>No usable answer arrived, so the rule may be stored. Check the {alertsPage} before the next Create.</>);
    } finally { busy.current = false; }
  };

  if (discarded) return <p ref={status} tabIndex={-1} role="status" className="bubble-t">Draft discarded</p>;
  return (
    <form className="bubble form small" style={{ marginTop: 8, overflowWrap: 'anywhere' }} aria-label="Alert rule draft" onSubmit={create}>
      {created
        ? <p ref={status} tabIndex={-1} role="status" className="msg ok" style={{ margin: 0 }}>Rule {created.id} is created and expires {when(created.expiresAt)}. See the {alertsPage}.</p>
        : <strong>Alert rule draft, not saved</strong>}
      <div><strong>{rule.instrument} {rule.timeframe}</strong> {firesWhen(rule)}</div>
      <div>{modeText(rule)}</div>
      {!isWatched && <div>{UNWATCHED} <a href={chartLink(rule.instrument, rule.timeframe)} target="_blank" rel="noopener">Watch {rule.instrument} {rule.timeframe}</a></div>}
      {/* the line keeps its height, because it arrives after the conversation scrolled to the buttons */}
      <div style={{ minHeight: '1.5em' }}><PhoneMessages s={settings} target="_blank" /></div>
      <div className="muted">{DELIVERY}</div>
      {!created && <>
        {/* a new expiry answers a refusal, which is a string, but the warning that the rule may be stored stays */}
        <label>Expiry, at most 30 days ahead<input type="datetime-local" max="9999-12-31T23:59" required value={edits.expires ?? localInput(timeMs(rule.expiresAt))} onChange={(e) => { setEdits({ expires: e.target.value }); setProblem((p) => (typeof p === 'string' ? null : p)); }} /></label>
        {problem && <p className="msg err" role="alert" style={{ margin: 0 }}>{problem}</p>}
        <div ref={buttons} className="chips" style={{ scrollMarginBottom: 16 }}><button type="submit">Create</button><button type="button" className="ghost" onClick={() => { if (!busy.current) setDiscarded(true); }}>Discard</button></div>
      </>}
    </form>
  );
}
