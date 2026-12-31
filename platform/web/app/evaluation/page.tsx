'use client';
import { useEffect, useState } from 'react';
import Link from 'next/link';
import { Card, Loading, Stat } from '@/components/ui';
import { useAddressed } from '@/lib/alerts';
import { api } from '@/lib/api';
import { pairOf } from '@/lib/bots';
import { ContractError, evaluationSchema, shadowSchema, type Evaluation, type ShadowComparison } from '@/lib/contract';
import type { GoSettings } from '@/lib/settings';
import { when } from '@/lib/time';
import { validPair } from '@/lib/watcher-merge';

const pct = (value: number | null) => value == null ? '—' : `${Number(value.toFixed(4))}%`;
const money = (value: number | null) => value == null ? '—' : value.toLocaleString(undefined, { minimumFractionDigits: 2, maximumFractionDigits: 2 });

// The names of the market conditions and of their states. An unknown key shows unchanged.
const NAMES = new Map(Object.entries({
  trendStrength: 'Trend strength', direction: 'Direction', impulse: 'Impulse', location: 'Distance from average price', exhaustion: 'Exhaustion',
  trending: 'Trending', ranging: 'Sideways', neutral: 'Neutral', aligned: 'With the signal', counter: 'Against the signal', mixed: 'Mixed',
  impulsive: 'Strong', thin: 'Weak', clear: 'Not exhausted', veto: 'Exhausted',
}));

function strategy({ strategyName, strategyId, strategyDbVersion }: Evaluation['audit'][number] | Evaluation['scoreboard'][number]) {
  const name = strategyName || (strategyId == null ? 'Unattributed' : `Strategy #${strategyId}`);
  return strategyDbVersion == null ? name : `${name} v${strategyDbVersion}`;
}

export default function EvaluationPage() {
  const [pairs, setPairs] = useState<string[]>([]);
  const [pair, setPair] = useState<string | null>(null); // empty: the api picks the pair. null: not known yet.
  const [answered, setAnswered] = useState<string | null>(null); // the pair of the last answer
  const [report, setReport] = useState<Evaluation | null>(null);
  const [error, setError] = useState<string | null>(null);
  // The page is prebuilt, so only an effect can read the address.
  useEffect(() => {
    const query = new URLSearchParams(window.location.search);
    const address = `${query.get('instrument') ?? ''}|${query.get('granularity') ?? ''}`;
    const wanted = validPair(address) ? [address] : [];
    api<GoSettings>('/settings').then(({ settings }) => Object.keys(settings.bot?.bots ?? {}).map(pairOf)).catch(() => []).then((bots) => {
      const all = [...new Set([...bots, ...wanted])];
      setPairs(all);
      setPair(wanted[0] ?? all[0] ?? '');
    });
  }, []);
  useAddressed(report ? 'bot-decisions' : '', 'start'); // its search ends after 10 seconds, so it starts with the first report
  useEffect(() => {
    if (pair == null) return;
    let active = true;
    const [instrument, granularity] = pair.split('|');
    api(`/evaluation${pair && `?${new URLSearchParams({ instrument, granularity })}`}`, undefined, evaluationSchema).then(
      data => { if (active) { setReport(data); setError(null); setAnswered(pair); } },
      e => {
        if (active) { setError(e instanceof ContractError ? e.message : 'Evaluation unavailable. Check the API connection and reload the page.'); setAnswered(pair); }
      },
    );
    return () => { active = false; };
  }, [pair]);
  const choose = (next: string) => {
    const [instrument, granularity] = next.split('|');
    window.history.replaceState(null, '', `?${new URLSearchParams({ instrument, granularity })}`);
    setPair(next);
  };

  return (
    <main className="wrap grid">
      <div className="top"><h1>Evaluation</h1><Link href="/portfolio">Portfolio</Link></div>
      {report && <Scoreboard rows={report.scoreboard} />}
      <ShadowCard />
      {pair && <label className="field" style={{ margin: 0, justifyItems: 'start' }}><span>Instrument and timeframe</span>
        <select data-copilot="Instrument and timeframe" value={pair} onChange={(e) => choose(e.target.value)}>{pairs.map((p) => <option key={p} value={p}>{p.replace('|', ' ')}</option>)}</select></label>}
      {/* the figures of one pair never stand under the name of another */}
      {pair == null || answered !== pair ? <Loading full /> : error ? <p role="alert" className="msg err">{error}</p>
        : report && <PairCards report={report} pair={pair.replace('|', ' ')} />}
    </main>
  );
}

function Scoreboard({ rows }: { rows: Evaluation['scoreboard'] }) {
  const worstFirst = [...rows].sort((a, b) => a.totalRealized - b.totalRealized);
  return (
    <Card title="Scoreboard" aside={<span className="chip">All instruments · paper account</span>}>
      {!rows.length ? <p className="muted">No trades to score.</p> : (
        <div className="scroll" tabIndex={0} role="region" aria-label="Scoreboard"><table>
          <thead><tr><th>Strategy</th><th>Trades</th><th>Realized</th><th>Wins</th><th>Losses</th><th>Win rate</th>
            <th>Avg win</th><th>Avg loss</th><th>Profit factor</th><th>Max drawdown</th></tr></thead>
          <tbody>{worstFirst.map((row, i) => <tr key={i}>
            <td>{strategy(row)} {row.strategyVersion}</td><td>{row.trades}</td>
            <td className={row.totalRealized > 0 ? 'good-t' : row.totalRealized < 0 ? 'bad-t' : ''}>{money(row.totalRealized)}</td>
            <td>{row.wins}</td><td>{row.losses}</td><td>{pct(row.winRatePct)}</td>
            <td>{money(row.avgWin)}</td><td>{money(row.avgLoss)}</td>
            <td>{row.profitFactor === 'inf' ? '∞' : money(row.profitFactor)}</td><td>{pct(row.maxDrawdownPct)}</td>
          </tr>)}</tbody>
        </table></div>
      )}
    </Card>
  );
}

function ShadowCard() {
  const [shadow, setShadow] = useState<ShadowComparison | null>(null);
  const [error, setError] = useState<string | null>(null);
  useEffect(() => {
    api('/evaluation/shadow', undefined, shadowSchema).then(setShadow,
      (e) => setError(e instanceof ContractError ? e.message : 'Comparison unavailable. Check the API connection and reload the page.'));
  }, []);
  return (
    <Card title="Agents against the paper bots">
      <p className="muted">This card compares technical behavior only.</p>
      {error ? <p role="alert" className="msg err">{error}</p> : !shadow ? <Loading />
        : !shadow.events ? <p>No paper bot decision since {new Date(shadow.start).toLocaleDateString('en-GB', { day: 'numeric', month: 'short', year: 'numeric', timeZone: 'UTC' })}.</p>
        : !shadow.agents.length ? <p>No agent has a run on these decisions yet.</p>
        : <div className="grid">{shadow.agents.map((agent) => <ShadowAgent key={agent.id} agent={agent} />)}</div>}
    </Card>
  );
}

function ShadowAgent({ agent }: { agent: ShadowComparison['agents'][number] }) {
  const spread = (value: typeof agent.latency) => value ? `median ${value.median.toFixed(1)} s, maximum ${value.maximum.toFixed(1)} s` : 'no value';
  return (
    <section aria-label={agent.name}>
      <strong style={{ overflowWrap: 'anywhere' }}>{agent.name}</strong>
      <div className="muted">{agent.instrument} {agent.granularity} · {agent.from ? `sample from ${when(agent.from, { year: 'numeric' })}` : 'no sample yet'}</div>
      {agent.otherViolations + agent.otherDuplicates > 0 && <p>On another instrument or timeframe: safety violations {agent.otherViolations}, duplicate
        effects {agent.otherDuplicates}. The move does not clear them.</p>}
      {agent.from && <>
        <div className="scroll versions"><table>
          <thead><tr><th>Threshold</th><th>Value</th><th>Limit</th><th>Result</th></tr></thead>
          <tbody>{agent.checks.map((check) => <tr key={check.name}>
            <td>{check.name}</td><td>{check.value}</td><td style={{ whiteSpace: 'nowrap' }}>{check.minimum ? 'at least' : 'at most'} {check.limit}</td>
            <td>{check.passed ? <span className="pill s-succeeded">passed</span> : check.minimum ? <span className="pill">not reached yet</span> : <span className="pill s-failed">failed</span>}</td>
          </tr>)}</tbody>
        </table></div>
        <details>
          <summary>Other metrics</summary>
          <dl className="kv" style={{ margin: 0 }}>
            <dt>Missing events</dt><dd>{agent.missing}</dd>
            <dt>Late events</dt><dd>{agent.late}</dd>
            <dt>Pending events</dt><dd>{agent.pending}</dd>
            <dt>Invalid decisions</dt><dd>{agent.invalid}</dd>
            <dt>Recovery</dt><dd>{agent.recovered} runs, {agent.recoveredOk} succeeded</dd>
            <dt>Evidence freshness</dt><dd>{spread(agent.freshness)}</dd>
            <dt>Latency</dt><dd>{spread(agent.latency)}</dd>
            <dt>Token cost</dt><dd>{agent.costUsd.toFixed(6)} USD</dd>
          </dl>
        </details>
      </>}
    </section>
  );
}

function PairCards({ report, pair }: { report: Evaluation; pair: string }) {
  const { baselines, gateDisagreement: gate, axisExpectancy, audit, stale } = report;
  const axes = Object.entries(axisExpectancy ?? {}).flatMap(([axis, buckets]) =>
    Object.entries(buckets).map(([verdict, bucket]) => ({ axis, verdict, ...bucket })));
  return (
    <>
      <Card title="Baselines" aside={<span className={stale == null ? 'chip' : stale ? 'chip warn' : 'chip ok'}>
        {stale == null ? 'Candle freshness unavailable' : stale ? 'Stale candles' : 'Fresh candles'}
      </span>}>
        <p className="muted">{pair || 'Configured instrument and timeframe'}{baselines && <> · {baselines.window.candles} candles · {when(baselines.window.from, { year: 'numeric' })} – {when(baselines.window.to, { year: 'numeric' })}</>}</p>
        {!baselines ? <p>Insufficient candle history.</p> : (
          <div className="grid stats">
            <Stat label="Buy and hold return" value={pct(baselines.buyAndHold.totalReturnPct)} />
            <Stat label="Flip following return" value={pct(baselines.flipFollowing.totalReturnPct)} />
            <Stat label="Flip win rate" value={pct(baselines.flipFollowing.winRatePct)} />
            <Stat label="Flip trades" value={baselines.flipFollowing.trades} />
          </div>
        )}
      </Card>
      <div id="bot-decisions"><Card title="Bot decisions" aside={<span className="muted">Newest first · Up to 50 entries</span>}>
        <p className="muted">Bars without a decision are not listed.</p>
        {!audit.length ? <p className="muted">No journal entries.</p> : (
          <ol className="news">{audit.map(entry => (
            <li key={entry.id}>
              <strong>{entry.action === 'decision' ? `Proposal · ${entry.decision?.action ?? '—'} ${entry.decision?.side ?? ''}` : entry.action}</strong>
              {' · '}<time dateTime={entry.at}>{when(entry.at)}</time>
              {entry.action === 'decision' && <div className="muted">{entry.instrument} {entry.granularity} · {entry.event ?? '—'} · {strategy(entry)}</div>}
              {entry.skip && <div>Not carried out: {entry.skip}</div>}
              {entry.reason && entry.reason !== entry.decision?.reasoning && <div>{entry.reason}</div>}
              {entry.decision?.reasoning && <div>{entry.decision.reasoning}</div>}
            </li>
          ))}</ol>
        )}
      </Card></div>
      <Card title="Bot against alert filter">
        {gate ? <p>{gate.disagreements} of {gate.checked} comparable decisions disagreed with the alert filter.</p>
          : <p className="muted">Insufficient history. The comparison needs 10 comparable decisions.</p>}
      </Card>
      <Card title="Result by market condition">
        {!axes.length ? <p className="muted">No resolved signals.</p> : (
          <div className="scroll"><table>
            <thead><tr><th>Condition</th><th>State</th><th>Signals</th><th>Average result</th></tr></thead>
            <tbody>{axes.map((row, i) => <tr key={i}>
              <td>{NAMES.get(row.axis) ?? row.axis}</td><td>{NAMES.get(row.verdict) ?? row.verdict}</td><td>{row.signals}</td><td>{pct(row.expectancyPct)}</td>
            </tr>)}</tbody>
          </table></div>
        )}
      </Card>
    </>
  );
}
