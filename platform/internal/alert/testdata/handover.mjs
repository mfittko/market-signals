// Run from the Go rehearsal's temporary directory. It holds settings.json, bars.json and the fake notifier that
// settings.json names. Runs one Node alert cycle per bar from..to of A/USD M5 on node.db, as runOne does.
import { readFileSync } from 'node:fs';

process.env.MS_NO_NOTIFY = '1'; // no Pushover call; the configured notifierBin still runs
process.env.PATH = ''; // a failing notifierBin falls back to osascript, which then is not found
const { backtestFlips, computeSupertrend, detectFlips, loadRecentCandles, processImpulseAlert, processSignal, storeCandles } =
  await import('../../../../scripts/supertrend.mjs');
const { botConfig, portfolioView } = await import('../../../../scripts/portfolio.mjs');
const { listMemories } = await import('../../../../scripts/memories.mjs');
const { listGatePrompts } = await import('../../../../scripts/gate-prompts.mjs');
const { listStrategies } = await import('../../../../scripts/strategies.mjs');
const { latestRecheck } = await import('../../../../scripts/signal-rechecks.mjs');
const { newsContextFor } = await import('../../../../scripts/news.mjs');
const { listThreads } = await import('../../../../scripts/signal-server.mjs');

const [from, to] = process.argv.slice(2).map(Number);
const settings = JSON.parse(readFileSync('settings.json', 'utf8'));
const bars = JSON.parse(readFileSync('bars.json', 'utf8'));
const db = 'node.db';
const pair = { instrument: 'A/USD', granularity: 'M5' };

// Each read creates its tables, so the importer finds the engine's own schema.
portfolioView(db, botConfig(settings));
listMemories(db);
listGatePrompts(db);
listStrategies(db);
latestRecheck(db, pair.instrument, pair.granularity, bars[0].time);
newsContextFor(db, pair.instrument);
listThreads(db, pair);

const opts = { ...pair, db, settings: 'settings.json', notify: true };
for (let i = from; i <= to; i++) {
  storeCandles(db, pair.instrument, pair.granularity, bars.slice(0, i + 1));
  const candles = loadRecentCandles(db, pair.instrument, pair.granularity, 500);
  const flips = detectFlips(candles, computeSupertrend(candles));
  const last = flips[flips.length - 1];
  const barsAgo = candles.length - 1 - last.index;
  const result = {
    close: candles[candles.length - 1].close,
    signal: { ...last, barsAgo, fresh: barsAgo <= settings.freshBars },
    backtest: backtestFlips(candles, flips),
  };
  const { sent } = await processSignal(opts, result, candles);
  await processImpulseAlert(opts, candles, sent ? { suppressReason: 'flip alert already sent' } : {});
}
