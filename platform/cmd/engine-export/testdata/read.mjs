// Drives the engine's own store functions for the engine-export tests, on disposable files only.
//   seed <candles.db>   writes the engine rows that Go mirrors
//   later <candles.db>  adds and removes engine rows, so the engine holds rows that Go does not
//   read <folder>       prints what the engine functions return for an exported folder
import { join } from 'node:path';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

const scripts = new URL('../../../../scripts/', import.meta.url);
const load = (name) => import(new URL(name, scripts));
const { withDb } = await load('supertrend.mjs');
const { saveStrategy, activateStrategy, deleteStrategy, listStrategies, activeStrategyByName } = await load('strategies.mjs');
const { saveMemory, listMemories } = await load('memories.mjs');
const { saveGatePrompt, activateGatePrompt, listGatePrompts, activeGatePrompt } = await load('gate-prompts.mjs');
const { botConfig, openPosition } = await load('portfolio.mjs');
const { resolveBotFor } = await load('bot.mjs');

const [mode, path] = process.argv.slice(2);
const strategy = (name, text, extra = {}) => saveStrategy(path, { name, prompt: `${text} strategy prompt`, ...extra }).id;
const spec = (stopAtr) => ({ schema_version: 1, entry: { minAxesAligned: 2 }, exit: { stopAtr } });

if (mode === 'seed') {
  activateStrategy(path, strategy('alpha', 'engine alpha one', { spec: spec(1.5) }));
  strategy('alpha', 'engine alpha two');
  activateStrategy(path, strategy('beta', 'engine beta one', { instrument: 'EUR/USD', granularity: 'M5', dedicated: true }));
  strategy('gone', 'engine gone one');
  for (const n of ['one', 'two', 'three']) saveMemory(path, { content: `engine memory ${n}`, source: 'manual' });
  activateGatePrompt(path, saveGatePrompt(path, { gate: 'filter', prompt: 'engine filter one' }).id);
  saveGatePrompt(path, { gate: 'recheck', prompt: 'engine recheck one' });
  const cfg = botConfig({}, fileURLToPath(new URL('../config/spreads.json', scripts)));
  openPosition(path, cfg, { instrument: 'EUR/USD', side: 'long', notional: 1000, price: 1.1, granularity: 'M5' });
} else if (mode === 'later') {
  deleteStrategy(path, listStrategies(path).find((s) => s.name === 'gone').id);
  activateStrategy(path, strategy('beta', 'engine beta two'));
  activateStrategy(path, strategy('solo', 'engine solo one'));
  saveMemory(path, { content: 'engine memory four' });
  activateGatePrompt(path, saveGatePrompt(path, { gate: 'recheck', prompt: 'engine recheck two' }).id);
} else {
  const db = join(path, 'candles.db');
  const settings = JSON.parse(readFileSync(join(path, 'settings.json'), 'utf8'));
  const strategies = listStrategies(db, { includeArchived: true })
    .map((s) => ({ ...s, ...withDb(db, (d) => d.prepare('SELECT prompt, spec FROM strategies WHERE id=?').get(s.id)) }));
  const active = {};
  for (const { name } of strategies) active[name] = activeStrategyByName(db, name)?.version ?? 0;
  for (const gate of ['filter', 'recheck']) active[gate] = activeGatePrompt(db, gate)?.version ?? 0;
  const bots = {};
  for (const combo of settings.watchers.split(',')) bots[combo] = resolveBotFor(settings, ...combo.split('|'), db);
  console.log(JSON.stringify({ strategies, memories: listMemories(db, { includeArchived: true }), prompts: listGatePrompts(db), active, bots }));
}
