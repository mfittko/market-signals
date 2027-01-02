'use client';
import Link from 'next/link';
import { Fragment, useCallback, useEffect, useLayoutEffect, useRef, useState, type ReactNode, type RefObject } from 'react';
import { useAddressed, useWatchers } from '@/lib/alerts';
import { api, botGrans, keptGran, noSignals, readHealth, slugOf, type ApiError, type BotPause, type Health, type PaperPreview } from '@/lib/api';
import { decisionsLink, pairOf, pausesOf, rowId, skipText } from '@/lib/bots';
import { operatorFailure, putPaidDecisions, settingsReads, useGoSave, useSettings, type BotEntry, type Bots } from '@/lib/settings';
import { amount, t } from '@/lib/text';
import { Card, ConfirmDialog, Loading } from '@/components/ui';
import { InstrumentSearch, type Found } from '@/components/InstrumentSearch';
import { READ_LIMIT_MS, SaveNote } from '@/components/MoreSettings';

type StrategySummary = { name: string; activeVersion: number | null; archived: boolean };

// Each patch carries the whole stored bot block, because the api replaces it, and changes one field of one bot.
export function GoBotsCard({ bots, loading, reload, epoch }: { bots: Bots; loading: boolean; reload: () => Promise<boolean>; epoch: number }) {
  const saving = useGoSave();
  const signals = useWatchers();
  const gateOn = useSettings().data?.settings.noTradeGateEnabled ?? true; // on while its key is not stored
  const card = useRef<HTMLDivElement>(null);
  const save = (combo: string, field: BotEntry, done: string) => saving.save(({ bot }) => ({
    bot: { ...bot, bots: { ...bot?.bots, [combo]: { ...bot?.bots?.[combo], ...field } } },
  }), done);
  // The strategies that a bot can use, undefined before the answer and null after a failed read.
  const [strategies, setStrategies] = useState<string[] | null>();
  useEffect(() => {
    api<{ strategies: StrategySummary[] }>('/strategies')
      .then((r) => setStrategies(r.strategies.filter((x) => !x.archived && x.activeVersion != null).map((x) => x.name)))
      .catch(() => setStrategies(null));
  }, []);
  // The pauses by pair, undefined before the first answer. An ended pause keeps its pair with null, so the row of a pair
  // without a bot entry stays with its result. After a failed read, the last known pauses stay and unread holds the error.
  const [pauses, setPauses] = useState<Map<string, BotPause | null>>();
  const [unread, setUnread] = useState('');
  const [skips, setSkips] = useState(new Map<string, string>()); // the last skipped bar by pair; after a failed read its line is empty but keeps its room
  const [health, setHealth] = useState<Health>(); // undefined before the first answer and after a failed read
  const reads = useRef(0); // only the newest read counts
  const readAgain = useCallback(async () => {
    const n = ++reads.current;
    try {
      const now = await readHealth({ signal: AbortSignal.timeout(READ_LIMIT_MS) });
      if (n !== reads.current) return;
      setHealth(now);
      setSkips(new Map(now.bots?.flatMap((b) => (b.lastSkip ? [[b.combo, skipText(b.lastSkip)]] : []))));
      setPauses((old) => new Map([...[...(old?.keys() ?? [])].map((pair) => [pair, null] as const), ...pausesOf(now)]));
      setUnread('');
    } catch (e) { if (n === reads.current) { setHealth(undefined); setUnread((e instanceof Error ? e.message : String(e)).replace(/\.$/, '')); } }
  }, []);
  useEffect(() => { void readAgain(); }, [readAgain]);
  // The dialog covers the note. A refusal that is visible when it opens was read, so only a conflict stays for its Reload.
  const paidOpened = () => saving.setNote((old) => (old && !old.ok && !old.conflict ? null : old));
  // Without a state, the answer of the api was lost. A refusal found here is unread or an open conflict, so it keeps its
  // text and its Reload button, and only the newest result of the switch follows it.
  const paidChanged = (on?: boolean) => {
    if (on !== undefined) {
      setHealth((old) => old && { ...old, botModelCalls: on });
      const text = `Paid decisions are ${on ? 'on' : 'off'}.`;
      saving.setNote((old) => (old && !old.ok && (!old.conflict || old.stale === settingsReads())
        ? { ...old, text: `${old.text.replace(/ Paid decisions are (on|off)\./, '')} ${text}` } : { ok: true, text }));
    }
    void readAgain();
  };
  const known = new Set(Object.keys(bots).map(pairOf));
  const rows: Rows = { ...bots, ...Object.fromEntries([...(pauses?.keys() ?? [])].filter((pair) => !known.has(pair)).map((pair) => [pair, undefined])) };
  const on = Object.entries(rows).filter(([combo, b]) => b?.enabled && !pauses?.get(pairOf(combo))).length;
  const paused = Object.entries(rows).filter(([combo, b]) => !isOff(b) && pauses?.get(pairOf(combo))).length;
  const count = unread ? 'state unknown' : pauses ? `${on} of ${Object.keys(rows).length} on${paused ? `, ${paused} paused` : ''}` : 'reading state…';
  // The first health answer gives the order, paused bots first. A later row comes last, so no row moves under the finger.
  const order = useRef(new Set<string>());
  const late = (combo: string) => (pauses?.get(pairOf(combo)) ? 0 : 1);
  if (pauses || unread) for (const combo of Object.keys(rows).sort((a, b) => late(a) - late(b))) order.current.add(combo);
  useAddressed(location.hash.slice(1), 'center');
  const skipped = (pair: string) => skips.has(pair) && <div className="bot-skip small muted" style={unread ? { visibility: 'hidden' } : undefined}>{skips.get(pair)}</div>;
  const unreadAlert = unread && <p className="msg err" role="alert" style={pauses ? undefined : { marginTop: 0 }}>The state of the paper bots could not be read: {unread}. Reload the page to try again.</p>;
  return (
    <div ref={card} tabIndex={-1} role="group" aria-label="Paper bots">
      <BotTable bots={pauses || unread ? [...order.current].filter((combo) => combo in rows).map((combo) => [combo, rows[combo]]) : undefined} count={count} above={<>
        {/* above the list only after a failed first read, because a later alert here would move the rows */}
        {!pauses && unreadAlert}
        <PaidDecisions health={health} opened={paidOpened} changed={paidChanged} />
        <div style={{ marginTop: -12, lineHeight: '44px' }}>No-trade gate: {gateOn ? 'on' : 'off'} <Link href="/settings#notifications" aria-label="Change the No-trade gate" style={{ display: 'inline-block', paddingInline: 8 }}>Change</Link></div>
      </>} fields={(combo, name, bot) => !bot ? skipped(pairOf(combo)) : <BotFields key={epoch} pair={pairOf(combo)} name={name} bot={bot} strategies={strategies} loading={loading}
        save={(field, done) => save(combo, field, done)}><SignalAlerts pair={pairOf(combo)} name={name} signals={signals} card={card} />{skipped(pairOf(combo))}<AssumedCost pair={pairOf(combo)} /></BotFields>} control={(combo, name, bot) => <div className="bot-control">
          {bot && <label style={{ display: 'inline-grid', placeItems: 'center', minWidth: 44, minHeight: 44, margin: -10 }}>{/* the tap area is larger than the place of the box */}
            <input type="checkbox" checked={!!bot.enabled} disabled={loading} aria-label={`${name} paper bot`}
              onChange={(e) => {
                e.target.scrollIntoView({ block: 'nearest' }); // above the message, also in a low window
                void save(combo, { enabled: e.target.checked }, `Saved. The ${name} paper bot is ${e.target.checked ? 'on' : 'off'}.`);
              }} />
          </label>}
          {pauses?.has(pairOf(combo)) ? <PausedBot name={name} off={isOff(bot)} pause={pauses.get(pairOf(combo))} unread={!!unread} readAgain={readAgain}
            ended={() => setPauses((old) => new Map(old).set(pairOf(combo), null))} /> : unread && <div className="small"><strong>State unknown</strong></div>}
        </div>}>
        {pauses && unreadAlert}
        {strategies === null && <p className="msg err" role="alert">The strategies could not be read. Reload the page to try again.</p>}
        {/* one box for the messages of both saves; a failed read of the settings shows once, in a free note or below two messages, and never beside a conflict, which has its own Reload */}
        <div className="save-notes">
          <SaveNote saving={saving} reload={reload} card={card} ownOnly={!!signals.saving.note?.conflict} />
          <SaveNote saving={signals.saving} reload={reload} card={card} ownOnly={!saving.note || !!saving.note.conflict} />
          {/* it keeps no message of its own, so it shows only the read error */}
          <SaveNote saving={{ ...saving, note: null, setNote: () => {} }} reload={reload} card={card} ownOnly={[saving.note, signals.saving.note].some((n) => !n || n.conflict)} />
        </div>
        <AddBot loading={loading} add={(pair) => {
          const name = pair.replace('|', ' ');
          if (known.has(pair)) saving.setNote({ ok: false, text: `The ${name} paper bot exists already.` });
          else void save(pair, { enabled: false }, `Added. The ${name} paper bot is off.`);
        }} />
        <p className="small muted">Paper trading only. A bot that is off opens nothing. Its open position keeps its stop and target. A strategy can exclude a pair, and then the bot opens nothing there. {t('The last skipped bar shows until the api starts again. A bar without a signal is not shown.')}</p>
      </BotTable>
    </div>
  );
}

// The switch for the paid model calls of all bots. The token leaves its field with each try, and nothing keeps it.
function PaidDecisions({ health, opened, changed }: { health?: Health; opened: () => void; changed: (on?: boolean) => void }) {
  const [ask, setAsk] = useState({ on: false, cap: 0 }); // fixed while the dialog is open, so a late read cannot reverse the change
  const [busy, setBusy] = useState(false);
  const [refusal, setRefusal] = useState('');
  const dialog = useRef<HTMLDialogElement>(null);
  const token = useRef<HTMLInputElement>(null);
  const clearToken = () => { if (token.current) token.current.value = ''; };
  const send = async () => {
    const typed = token.current?.value ?? '';
    clearToken();
    setBusy(true); setRefusal('');
    try {
      const stored = await putPaidDecisions(ask.on, typed);
      dialog.current?.close();
      changed(stored);
    } catch (e) {
      const { badToken, text } = operatorFailure(e as ApiError);
      setRefusal(badToken ? 'Not changed. The api did not accept the operator token.' : text !== undefined ? `Not changed. ${text}.` : 'The change was not confirmed. Check the state shown on the card.');
      token.current?.focus();
      if (text === undefined) changed(); // the api may have stored the change
    }
    setBusy(false);
  };
  const on = health?.botModelCalls;
  const [label, next] = [on ? 'Switch off' : 'Switch on', ask.on ? 'Switch on' : 'Switch off'];
  return <>
    <div style={{ display: 'flex', flexWrap: 'wrap', alignItems: 'center', gap: 12, marginBottom: 12, minHeight: 40 }}>
      <span>Paid decisions: {on === undefined ? 'state unknown' : on ? 'on' : 'off'}</span>
      {health && on !== undefined && <button type="button" className="ghost" aria-label={`${label} paid decisions`}
        onClick={(e) => { setAsk({ on: !on, cap: health.spend.capUsd }); e.currentTarget.focus(); dialog.current?.showModal(); opened(); }}>{label}</button>}
    </div>
    <ConfirmDialog ref={dialog} title={`${next} paid decisions?`} confirmLabel={next} busy={busy} onConfirm={() => void send()} onClose={() => { clearToken(); setRefusal(''); }}
      fields={<>
        {/* one row, so that the dialog with a refusal fits on a phone that is held sideways */}
        <label className="field" style={{ gridTemplateColumns: 'auto 1fr', alignItems: 'center', columnGap: 12 }}><span>Operator token</span><input ref={token} type="password" autoComplete="off" /></label>
        {refusal && <p className="msg err" role="alert">{refusal}</p>}
      </>}>
      {/* alpacaShare in platform/internal/api holds the same 80% */}
      {ask.on ? `Each bot that is on then makes at most one paid model call for each event of its pair. Bots use the OpenAI key from Chat and model in Settings. The provider claude-code does not work for bots. Calls stop at the daily limit of $${ask.cap}. Calls of Alpaca bots stop at 80% of it.`
        : 'The bots then make no new decision. Open positions keep their stop and target.'}
    </ConfirmDialog>
  </>;
}

function AddBot({ loading, add }: { loading: boolean; add: (pair: string) => void }) {
  const [rows, setRows] = useState<Found[] | null>(); // undefined before the answer and null after a failed read
  const [symbol, setSymbol] = useState('');
  const [gran, setGran] = useState('M5');
  useEffect(() => { api<{ instruments: Found[] }>('/desk').then((d) => setRows(d.instruments.filter((i) => botGrans(i.symbol).length))).catch(() => setRows(null)); }, []);
  if (rows === null) return <p className="msg err" role="alert">The instruments could not be read. Reload the page to try again.</p>;
  const submit = (e: React.FormEvent) => { e.preventDefault(); add(`${symbol}|${gran}`); };
  return <>
    <form className="form add-bot" onSubmit={submit}>
      <InstrumentSearch rows={rows} value={symbol} choose={(s) => { setSymbol(s); setGran(keptGran(s, gran)); }} />
      <label>Timeframe<select value={gran} onChange={(e) => setGran(e.target.value)}>{[...new Set([...botGrans(symbol), gran])].map((g) => <option key={g}>{g}</option>)}</select></label>
      <button type="submit" disabled={loading || !rows}>Add bot</button>
    </form>
    <p className="small muted">A new bot starts switched off. Before you switch it on, choose its <Link href="/strategies">strategy</Link> and tick "Signal alerts" in its row.</p>
  </>;
}

// The strategy saves on selection. The allocation is a draft until Enter or Save, and a refused save keeps it.
function BotFields({ pair, name, bot, strategies, loading, save, children }: { pair: string; name: string; bot: BotEntry; strategies?: string[] | null; loading: boolean; save: (field: BotEntry, done: string) => Promise<boolean>; children: ReactNode }) {
  const stored = String(bot.allocationPct ?? '');
  const [draft, setDraft] = useState<string>(); // undefined shows the stored value
  const [saves, setSaves] = useState(0);
  const names = [...new Set([...(bot.strategyName ? [bot.strategyName] : []), ...(strategies ?? [])])];
  const submit = (e: React.FormEvent) => {
    e.preventDefault();
    const sent = draft ?? stored;
    void save({ allocationPct: Number(sent) }, `Saved. The allocation of the ${name} paper bot is ${Number(sent)}%.`)
      .then((ok) => { if (ok) { setDraft((now) => (now === sent ? undefined : now)); setSaves((n) => n + 1); } });
  };
  return (
    <form className="form bot-fields" onSubmit={submit}>
      <label>Strategy{strategies === null && ' (the list could not be read)'}
        <select className={strategies === null ? 'unread' : undefined} value={bot.strategyName ?? ''} disabled={loading || !strategies} aria-label={`${name} strategy`} title={bot.strategyName || undefined}
          onChange={(e) => void save({ strategyName: e.target.value }, `Saved. The ${name} paper bot uses the strategy ${e.target.value}.`)}>
          {!bot.strategyName && <option value="" disabled>Choose a strategy</option>}
          {names.map((n) => <option key={n} value={n}>{n}</option>)}
        </select>
      </label>
      <label>Allocation %
        <input type="number" inputMode="decimal" required min="0.01" max="100" step="any" title="from 0.01 to 100"
          value={draft ?? stored} onChange={(e) => setDraft(e.target.value)} aria-label={`${name} allocation %`} />
      </label>
      <button type="submit" className={(draft ?? stored) === stored ? 'ghost' : undefined} disabled={loading} aria-label={`Save ${name} allocation`}>Save</button>
      {children}
      <LargestTrade key={saves} pair={pair} />
    </form>
  );
}

// The largest next paper trade of one pair. A new key reads it again, and the answer to the read before then shows nowhere.
function LargestTrade({ pair }: { pair: string }) {
  const [trade, setTrade] = useState<PaperPreview | null>(); // undefined before the answer and null after a failed read
  useEffect(() => {
    const [instrument, granularity] = pair.split('|');
    api<PaperPreview>(`/paper-preview?${new URLSearchParams({ instrument, granularity })}`, { signal: AbortSignal.timeout(READ_LIMIT_MS) }).then(setTrade, () => setTrade(null));
  }, [pair]);
  return <div className="bot-trade small muted"><div>{trade !== undefined && tradeLines(trade).map((line) => <div key={line}>{line}</div>)}</div></div>;
}

function tradeLines(trade: PaperPreview | null): string[] {
  const money = (value: number) => amount(value, 2);
  switch (trade?.refusal) {
    case null: {
      const [locked, pct] = [money(trade.locked), amount(trade.limitPct, Number(trade.limitPct.toFixed(2)) % 1 ? 2 : 0)];
      return [t('Largest trade now: {size}', { size: money(trade.size) }),
        trade.limit === 'trade' ? t('It locks {locked}, {pct}% of the account.', { locked, pct })
          : t('It locks {locked}. This instrument may lock {pct}% of the account, and {already} is locked already.', { locked, pct, already: money(trade.lockedOnInstrument) }),
        t('Each 1% against it loses {loss}.', { loss: money(trade.lossPerPercent) })];
    }
    case 'halted': return [t('No trade is possible now. The paper account is halted.')];
    case 'positions': return [t('No trade is possible now. {open} of {max} positions are open.', { open: trade.openPositions, max: trade.maxPositions })];
    case 'instrument': return [t('No trade is possible now. This instrument has used its share of the account.')];
    case 'trade': return [t('No trade is possible now. The account has no money left for a trade.')];
    case 'cash': return [t('The largest trade needs {locked}, and only {free} is free. The bot can still open a smaller one.', { locked: money(trade.locked), free: money(trade.freeCash) })];
    default: return [t('The largest trade could not be read. Reload the page to try again.')]; // also an answer that is not JSON and a refusal of a later api
  }
}

const COST_FUNDS = ['ALP/SPY', 'ALP/QQQ', 'ALP/GLD', 'ALP/USO']; // alpacaSpread in internal/queue/booking.go holds the same funds and numbers
function AssumedCost({ pair }: { pair: string }) {
  const symbol = pair.split('|')[0];
  return symbol.startsWith('ALP/') && <p className="small muted" style={{ gridColumn: '1 / -1', margin: 0 }}>The cost of a trade is an assumption: {COST_FUNDS.includes(symbol) ? '0.03' : '0.1'}% of the price, at least 0.01 dollars. A stock with few trades can cost more.</p>;
}

// The box for the signal alerts of one pair, ticked while the pair is watched and not muted. A pair of a new source that
// cannot have a bot has one only to end its watch.
function SignalAlerts({ pair, name, signals, card }: { pair: string; name: string; signals: ReturnType<typeof useWatchers>; card: RefObject<HTMLDivElement | null> }) {
  const [symbol, gran] = pair.split('|');
  const watched = !!signals.watched?.has(pair), alerting = !!signals.alerting?.has(pair);
  if (!watched && noSignals(symbol) && !botGrans(symbol).includes(gran)) return null;
  return (
    <label className="bot-alerts">
      {/* an empty form keeps the box out of the form of the allocation, which Enter would save */}
      <input type="checkbox" form="" checked={alerting} disabled={signals.busy} aria-label={`Signal alerts ${name}`} aria-describedby={`${rowId(pair)}-muted`}
        onChange={(e) => {
          const box = e.target;
          box.scrollIntoView({ block: 'nearest' }); // above the message, as the switch
          void signals.toggle(symbol, gran, box.checked).then(() => { if (!box.isConnected && document.activeElement === document.body) card.current?.focus({ preventScroll: true }); });
        }} />
      <span>Signal alerts<span id={`${rowId(pair)}-muted`}>{watched && !alerting && 'Muted, still watched'}</span></span>
    </label>
  );
}

// The pause of one bot beside its switch, with the result of the last resume. Both regions are mounted before a press,
// so a screen reader announces the result. A bot that is off stays off, so its button only clears the pause.
function PausedBot({ name, off, pause, unread, readAgain, ended }: { name: string; off: boolean; pause?: BotPause | null; unread: boolean; readAgain: () => Promise<void>; ended: () => void }) {
  const [result, setResult] = useState<{ id: number; ok: boolean; off: boolean; text: string } | null>(null); // off: the bot was off at the press
  const running = useRef(false);
  const place = useRef<HTMLDivElement>(null);
  // the button goes away with the pause, so the focus moves to the result
  useLayoutEffect(() => { if (result && !pause && document.activeElement === document.body) place.current?.focus(); }, [result, pause]);
  const resume = async (id: number) => {
    if (running.current) return;
    running.current = true;
    setResult({ id, ok: true, off, text: off ? 'Clearing the pause…' : 'Resuming…' });
    const refused = off ? 'Not cleared.' : 'Not resumed.';
    try {
      await api(`/bot-pauses/${id}/resume`, { method: 'POST' });
      ended();
      setResult({ id, ok: true, off, text: `${off ? 'Pause cleared' : 'Resumed'}. Earlier losses no longer count.` });
    } catch (e) {
      const { status, message, body } = e as ApiError;
      // an answer without an api error did not come from the api, which may have stored the resume
      setResult({ id, ok: false, off, text: !body?.error ? `${off ? 'The end of the pause' : 'The resume'} was not confirmed. ${message}.`
        : status === 404 || status === 409 ? `${refused} The pause changed. Check the state shown here.` : `${refused} ${message}. Try again.` });
    }
    running.current = false;
    void readAgain();
  };
  return (
    <div ref={place} tabIndex={-1} role="group" aria-label={`${name} pause`} className="small" style={{ flex: '1 1 140px', minWidth: 0 }}>
      {/* one line in each state, so a late failure of the read does not move the rows below; the reason names the loss limit */}
      <strong>{unread ? 'State unknown' : !pause ? '\u00a0' : off ? 'Off, paused' : 'Paused'}</strong>
      {pause && <>
        <div>{pause.reason}</div>
        <button type="button" className={off ? 'ghost' : undefined} style={{ marginTop: 4 }} onClick={() => void resume(pause.id)}
          aria-label={off ? `Clear pause of ${name} paper bot` : `Resume ${name} paper bot`}>{off ? 'Clear pause' : 'Resume'}</button>
      </>}
      <div role="status">{result?.ok && (!pause || pause.id === result.id) && <p className="msg ok" style={{ margin: '4px 0 0' }}>{result.text}{result.off && off && !pause && ' The bot is still off.'}</p>}</div>
      <div role="alert">{result && !result.ok && <p className="msg err" style={{ margin: '4px 0 0' }}>{result.text}</p>}</div>
    </div>
  );
}

type Rows = Record<string, BotEntry | undefined>; // a paused pair without a bot entry has none
const isOff = (bot?: BotEntry) => !!bot && !bot.enabled;
type BotControl = (combo: string, name: string, bot?: BotEntry) => ReactNode;
// bots is undefined until the order of the rows is known.
function BotTable({ bots, count, above, control, fields, children }: { bots?: [string, BotEntry | undefined][]; count: string; above: ReactNode; control: BotControl; fields: BotControl; children: ReactNode }) {
  return (
    <Card title="Paper bots" aside={<span className="muted small">{count}</span>}>
      {above}
      {!bots ? <Loading /> : bots.length === 0 ? <div className="empty">No bots configured.</div> : (
        // globals.css changes the display of these elements, which removes their built-in table roles
        <div className="scroll"><table className="bot-table" role="table">
          <thead><tr role="row"><th role="columnheader">Bot</th><th role="columnheader">On</th></tr></thead>
          <tbody>{bots.map(([combo, b]) => {
            const [inst, gran] = pairOf(combo).split('|');
            const more = fields(combo, `${inst} ${gran}`, b);
            return (
              <Fragment key={combo}>
                <tr role="row" className={more ? 'bot-head' : undefined}>
                  {/* the id stands on the link, because the row has no box of its own on a wide page */}
                  <td role="cell"><Link id={rowId(pairOf(combo))} href={`/instruments/${slugOf(inst)}?granularity=${encodeURIComponent(gran)}`}>{inst} {gran}</Link>
                    <div className="bot-links small">
                      <Link href={decisionsLink(pairOf(combo))} aria-label={`Decisions of ${inst} ${gran}`}>Decisions</Link>
                      {b?.strategyName && <Link href={`/strategies?name=${encodeURIComponent(b.strategyName)}`} aria-label={`Read and edit the strategy of ${inst} ${gran}`}>Read and edit</Link>}
                    </div></td>
                  <td role="cell">{control(combo, `${inst} ${gran}`, b)}</td>
                </tr>
                {more && <tr role="row"><td role="cell" colSpan={2}>{more}</td></tr>}
              </Fragment>
            );
          })}</tbody>
        </table></div>
      )}
      {children}
    </Card>
  );
}
