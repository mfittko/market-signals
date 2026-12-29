'use client';
import { useEffect, useState } from 'react';
import { chartLink, pairsOf, timeMs, useStoredSettings } from '@/lib/alerts';
import { alertsPage, CardFrame, ruleHistory } from '@/components/ActionCard';
import { PhoneMessages } from '@/components/MoreSettings';
import type { Draft } from '@/lib/chat-stream';
import { conditionText, DELIVERY, firesWhen, localInput, modeText, UNWATCHED } from '@/lib/rule-text';
import { when } from '@/lib/time';

// The values that a change can replace. The cooldown has its own row, because modeText leaves it out for a rule that fires once.
const valuesOf = (r: Draft['new']): [string, string][] => [
  ['Conditions', r.conditions.map(conditionText).join('\nand ')], // one line for each, so that two rules are easy to compare
  ['Mode', r.mode === 'once' ? 'Fires once' : 'Repeats'],
  ['Cooldown', `${r.cooldownBars} bar${r.cooldownBars === 1 ? '' : 's'}`],
  ['Expiry', r.expiresAt && when(r.expiresAt)], // empty while the operator clears the field
];

// The card of a new or a changed alert rule, with an expiry that the operator can edit.
export function RuleDraft({ card: { id, object, old, new: rule, notes, watched }, threadId }: { card: Draft; threadId: string | null }) {
  const [edited, setEdited] = useState<string | null>(null);
  const settings = useStoredSettings();
  // a failed read keeps the last pairs, so the older flag of the card counts only before the first good read
  const [pairs, setPairs] = useState<string[][] | null>(null);
  useEffect(() => { if (settings) setPairs(pairsOf(settings)); }, [settings]);
  const isWatched = pairs ? pairs.some(([i, g]) => i === rule.instrument && g === rule.timeframe) : watched;
  const expiresAt = () => (edited === null ? rule.expiresAt : new Date(edited).toISOString());
  const next = valuesOf({ ...rule, expiresAt: edited ?? rule.expiresAt });
  return (
    <CardFrame id={id} threadId={threadId} expiresAt={expiresAt} name={old ? 'Alert rule change' : 'Alert rule draft'}
      title={old ? 'Change of an alert rule, not saved' : 'Alert rule draft, not saved'} button={old ? 'Change rule' : 'Create'}
      done={(number) => <>Rule {number} is {old ? 'changed' : 'created'} and expires {when(expiresAt())}. See the {alertsPage}.</>}
      unknown={<>Check the {alertsPage}.</>}
      fields={<label>Expiry, at most 30 days ahead<input type="datetime-local" max="9999-12-31T23:59" required value={edited ?? localInput(timeMs(rule.expiresAt))} onChange={(e) => setEdited(e.target.value)} /></label>}>
      {old ? <>
        <div><strong>{object}</strong> {ruleHistory(old)}</div>
        <table className="versions">
          {/* two equal columns beside labels that are as narrow as possible, because a phone has little space */}
          <thead><tr><td /><th scope="col" style={{ width: '50%' }}>Now</th><th scope="col" style={{ width: '50%' }}>New</th></tr></thead>
          <tbody style={{ whiteSpace: 'pre-line' }}>{valuesOf(old).map(([name, now], i) => (
            <tr key={name}><th scope="row" style={{ verticalAlign: 'top', paddingBlock: 9, borderBottom: i === next.length - 1 ? 0 : undefined, textTransform: 'none', letterSpacing: 0 }}>{name}</th><td>{now}</td><td>{next[i][1] === now ? now : <strong>{next[i][1]}</strong>}</td></tr>
          ))}</tbody>
        </table>
        {notes.map((note) => <div key={note} className="muted">{note}</div>)}
      </> : <>
        <div><strong>{object}</strong> {firesWhen(rule)}</div>
        <div>{modeText(rule)}</div>
      </>}
      {!isWatched && <div>{UNWATCHED} <a href={chartLink(rule.instrument, rule.timeframe)} target="_blank" rel="noopener">Watch {rule.instrument} {rule.timeframe}</a></div>}
      {/* the line keeps its height, because it arrives after the conversation scrolled to the buttons */}
      <div style={{ minHeight: '1.5em' }}><PhoneMessages s={settings} target="_blank" /></div>
      <div className="muted">{DELIVERY}</div>
    </CardFrame>
  );
}
