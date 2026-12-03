#!/usr/bin/env node
// Records the Node candle parse that the Go marketdata package must reproduce.
// Run from the repository root: node scripts/record-candle-testdata.mjs
// It writes platform/internal/marketdata/testdata/node.json. The provider payload lives in this file; fetch is
// stubbed with it, so the script makes no network call. The rows are fetchCandles output with the callers'
// complete filter applied, which is what storeCandles stores. The file stays as frozen data when the Node engine
// is removed.
import { writeFileSync } from 'node:fs';
import { fetchCandles } from './supertrend.mjs';

const mid = (o, h, l, c) => ({ o, h, l, c });
const payload = {
  instrument: 'WTICO_USD',
  granularity: 'M5',
  candles: [
    { complete: true, volume: 412, time: '2026-09-30T10:00:00.000000000Z', mid: mid('88.012', '88.054', '87.990', '88.031') },
    { complete: true, volume: '', time: '2026-09-30T10:05:00.000000000Z', mid: mid('88.031', '88.070', '88.001', '88.045') },
    { complete: true, volume: null, time: '2026-09-30T10:10:00.000000000Z', mid: mid('88.045', '88.090', '88.020', '88.060') },
    { complete: true, volume: 87, mid: mid('88.060', '88.100', '88.040', '88.080') },
    { complete: true, volume: 90, time: '2026-09-30T10:15:00.000000000Z', mid: mid('88.060', '88.100', '88.040', 'abc') },
    { complete: true, volume: 301, time: '2026-09-30T10:20:00.000000000Z', mid: mid('88.060', '88.110', '88.050', '88.070') },
    { complete: true, volume: 305, time: '2026-09-30T10:20:00.000000000Z', mid: mid('88.060', '88.110', '88.050', '88.095') },
    { complete: false, volume: 12, time: '2026-09-30T10:25:00.000000000Z', mid: mid('88.095', '88.100', '88.090', '88.098') },
  ],
};

globalThis.fetch = async () => ({ ok: true, json: async () => structuredClone(payload) });
const rows = (await fetchCandles({ instrument: 'WTICO/USD', granularity: 'M5', count: 8 })).filter((c) => c.complete);

writeFileSync(new URL('../platform/internal/marketdata/testdata/node.json', import.meta.url), `${JSON.stringify({ payload, rows }, null, 2)}\n`);
