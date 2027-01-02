'use client';
import Link from 'next/link';
import { useParams, useSearchParams } from 'next/navigation';
import { useCallback, useEffect, useLayoutEffect, useRef, useState, type KeyboardEvent } from 'react';
import { api, LOADING_RETRY_MS, money, noSignals, type ApiError, type InstrumentDetail } from '@/lib/api';
import { useLive } from '@/lib/live';
import { BotBadge, decisionsLink, rowId, useActiveBots, usePauses } from '@/lib/bots';
import { CandleChart, type Candle, type STPoint } from '@/components/CandleChart';
import { AgentsPanel } from '@/components/AgentsPanel';
import { useCopilot } from '@/components/Copilot';
import { PredictionPanel } from '@/components/PredictionPanel';
import { Card, Loading } from '@/components/ui';
import { SaveNote } from '@/components/MoreSettings';
import { Watches } from '@/components/Watches';
import Markdown from 'react-markdown';
import { useWatchers } from '@/lib/alerts';
import { barMs, withPrice, type PollRange } from '@/lib/forming-bar';
import { leaving, pageChange } from '@/lib/page-change';
import { alertAt, fmtPrice, signalName, verdictLabel } from '@/lib/signal-class';
import { oldTrade, timeMs, when } from '@/lib/time';

const LIMIT = 10;
const POLL_MS = 15000;
const PRICE_POLL_MS = 2000;
const TABS = ['signals', 'trades'] as const;
type Price = { mid: number; spread: number | null; time: string | null }; // a source can send no spread
type Live ={ candles: Candle[]; supertrend: STPoint[]; signals: InstrumentDetail['signals']; quote?: { last?: number }; fetchedAt: string; granularity?: string };
type NewsItem = { title: string; titleOriginal?: string; relevant?: boolean; pending?: boolean; summary?: string; source: string; time: string; url: string | null; tone: string | null; escalation: boolean };

// Keyed by slug: switching instruments unmounts the old view completely (data, timeframe,
// tab, pollers), so nothing from the previous instrument shows under the new URL.
export default function InstrumentPage() {
  const { slug } = useParams<{ slug: string }>();
  return <InstrumentView key={slug} />;
}

// The bots of the instrument in all timeframes, each with a link to its own row. Each poll of the page reads them again.
function ActiveBot({ detail }: { detail: InstrumentDetail }) {
  const grans = useActiveBots(detail).bots?.get(detail.symbol) ?? {};
  return Object.entries(grans).flatMap(([state, list]) => list.map((g) => (
    <Link key={g} href={`/bots#${rowId(`${detail.symbol}|${g}`)}`} className="chips"><BotBadge grans={{ [state]: [g] }} /></Link>)));
}

function GoBot({ detail }: { detail: InstrumentDetail }) {
  const bot = detail.botState;
  const pauses = usePauses(detail); // each poll of the page reads the pauses again
  const pair = `${detail.symbol}|${detail.granularity}`;
  const paused = pauses?.active?.has(pair);
  const position = bot.openPosition;
  // Before the first answer the header shows nothing, so a paused bot never shows as on.
  // After a failed read, a pair that was paused stays with an unknown state.
  if (!pauses) return null;
  // ActiveBot knows neither a halted account nor a missing one (halted is null), so both would read as on.
  if (!bot.configured && !position && !pauses.last?.has(pair)) return bot.halted === false ? <ActiveBot detail={detail} /> : null;
  const decisions = detail.botDecisions;
  const bar = Object.keys(decisions).sort().at(-1);
  const label = bot.halted === null ? 'unavailable' : bot.halted ? (paused ? 'halted and paused' : 'halted')
    : paused ? 'paused' : !pauses.active ?'state unknown' : bot.enabled ? 'on' : 'off';
  return (
    <span role="group" aria-label="Paper bot" className="left small">
      <Link href={`/bots#${rowId(pair)}`} className={label === 'on' ? 'bot-on' : bot.halted ? 'bad-t' : paused ? 'chip warn' : 'muted'}>Bot {label} · {detail.granularity}</Link>
      {bot.strategyName && <span>{bot.strategyName}</span>}
      {position && <span>{position.side} {money(position.unrealized)}</span>}
      {/* the margin takes back the height that the tap area adds */}
      <Link href={decisionsLink(pair)} title={bar} style={{ lineHeight: '44px', marginBlock: -10 }}>{bar ? `Last decision · ${decisions[bar].outcome === 'failed' ? 'failed' : decisions[bar].action}` : 'Decisions'}</Link>
    </span>
  );
}

// The alert that a link names, above the chart that marks its bar. Only a kind in the link tells which signal was the cause.
function AlertLine({ t, kind, alert, now }: { t: string; kind: string | null; alert: ReturnType<typeof alertAt<InstrumentDetail['signals'][number]>>; now?: number }) {
  const cause = kind && alert?.signals[0];
  const since = alert && now !== undefined ? now - alert.price : null;
  return (
    <div role="note" aria-label="Alert" className="small" style={{ marginBottom: 8, overflowWrap: 'anywhere' }}>
      <div className="num">
        <strong>{cause ? signalName(cause) : 'Alert'}</strong> · {when(t)}{!alert ? ' · This bar is not in the chart.' : ` · price then ${fmtPrice(alert.price)}`}
        {alert && since !== null && ` · ${since >= 0 ? '+' : '−'}${fmtPrice(Math.abs(since), alert.price)} since`}
      </div>
      {alert?.signals.map((s, i) => <div key={i}>{!cause && `${signalName(s)} on this bar · `}{verdictLabel(s)}{s.reason && `: ${s.reason}`}</div>)}
    </div>
  );
}

function InstrumentView() {
  const { slug } = useParams<{ slug: string }>();
  const query = useSearchParams();
  const [gran, setGran] = useState<string>(query.get('granularity') ?? '');
  // the timeframe follows the address, which a timeframe button, a link and the history of the browser change
  useLayoutEffect(() => setGran(query.get('granularity') ?? ''), [query]);
  const [d, setD] = useState<InstrumentDetail | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [readAt, setReadAt] = useState(0); // the last good read
  // the copilot follows the title of the page, and a closed page has no chart
  const { report } = useCopilot();
  const { symbol, name, granularity } = d ?? {}, unreadable = !d && !!error;
  useLayoutEffect(() => {
    report(symbol || unreadable ? { slug, symbol, name, granularity } : null);
    return () => report(null);
  }, [report, slug, symbol, name, granularity, unreadable]);
  const { tick, newsTick } = useLive(undefined, slug);
  const [tab, setTab] = useState<(typeof TABS)[number]>('signals');
  const quiet = noSignals(symbol ?? slug); // the api refuses agents and predictions here, so the page offers none
  const w = useWatchers(true);
  const { reload } = w, unread = !w.watched;
  // A page that opened while the api was down holds no settings. Held settings stay, because an edit is based on their revision.
  useEffect(() => { if (tick > 0 && unread) void reload(); }, [tick, unread, reload]);
  const alerts = useRef<HTMLDivElement>(null);
  const [allSig, setAllSig] = useState(false);
  const [allTr, setAllTr] = useState(false);
  const [liveData, setLive] = useState<Live | null>(null);
  const [liveErr, setLiveErr] = useState<string | null>(null);
  const [price, setPrice] = useState<Price | null>(null);
  const [closed, setClosed] = useState(false); // the api knows that the market is closed; only a market with a calendar says so
  const [off, setOff] = useState<string | null>(null); // why the instrument gets no prices, while the operator has them off
  const pollRange = useRef<PollRange | null>(null);
  const [news, setNews] = useState<NewsItem[]>([]);
  const [newsErr, setNewsErr] = useState<string | null>(null);
  const [showNews, setShowNews] = useState(false);
  const [escalationPref, setOnlyEscalation] = useState(true);
  const pendingNews = news.filter((n) => n.pending).length;
  const relevantNews = news.filter((n) => n.relevant !== false && !n.pending);
  const escalations = relevantNews.filter((n) => n.escalation).length;
  const onlyEscalation = escalationPref && escalations > 0; // no escalations: fall back to every relevant headline
  const shownNews = onlyEscalation ? relevantNews.filter((n) => n.escalation) : relevantNews;

  const latestLoad = useRef(0);
  const alive = useRef(true);
  // A closed page must not change the address of the next page: its running reads end here, and load starts no new one.
  useLayoutEffect(() => { alive.current = true; return () => { alive.current = false; latestLoad.current++; }; }, []);
  const shown = useRef<string | undefined>(undefined); // the timeframe in the title
  shown.current = d?.granularity;
  const wentBack = useRef(false);
  // The address holds only the new timeframe, so a reload keeps it and the alert of the link is gone.
  const pick = (g: string) => {
    wentBack.current = false;
    pageChange.href = ''; // this write cancels a page change that still loads
    window.history.replaceState(null, '', `?granularity=${encodeURIComponent(g)}`);
  };
  const load = useCallback(async () => {
    if (!alive.current) return; // the agents card calls load when its request ends, also after the page is closed
    const key = ++latestLoad.current;
    try {
      const r = await api<InstrumentDetail>(`/instruments/${slug}${gran ? `?granularity=${gran}` : ''}`);
      if (latestLoad.current !== key) return; // a later selection already owns the page
      setD(r); setError(null); setReadAt(Date.now());
      // The server answers its default when the address names no valid granularity; follow it so title, button, filter and live candles agree.
      if (r.granularity && r.granularity !== gran) setGran(r.granularity);
    } catch (e) {
      if (latestLoad.current !== key || leaving()) return;
      setError(e instanceof Error ? e.message : String(e));
      // Go back to the shown timeframe, so that no later read changes the timeframe without a new click.
      // The address of an alert stays, so that the next read tries its timeframe again and marks its bar.
      if (shown.current && shown.current !== gran && !new URLSearchParams(window.location.search).has('t')) { pick(shown.current); setGran(shown.current); wentBack.current = true; }
    }
  }, [slug, gran]);
  useEffect(() => {
    // no read right after going back: its success would remove the error line at once
    if (wentBack.current) { wentBack.current = false; return; }
    void load();
  }, [load, tick]);

  // After a timeframe click, the live candles can arrive before the page of that timeframe. They show only under their own title.
  const live = liveData?.granularity === d?.granularity ? liveData : null;
  // After a failed read of another timeframe, no live candles of the shown one can arrive, so the card draws the stored candles.
  const connecting = !live && !liveErr && (!error || gran === d?.granularity);
  // The chart card keeps its height while another timeframe loads, so that nothing below it moves.
  const aside = useRef<HTMLSpanElement>(null);
  const chartCard = () => aside.current?.closest('section');
  const release = useRef(0); // the frame that ends the limit
  useEffect(() => {
    if (connecting || gran !== d?.granularity) return; // the page of the chosen timeframe still loads
    // in the next frame the new chart has its final height
    const frame = release.current = requestAnimationFrame(() => chartCard()?.style.removeProperty('min-height'));
    return () => cancelAnimationFrame(frame);
  }, [connecting, liveData, liveErr, gran, d?.granularity]);

  // Live candles every 15s while the tab is visible. On failure the chart keeps its last data
  // (the last live candles, or the imported history when no live poll has succeeded yet).
  useEffect(() => {
    // Set on the element, before the old chart leaves: a height from the same render comes too late, and the browser scrolls up.
    const card = chartCard();
    if (card && (liveData || liveErr)) {
      cancelAnimationFrame(release.current); // the effect above can request it in the same pass, and its cleanup can run after the frame
      card.style.minHeight = `${card.getBoundingClientRect().height}px`;
    }
    if (!gran) return;
    let dead = false, soon: ReturnType<typeof setTimeout> | undefined;
    const pull = async () => {
      if (document.visibilityState !== 'visible') return;
      try {
        const r = await api<Live>(`/instruments/${slug}/live?granularity=${gran}`);
        if (!dead) { setLive({ ...r, granularity: gran }); setLiveErr(null); }
      } catch (e) {
        if (dead) return;
        if ((e as ApiError).code === 'candles_loading') { clearTimeout(soon); soon = setTimeout(pull, LOADING_RETRY_MS); return; } // the card stays as it is
        setLiveErr(e instanceof Error ? e.message : String(e));
      }
    };
    setLive(null); setLiveErr(null); // a new timeframe starts at "connecting", never at the old one's failure
    void pull();
    // Marks, halts and ownership changes can occur without a run or signal event.
    const refresh = () => {
      if (document.visibilityState !== 'visible') return;
      void load();
      void pull();
    };
    const t = setInterval(refresh, POLL_MS);
    document.addEventListener('visibilitychange', refresh);
    return () => { dead = true; clearInterval(t); clearTimeout(soon); document.removeEventListener('visibilitychange', refresh); };
    // the live data is no dependency: only another timeframe starts the reads again
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [slug, gran, load]);

  // Near-live price every 2s while the tab is visible. It moves the forming candle of the latest
  // 15s live data, which stays the source of truth. A failed poll drops back to the 15s behaviour.
  useEffect(() => {
    let dead = false, busy = false;
    const pull = async () => {
      // one pull at a time, so an older response never lands after a newer one
      if (busy || document.visibilityState !== 'visible') return;
      busy = true;
      try {
        const r = await api<Price>(`/instruments/${slug}/price`);
        if (!dead && Number.isFinite(r.mid)) { setPrice(r); setClosed(false); setOff(null); }
      } catch (e) {
        if (dead) return;
        const { code, message } = e as ApiError;
        setPrice(null); setClosed(code === 'market_closed'); setOff(code === 'prices_off' ? message : null); // back to the 15s live data
      }
      finally { busy = false; }
    };
    void pull();
    const t = setInterval(pull, PRICE_POLL_MS);
    document.addEventListener('visibilitychange', pull); // a returning tab refreshes at once instead of showing the old mid
    return () => { dead = true; clearInterval(t); document.removeEventListener('visibilitychange', pull); };
  }, [slug]);

  useEffect(() => {
    let dead = false;
    api<{ items: NewsItem[] }>(`/instruments/${slug}/news?hours=72`).then((r) => { if (!dead) { setNews(r.items ?? []); setNewsErr(null); } }).catch((e) => { if (!dead) { setNews([]); setNewsErr(e instanceof Error ? e.message : String(e)); } });
    return () => { dead = true; };
  }, [slug, newsTick]);

  const onTabKey = (e: KeyboardEvent) => {
    if (e.ctrlKey || e.metaKey || e.altKey || e.shiftKey) return;
    const i = TABS.indexOf(tab);
    const next = e.key === 'ArrowLeft' ? i - 1 : e.key === 'ArrowRight' ? i + 1 : e.key === 'Home' ? 0 : e.key === 'End' ? -1 : null;
    if (next === null) return;
    e.preventDefault();
    const to = TABS.at(next % TABS.length)!; // -1 is the last tab, so both ends wrap
    setTab(to);
    document.getElementById(`tab-${to}`)?.focus();
  };

  if (error && !d) return <main className="wrap"><Link href="/">← Desk</Link><div className="msg err" role="alert" style={{ marginTop: 12 }}>{error}</div></main>;
  if (!d) return <main className="wrap"><Loading full /></main>;

  const won = d.trades.filter((t) => t.realized > 0).length;
  const pnl = d.trades.reduce((s, t) => s + t.realized, 0);
  const candles = live?.candles.length ? withPrice(live.candles, price, live.granularity, pollRange) : d.candles;
  const signals = (live?.signals.length ? live.signals : d.signals).filter((s) => s.granularity === d.granularity);
  const lastPrice = price?.mid ?? live?.quote?.last;
  const kind = query.get('kind'), linked = query.get('t');
  // the alert belongs to the timeframe of its link, so it waits until the page shows that timeframe
  const t = linked && gran === d.granularity && !Number.isNaN(timeMs(linked)) ? linked : null;
  const alert = t ? alertAt(t, kind, signals, candles) : null;
  const liveAt = live && new Date(live.fetchedAt).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23' });
  // the market is closed or the provider lags: compared with the time of the answer, because the clock of the browser can be wrong
  const newest = live?.candles.at(-1);
  const old = live && newest && timeMs(live.fetchedAt) - timeMs(newest.time) > 3 * (barMs(live.granularity) ?? Infinity);
  const trade = live && oldTrade(d.symbol, price?.time, timeMs(live.fetchedAt));

  return (
    <main className="wrap low-top">
      <div className="top inst-top">
        <div className="left"><Link href="/">← Desk</Link><h1>{d.name}</h1><span className="muted">{d.symbol} · {d.market}</span><GoBot detail={d} />
          {/* always rendered (disabled until the list arrives), so the header does not change height when it loads */}
          <div ref={alerts} tabIndex={-1} role="group" aria-label="Signal alerts" className="left">
            <label className="chip" style={{ minHeight: 40 }} title={`This instrument is checked for flips, and you get an alert when the filter passes one. Clear the box to stop the ${quiet ? 'alerts' : 'flip and volume impulse alerts'}. A paper bot that is on or holds a position here keeps working.`}><input type="checkbox" checked={w.alerting?.has(`${d.symbol}|${d.granularity}`) ?? false} disabled={w.busy || !w.watched || !d.granularity} onChange={(e) => void w.toggle(d.symbol, d.granularity, e.target.checked)} /> Signal alerts {d.granularity}</label>
            <SaveNote saving={w.saving} reload={w.reload} card={alerts} />
          </div></div>
        <div className="seg" role="group" aria-label="Granularity">
          {d.granularities.map((g) => <button key={g.granularity} aria-pressed={g.granularity === d.granularity} onClick={() => pick(g.granularity)}>{g.granularity}{w.alerting?.has(`${d.symbol}|${g.granularity}`) && <span className="dot" title="Signal alerts on" aria-label="alerts on" />}</button>)}
        </div>
      </div>
      {error && <div className="msg err" role="alert" style={{ marginBottom: 16, overflowWrap: 'anywhere' }}>This page shows data from {when(readAt)}, because the last read failed: {error}</div>}

      <div className="grid desk">
        <div className="grid">
      <Card title={`Chart · ${d.granularity}`} className="chart-card" aside={
        <span ref={aside} className="muted small chart-aside">
          {connecting ? 'connecting to live data…' : live ? (liveErr
            // the last poll failed: the chart still shows the last live data, so say so instead of "live"
            ? <span role="status" title={liveErr} style={{ color: 'var(--warn)' }}>live data unavailable · last update {liveAt}</span>
            : `${closed && newest ? `market closed · last candle ${when(newest.time)}` : trade ? `last trade ${trade}` : newest && (old || off) ? `last candle ${when(newest.time)}` : `live · updated ${liveAt}`}${price && price.spread !== null ? ` · spread ${price.spread}` : ''}`) : candles.length > 0 && `imported history through ${when(candles[candles.length - 1].time)}`}
        </span>}>
        {t && !connecting && <AlertLine t={t} kind={kind} alert={alert} now={lastPrice} />}
        {connecting ? (
          // Draw once, from the source that will stay: imported history first would jump when the live candles arrive.
          <div className="chart-wait" aria-busy="true"><Loading /></div>
        ) : candles.length ? (
          // the first live data can end later than the history, so the chart of an alert link sets its view to the alert bar again, also for the next alert
          <CandleChart key={`${t && live ? 'live' : 'history'} ${t}`} candles={candles} supertrend={live?.supertrend} lastPrice={lastPrice}
            alertTime={t && alert ? t : undefined} signals={signals}
            trades={d.trades.filter((t) => !t.granularity || t.granularity === d.granularity)}
            news={relevantNews.map((n) => ({ time: n.time, title: n.title, source: n.source, escalation: n.escalation, impact: n.tone }))} />
        ) : <div className="empty">No candles for this granularity.</div>}
        {off && <p className="small muted" role="status">{off}.{candles.length > 0 && ' The chart shows the stored candles.'}</p>}
        {liveErr && !live && !off && <p className="small muted" role="status">Live data unavailable: {liveErr}.{candles.length > 0 && ' Showing imported history.'}</p>}
      </Card>

          <Card>
            <div className="tabs" role="tablist" aria-label="History" onKeyDown={onTabKey}>
              <button role="tab" id="tab-signals" tabIndex={tab === 'signals' ? 0 : -1} aria-selected={tab === 'signals'} aria-controls="pane-history" onClick={() => setTab('signals')}>Signals <span className="muted small">{d.signals.length}</span></button>
              <button role="tab" id="tab-trades" tabIndex={tab === 'trades' ? 0 : -1} aria-selected={tab === 'trades'} aria-controls="pane-history" onClick={() => setTab('trades')}>Paper trades <span className="muted small">{d.trades.length}</span></button>
            </div>
            <div id="pane-history" role="tabpanel" aria-labelledby={`tab-${tab}`}>
            {tab === 'signals' && (<>
            {d.signals.length === 0 ? <div className="empty">No signals.</div> : (
              // the phone layout changes the display of these elements, which removes their built-in table roles
              <div className="scroll"><table className="signals" role="table">
                <thead><tr role="row"><th role="columnheader">Time</th><th role="columnheader">Signal</th><th role="columnheader">Verdict</th><th role="columnheader">Reason</th></tr></thead>
                <tbody>{(allSig ? d.signals : d.signals.slice(0, LIMIT)).map((s) => (
                  <tr key={s.granularity + s.time + s.kind} role="row">
                    <td role="cell" className="num" style={{ whiteSpace: 'nowrap' }}>{when(s.time)}<div className="muted small" style={{ whiteSpace: 'normal' }}>{s.granularity} · {s.kind.replace('supertrend-', '')}</div></td>
                    <td role="cell" className={s.signal === 'buy' ? 'good-t' : 'bad-t'}>{s.signal}{s.price ? <div className="muted small num">{s.price}</div> : null}</td>
                    <td role="cell">{verdictLabel(s)}</td>
                    <td role="cell" className="small">{s.reason ?? ''}</td>
                  </tr>
                ))}</tbody>
              </table></div>
            )}
            {d.signals.length > LIMIT && <button className="linkish" onClick={() => setAllSig(!allSig)}>{allSig ? "Show fewer" : `Show all ${d.signals.length}`}</button>}
            </>)}
            {tab === 'trades' && (<>
            <p className="small muted" style={{ marginTop: 0 }}>{d.trades.length} closed paper trades, {won} won, realized <span style={{ color: `var(--${pnl >= 0 ? "good" : "bad"})` }}>{money(pnl)}</span>. Older bot versions included.</p>
            {d.trades.length === 0 ? <div className="empty">No trades for this instrument.</div> : (
              <div className="scroll"><table>
                <thead><tr><th>Closed</th><th>Side</th><th className="num">Entry</th><th className="num">Exit</th><th className="num">P&amp;L</th><th>Why</th></tr></thead>
                <tbody>{(allTr ? d.trades : d.trades.slice(0, LIMIT)).map((t) => (
                  <tr key={`${t.positionId}-${t.closeTime}`}>
                    <td className="num">{when(t.closeTime)}<div className="muted small">{t.granularity ?? ''} · #{t.positionId}</div></td>
                    <td>{t.side}</td>
                    <td className="num">{t.entryPrice}</td><td className="num">{t.closePrice}</td>
                    <td className={`num ${t.realized >= 0 ? 'good-t' : 'bad-t'}`}>{money(t.realized)}</td>
                    <td className="small">{t.closeReason}{t.strategyHash && <div className="muted">strategy {t.strategyHash}</div>}</td>
                  </tr>
                ))}</tbody>
              </table></div>
            )}
            {d.trades.length > LIMIT && <button className="linkish" onClick={() => setAllTr(!allTr)}>{allTr ? "Show fewer" : `Show all ${d.trades.length}`}</button>}
            </>)}
            </div>
          </Card>

          <Watches instrument={d.symbol} />
        </div>

        <div className="grid">
          {quiet ? <p className="small muted" style={{ margin: 0 }}>Agents, predictions and alert rules are not available yet for this instrument.</p> : <>
            <PredictionPanel symbol={d.symbol} granularity={d.granularity} liveCandleTime={live?.candles.at(-1)?.time} />
            <AgentsPanel symbol={d.symbol} granularity={d.granularity} agents={d.agents} onChange={load} />
          </>}
          <Card title="News" aside={<span className="muted small">last 72h{!newsErr && ` · ${relevantNews.length}`}{escalations > 0 && ` · ${escalations} escalation${escalations === 1 ? "" : "s"}`}</span>}>
            {newsErr ? <p className="msg err" role="alert">Headlines cannot be loaded: {newsErr}</p> : shownNews.length === 0 ? <div className="empty">{pendingNews > 0 ? `Translating and sorting ${pendingNews} headlines…` : news.length > 0 ? 'No headlines for this instrument.' : 'No cached headlines.'}</div> : (
              <ul className="news">
                {(showNews ? shownNews : shownNews.slice(0, 6)).map((n, i) => (
                  <li key={i} className={n.summary ? 'news-item has-pop' : 'news-item'} tabIndex={n.summary ? 0 : undefined}>
                    <div className="small muted num">{when(n.time)} · {n.source}{n.titleOriginal && ' · translated'}{n.summary && ' · summary'}{n.escalation && <strong className="bad-t"> · escalation</strong>}</div>
                    {n.url ? <a href={n.url} target="_blank" rel="noreferrer noopener">{n.title}</a> : <span>{n.title}</span>}
                    {(n.summary || n.titleOriginal) && (
                      <div className="news-pop md" role="tooltip">
                        {n.summary && <Markdown disallowedElements={['img', 'a']} unwrapDisallowed>{n.summary}</Markdown>}
                        {n.titleOriginal && <div className="small muted">Original: {n.titleOriginal}</div>}
                      </div>
                    )}
                  </li>
                ))}
              </ul>
            )}
            {pendingNews > 0 && shownNews.length > 0 && <div className="small muted">Translating and sorting {pendingNews} more headlines…</div>}
            <div style={{ display: "flex", gap: 12, flexWrap: "wrap" }}>
              {shownNews.length > 6 && <button className="linkish" onClick={() => setShowNews(!showNews)}>{showNews ? 'Show fewer' : `Show all ${shownNews.length}`}</button>}
              {escalations > 0 && <button className="linkish" onClick={() => setOnlyEscalation(!escalationPref)}>{onlyEscalation ? 'Show all headlines' : `Only escalations (${escalations})`}</button>}
            </div>
          </Card>
        </div>
      </div>
    </main>
  );
}
