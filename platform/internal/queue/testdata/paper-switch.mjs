// Run from the Go rehearsal's empty temporary directory with synthetic settings.
import { resolveBotFor } from '../../../../scripts/bot.mjs';
import { botConfig, closePosition, markToMarket, openPosition } from '../../../../scripts/portfolio.mjs';
import { mock } from 'node:test';

const [granularity, raw, operation] = process.argv.slice(2);
const settings = JSON.parse(raw);
const instrument = 'WTICO/USD';
if (!resolveBotFor(settings, instrument, granularity).enabled) process.exit(2);
mock.timers.enable({ apis: ['Date'], now: Date.parse('2026-01-02T02:55:00Z') });
const cfg = botConfig(settings);
if (operation === 'mark') markToMarket('node.db', cfg, { [instrument]: 102 });
else if (operation === 'close') closePosition('node.db', cfg, 1, 102, 'decision');
else if (operation === 'open') openPosition('node.db', cfg, {
  instrument, granularity, side: 'long', notional: 100, price: 100, stop: 90,
});
else throw new Error('unknown rehearsal operation');
