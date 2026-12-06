// Chart numbers computed from a candle window: the price quote and the
// Supertrend series the chart draws. Pure: candles in, plain values out.
import { computeSupertrend } from '../supertrend.mjs';

// Runs over every bar it gets, the forming tail included.
export function buildQuote(recent) {
  if (!recent.length) return null;
  const last = recent[recent.length - 1];
  const lastMs = Date.parse(last.time);
  const at = (minsBack) => recent.find((c) => Date.parse(c.time) >= lastMs - minsBack * 60000) ?? recent[0];
  const pct = (ref) => ref?.close ? Number(((last.close - ref.close) / ref.close * 100).toFixed(2)) : null;
  const dayKey = last.time.slice(0, 10);
  const day = recent.filter((c) => c.time.startsWith(dayKey));
  let st = null;
  if (recent.length >= 15) {
    const series = computeSupertrend(recent, {});
    const cur = series[series.length - 1];
    if (cur) st = { value: Number(cur.supertrend.toFixed(4)), trend: cur.trend, distPct: Number(((last.close - cur.supertrend) / last.close * 100).toFixed(2)) };
  }
  return {
    last: last.close,
    time: last.time,
    change1hPct: pct(at(60)),
    // naive fallback, overwritten by change24hPct() in the server
    // when the fixed-res series has usable (sanity-bounded) data for this instrument
    change24hPct: pct(recent[0]),
    dayHigh: Math.max(...day.map((c) => c.high)),
    dayLow: Math.min(...day.map((c) => c.low)),
    supertrend: st,
  };
}

// One {time, value, trend} per bar past the Supertrend warm-up; empty below 15 candles.
export function supertrendSeries(candles) {
  if (candles.length < 15) return [];
  const st = computeSupertrend(candles, {});
  return st.map((s, i) => s && { time: candles[i].time, value: Number(s.supertrend.toFixed(4)), trend: s.trend }).filter(Boolean);
}
