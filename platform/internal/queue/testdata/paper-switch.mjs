// Run from the Go rehearsal's empty temporary directory with synthetic settings.
import { resolveBotFor } from '../../../../scripts/bot.mjs';
import { botConfig, openPosition } from '../../../../scripts/portfolio.mjs';
import { mock } from 'node:test';

const [granularity, raw] = process.argv.slice(2);
const settings = JSON.parse(raw);
const instrument = 'WTICO/USD';
if (!resolveBotFor(settings, instrument, granularity).enabled) process.exit(2);
mock.timers.enable({ apis: ['Date'], now: Date.parse('2026-01-02T02:55:00Z') });
openPosition('node.db', botConfig(settings), {
  instrument, granularity, side: 'long', notional: 100, price: 100, stop: 90,
});
