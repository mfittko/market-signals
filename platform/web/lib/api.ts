import type { z } from 'zod';
import { checkContract, type Decision, type DeskAgent, type Run } from './contract.ts';

// The desk and run detail shapes are inferred from the runtime-checked schemas in contract.ts.
export type { Agent, Attempt, Decision, DeskAgent, DeskRow, Run, RunDetail, RunEvent, Runtime, Status, Tripwire, Validation } from './contract.ts';

export type RunRow = Run & {
  agentName: string;
  runtime: string;
  instrument: string;
  granularity: string;
  event: string;
  source: string;
  snapshotTakenAt: string;
};

// model-backed runtimes
export const isModelAgent = (a: { runtime: string }) => a.runtime === 'llm' || a.runtime === 'claude-code';

// Only a mode the console knows gets a label; anything else must not read as a safe or positive state.
export const modeLabel = (mode?: string) => (mode === 'shadow' ? 'Paper trading only' : 'Mode unknown');

export type Health = {
  ok: boolean;
  mode: string;
  build?: { commit: string; dirty: boolean; builtAt: string | null };
  stats: {
    byStatus: Record<string, number>;
    shadow: Record<string, number>;
    invalidProposals: number;
    queueDepth: number;
    workers: { id: string; runtimes: string[]; online: boolean; lastSeen: string; capabilities: Record<string, any> }[];
    oldestQueuedSeconds: number;
    leases: { running: number; expiringSoon: number; expired: number };
    cancelRequested: number;
  };
  monitor: { intervalSeconds: number; lastPassAgeSeconds: number | null };
  spend: { todayUsd: number; capUsd: number };
  degraded: { name: string; detail: string }[];
  botModelCalls: boolean; // the switch for the paid decisions of the paper bots
  oandaOff?: boolean; // the operator switched the prices of OANDA off
  // With a login configured, a request without a session gets a short answer without the bots.
  bots?: { combo: string; lastDecisionAt: string | null; ageMin: number | null; pause: BotPause | null; lastSkip: BotSkip | null }[];
  halted: boolean | null; // null means an unseeded account
  llm: { lastOkAt: string | null };
};
// The active pause of one paper bot. The id is the one that the resume route takes.
export type BotPause = { id: number; at: string; reason: string; loss: number; limit: number; startingBalance: number };
// The last bar that one paper bot skipped since the start of the api: the start of the bar and the reason as logged.
export type BotSkip = { bar: string; reason: string };

// The parts of the answer of /paper-preview that the page Bots shows. With cash, the amounts of the trade stay except the loss,
// and with every other refusal none is set.
export type PaperPreview = { freeCash: number; openPositions: number; maxPositions: number; lockedOnInstrument: number } & (
  | { refusal: null; size: number; locked: number; limit: 'trade' | 'instrument'; limitPct: number; lossPerPercent: number }
  | { refusal: 'cash'; locked: number }
  | { refusal: 'halted' | 'positions' | 'trade' | 'instrument' });

// LoginPage replaces the console on this event. Every request whose answer can ask for a login passes the code of a failure here.
export const LOGIN_REQUIRED = 'ms-login-required';
export const askLogin = (code: unknown) => { if (code === 'login_required') dispatchEvent(new Event(LOGIN_REQUIRED)); };

// With a schema, a successful response must carry the supported contract version and parse, or the call
// throws a ContractError. Without one, the body is returned unchecked.
export async function api<S extends z.ZodType>(path: string, init: RequestInit | undefined, schema: S): Promise<z.output<S>>;
export async function api<T>(path: string, init?: RequestInit): Promise<T>;
export async function api(path: string, init?: RequestInit, schema?: z.ZodType): Promise<unknown> {
  const res = await fetch(`/api/v1${path}`, { ...init, headers: { 'content-type': 'application/json', ...(init?.headers ?? {}) }, cache: 'no-store' });
  let body: any = {}, isJson = true;
  try { body = await res.json(); } catch { isJson = false; }
  if (!res.ok) {
    askLogin(body.code);
    throw Object.assign(new Error(body.error ? `${body.error}${body.hint ? `: ${body.hint}` : ''}` : `request failed (${res.status})`), { status: res.status, code: body.code, body });
  }
  if (!isJson) init?.signal?.throwIfAborted(); // a body that stalls until the limit of the caller is no empty answer
  return schema ? checkContract(schema, path, res.headers.get('X-MS-Contract'), body, isJson) : body;
}

// api() gives {} for a body that is not JSON. Without a state, such an answer would show a paused bot as on, so it counts as a failed read.
export async function readHealth(init?: RequestInit): Promise<Health> {
  const health = await api<Health | null>('/health', init);
  if (typeof health?.ok !== 'boolean') throw new Error('the answer holds no state');
  return health;
}

// The next live request after the code candles_loading. It joins the read that the api still runs.
export const LOADING_RETRY_MS = 2000;

// A failed api() call carries the response status, its machine-readable code and the parsed body.
export type ApiError = Error & { status?: number; code?: string; body?: Record<string, unknown> };

export function describe(d?: Decision | null): string {
  if (!d) return '';
  if (d.action === 'hold') return 'hold';
  if (d.action === 'close') return `close #${d.positionId}`;
  if (d.action === 'tighten_stop') return `tighten stop on #${d.positionId} to ${d.newStop}`;
  if (d.action === 'set_tripwires') return `set ${d.tripwires?.length ?? 0} tripwires on #${d.positionId}`;
  if (d.action !== 'open') return String(d.action);
  const parts = [`open ${d.side}`];
  if (d.notional) parts.push(d.notional.toFixed(2));
  return parts.join(' ');
}

// The engine's decision arrives wrapped ({decision, executed, error}) or bare.
export function engineDecision(r: Pick<Run, 'legacyDecision'>): Decision | undefined {
  const l = r.legacyDecision;
  if (!l) return undefined;
  return l.decision ?? (l.action ? { ...l, action: l.action } : undefined);
}

export type InstrumentDetail = {
  botState: {
    configured: boolean; enabled: boolean; halted: boolean | null; strategyName: string | null; strategyRef: string | null;
    openPosition: { side: 'long' | 'short'; unrealized: number } | null;
  };
  botDecisions: Record<string, { action: string; outcome: 'successful' | 'failed' | null }>;
  symbol: string; slug: string; name: string; market: string; granularity: string;
  granularities: { granularity: string; candles: number; last: string | null }[];
  candles: { time: string; open: number; high: number; low: number; close: number; volume: number }[];
  signals: { granularity: string; time: string; kind: string; signal: string; price?: number; verdict?: string; reason?: string }[];
  trades: { positionId: number; granularity?: string; side: 'long' | 'short'; entryPrice: number; entryTime: string; closePrice: number; closeTime: string; realized: number; closeReason: string; strategyHash?: string }[];
  agents: DeskAgent[];
};

export const money = (v: number) => `${v >= 0 ? '+' : '−'}${Math.abs(v).toFixed(2)}`;

export type ShadowPosition = {
  id: number; agentId: string; runId: number; instrument: string; granularity: string; side: 'long' | 'short';
  notional: number; entryPrice: number; entryTime: string; initialStop: number; stop: number; target?: number;
  plan: { maxBars?: number; trail?: { kind: string; mult?: number }; tripwires?: Array<Record<string, any>> };
  barsHeld: number; best: number; lastClose: number; status: 'open' | 'closed'; exitPrice?: number; exitTime?: string;
  exitReason?: string; realized?: number; wakes: number; failedWakes: number; needsAttention: boolean;
};
export type PositionEvent = { id: number; at: string; kind: string; payload: Record<string, any> };
export const slugOf = (instrument: string) => instrument.toLowerCase().replace('/', '-');
// Whether an instrument, by its symbol or slug, belongs to another source than OANDA, so it has no agents, predictions and alert rules. Mirrors settings.NoSignals.
export const noSignals = (market: string) => /^(ALP|ALA|MAS)[/-]/i.test(market);
// The timeframes that "Add bot" and the strategy wizard offer for an instrument. An instrument without any cannot have a bot.
export const botGrans = (symbol: string) => (symbol.startsWith('ALP/') ? ['M5', 'M15', 'M30'] : noSignals(symbol) ? [] : ['M1', 'M5', 'M15', 'H1']);
// The chosen timeframe after a change of the instrument. It stays while the operator searches for another one, without a symbol.
export const keptGran = (symbol: string, gran: string) => (!symbol || botGrans(symbol).includes(gran) ? gran : 'M5');
// The hidden instruments of the setting oandaHidden. A value that the api refuses counts as not stored. Mirrors symbols in settings/schema.go.
export const hiddenOf = (stored: unknown): string[] =>
  (Array.isArray(stored) && stored.length <= 200 && stored.every((s) => typeof s === 'string' && /^[A-Za-z0-9][A-Za-z0-9/_]{0,31}$/.test(s) && !noSignals(s)) ? stored : []);
