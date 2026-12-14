// Run from the Go rehearsal's empty temporary directory with synthetic settings.
import { resolveBotFor } from '../../../../scripts/bot.mjs';
import { botConfig, closePosition, markToMarket, openPosition } from '../../../../scripts/portfolio.mjs';
import { mock } from 'node:test';

const [pair, raw, operation, instant, notional] = process.argv.slice(2);
const settings = JSON.parse(raw);
const [instrument, granularity] = pair.split('|');
if (!resolveBotFor(settings, instrument, granularity).enabled) process.exit(2);
mock.timers.enable({ apis: ['Date'], now: Date.parse(instant) });
const cfg = botConfig(settings);
if (operation === 'mark') markToMarket('node.db', cfg, { [instrument]: 102 });
else if (operation === 'margin') markToMarket('node.db', cfg, {
  get [instrument]() {
    mock.timers.tick(1); // Settlement happens after the mark timestamp was captured.
    return 90;
  },
});
else if (operation === 'close') closePosition('node.db', cfg, 2, 102, 'decision');
else if (operation === 'open') openPosition('node.db', cfg, {
  instrument, granularity, side: 'long', notional: Number(notional), price: 100, stop: 90,
});
else throw new Error('unknown rehearsal operation');
