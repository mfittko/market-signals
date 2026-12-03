#!/usr/bin/env node
// Records the Node Pushover payloads and chart deep links that the Go alert package must reproduce.
// Run from the repository root: node scripts/record-alert-testdata.mjs
// It writes platform/internal/alert/testdata/node.json. Inputs live in this file; expected values come from the
// engine. The file stays as frozen data when the Node engine is removed.
import { writeFileSync } from 'node:fs';
import { buildPushoverPayload } from './lib/pushover.mjs';
import { chartDeepLink } from './supertrend.mjs';

const link = 'https://desk.example/instruments/wtico-usd?granularity=M5&t=x';
const payloadInputs = [
  ['short', 'WTI SELL @ 88.0', link],
  ['over-cap', 'm'.repeat(2000), 'https://desk.example/' + 'p'.repeat(2000)],
  ['surrogate-at-cut', 'x'.repeat(1023) + '\u{1F680}' + 'tail', link],
  ['with-link', 'XAU BUY @ 2400.5', link],
  ['without-link', 'bot halted', ''],
  // The loopback forms of test/pushover.test.mjs. Go does not normalize http://127.1/ and http://0x7f.1/, so
  // they are left out (see loopback in platform/internal/alert/pushover.go).
  ...['http://127.0.0.1:3737/instruments/wtico-usd', 'http://localhost:8787/?t=x', 'http://[::1]:3737/',
    'http://user@127.0.0.1/x', 'http://[0:0:0:0:0:0:0:1]/', 'http://[::ffff:127.0.0.1]/', 'http://LOCALHOST./', 'not a url']
    .map((l) => [`loopback ${l}`, 'WTI SELL @ 88.0', l]),
];

const time = '2026-09-30T10:00:00Z';
const linkInputs = [
  ['flip', 'https://console.example/', 'WTICO/USD', 'M5', 'supertrend-flip'],
  ['impulse', 'https://console.example', 'XAU/USD', 'H1', 'volume-impulse'],
  ['default', 'http://127.0.0.1:3737', 'WTICO/USD', 'M5', 'supertrend-flip'],
];

const data = {
  payloads: payloadInputs.map(([name, msg, deepLink]) => ({ name, msg, link: deepLink, want: buildPushoverPayload(msg, deepLink) })),
  deepLinks: linkInputs.map(([name, consoleUrl, instrument, timeframe, kind]) => ({
    name, consoleUrl, instrument, timeframe, time, kind, want: chartDeepLink({ consoleUrl }, instrument, timeframe, time, kind),
  })),
};
writeFileSync(new URL('../platform/internal/alert/testdata/node.json', import.meta.url), `${JSON.stringify(data, null, 2)}\n`);
