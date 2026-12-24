'use client';
import { useEffect, useState } from 'react';
import Link from 'next/link';
import { Card, Loading, Stat } from '@/components/ui';
import { api } from '@/lib/api';
import { ContractError, evaluationSchema, type Evaluation } from '@/lib/contract';
import { when } from '@/lib/time';

const pct = (value: number | null) => value == null ? '—' : `${value}%`;

function strategy({ strategyName, strategyId, strategyDbVersion }: Evaluation['audit'][number] | Evaluation['scoreboard'][number]) {
  const name = strategyName || (strategyId == null ? 'Unattributed' : `Strategy #${strategyId}`);
  return strategyDbVersion == null ? name : `${name} v${strategyDbVersion}`;
}

export default function EvaluationPage() {
  const [report, setReport] = useState<Evaluation | null>(null);
  const [error, setError] = useState<string | null>(null);
  useEffect(() => {
    let active = true;
    api('/evaluation', undefined, evaluationSchema).then(
      data => { if (active) setReport(data); },
      e => {
        if (active) setError(e instanceof ContractError ? e.message : 'Evaluation unavailable. Check the API connection and reload the page.');
      },
    );
    return () => { active = false; };
  }, []);

  if (error) return <main className="wrap"><p role="alert" className="msg err">{error}</p></main>;
  if (!report) return <Loading full />;
  const { scoreboard, baselines, gateDisagreement: gate, axisExpectancy, audit, stale } = report;
  const axes = Object.entries(axisExpectancy ?? {}).flatMap(([axis, buckets]) =>
    Object.entries(buckets).map(([verdict, bucket]) => ({ axis, verdict, ...bucket })));

  return (
    <main className="wrap grid">
      <div className="top"><h1>Evaluation</h1><Link href="/portfolio">Portfolio</Link></div>
      <Card title="Scoreboard" aside={<span className="chip">All instruments · paper account</span>}>
        {!scoreboard.length ? <p className="muted">No trades to score.</p> : (
          <div className="scroll"><table>
            <thead><tr><th>Strategy</th><th>Trades</th><th>Realized</th><th>Wins</th><th>Losses</th><th>Win rate</th>
              <th>Avg win</th><th>Avg loss</th><th>Profit factor</th><th>Max drawdown</th></tr></thead>
            <tbody>{scoreboard.map((row, i) => <tr key={i}>
              <td>{strategy(row)} {row.strategyVersion}</td><td>{row.trades}</td><td>{row.totalRealized}</td>
              <td>{row.wins}</td><td>{row.losses}</td><td>{pct(row.winRatePct)}</td>
              <td>{row.avgWin ?? '—'}</td><td>{row.avgLoss ?? '—'}</td>
              <td>{row.profitFactor === 'inf' ? '∞' : row.profitFactor ?? '—'}</td><td>{pct(row.maxDrawdownPct)}</td>
            </tr>)}</tbody>
          </table></div>
        )}
      </Card>
      <Card title="Baselines" aside={<span className={stale == null ? 'chip' : stale ? 'chip warn' : 'chip ok'}>
        {stale == null ? 'Candle freshness unavailable' : stale ? 'Stale candles' : 'Fresh candles'}
      </span>}>
        <p className="muted">Configured instrument and granularity{baselines && <> · {baselines.window.candles} candles · {when(baselines.window.from, { year: 'numeric' })} – {when(baselines.window.to, { year: 'numeric' })}</>}</p>
        {!baselines ? <p>Insufficient candle history.</p> : (
          <div className="grid stats">
            <Stat label="Buy and hold return" value={pct(baselines.buyAndHold.totalReturnPct)} />
            <Stat label="Flip following return" value={pct(baselines.flipFollowing.totalReturnPct)} />
            <Stat label="Flip win rate" value={pct(baselines.flipFollowing.winRatePct)} />
            <Stat label="Flip trades" value={baselines.flipFollowing.trades} />
          </div>
        )}
      </Card>
      <Card title="Gate disagreement">
        {gate ? <p>{gate.disagreements} of {gate.checked} comparable decisions disagreed with the gate.</p>
          : <p className="muted">Insufficient history. The gate needs 10 comparable decisions.</p>}
      </Card>
      <Card title="Axis expectancy">
        {!axes.length ? <p className="muted">No resolved signals.</p> : (
          <div className="scroll"><table>
            <thead><tr><th>Axis</th><th>Verdict</th><th>Signals</th><th>Expectancy</th></tr></thead>
            <tbody>{axes.map((row, i) => <tr key={i}>
              <td>{row.axis}</td><td>{row.verdict}</td><td>{row.signals}</td><td>{pct(row.expectancyPct)}</td>
            </tr>)}</tbody>
          </table></div>
        )}
      </Card>
      <Card title="Decision audit" aside={<span className="muted">Newest first · Up to 50 entries</span>}>
        {!audit.length ? <p className="muted">No journal entries.</p> : (
          <ol className="news">{audit.map(entry => (
            <li key={entry.id}>
              <strong>{entry.action === 'decision' ? `Proposal · ${entry.decision?.action ?? '—'} ${entry.decision?.side ?? ''}` : entry.action}</strong>
              {' · '}<time dateTime={entry.at}>{when(entry.at)}</time>
              {entry.action === 'decision' && <div className="muted">{entry.instrument} {entry.granularity} · {entry.event ?? '—'} · {strategy(entry)}</div>}
              {entry.reason && entry.reason !== entry.decision?.reasoning && <div>{entry.reason}</div>}
              {entry.decision?.reasoning && <div>{entry.decision.reasoning}</div>}
            </li>
          ))}</ol>
        )}
      </Card>
    </main>
  );
}
