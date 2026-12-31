// Runtime-checked response contracts for the desk and run detail flow. Unknown extra fields pass;
// required fields and the authority fields (run status, agent runtime, validation.committed, alert rule state
// and mode, watch state) fail closed.
import { z } from 'zod';

// The api sends this in X-MS-Contract on every /api/v1 response.
export const CONTRACT_VERSION = '1';

// A pilot response this console cannot trust: wrong version, not JSON, or the wrong shape.
export class ContractError extends Error {
  path: string;
  field: string;
  constructor(path: string, field: string, detail: string) {
    super(`The api answered ${path} in a form this console does not support (${field}: ${detail}). Rebuild and restart the console and the api from one commit.`);
    this.name = 'ContractError';
    this.path = path;
    this.field = field;
  }
}

export function checkContract<S extends z.ZodType>(schema: S, path: string, version: string | null, body: unknown, isJson: boolean): z.output<S> {
  if (version !== CONTRACT_VERSION) {
    throw new ContractError(path, 'X-MS-Contract', version == null ? 'no contract version' : `contract version ${version}, this console supports ${CONTRACT_VERSION}`);
  }
  if (!isJson) throw new ContractError(path, 'body', 'not JSON');
  const r = schema.safeParse(body);
  if (r.success) return r.data;
  const issue = r.error.issues[0];
  throw new ContractError(path, issue.path.map(String).join('.') || 'body', issue.message);
}

export const statusSchema = z.enum(['queued', 'running', 'waiting_for_event', 'awaiting_approval', 'succeeded', 'failed', 'cancelled', 'expired']);
export const runtimeSchema = z.enum(['mock', 'llm', 'claude-code']);

const tripwireSchema = z.object({
  kind: z.string(), level: z.number().optional(), dir: z.string().optional(), pct: z.number().optional(), atr: z.number().optional(),
  bars: z.number().optional(), minProfitAtr: z.number().optional(), minutes: z.number().optional(),
});

// action is display data: a rejected proposal with an unknown action is stored and must still show.
export const decisionSchema = z.object({
  action: z.string(),
  side: z.string().optional(),
  notional: z.number().optional(),
  stop: z.number().optional(),
  target: z.number().nullish(),
  positionId: z.number().optional(),
  reasoning: z.string().optional(),
  // wake actions on an open position
  newStop: z.number().optional(),
  tripwires: z.array(tripwireSchema).optional(),
});
export type Decision = z.output<typeof decisionSchema>;

const attribution = z.object({
  strategyId: z.int().nullable(), strategyName: z.string().nullable(), strategyDbVersion: z.int().nullable(),
});
const metric = z.number().nullable();
const count = z.int().nonnegative();
const interval = z.tuple([z.number(), z.number()]);
export const evaluationSchema = z.object({
  ok: z.literal(true), stale: z.boolean().nullable(),
  scoreboard: z.array(attribution.extend({
    strategyVersion: z.string().nullable(), trades: count, wins: count, losses: count,
    winRatePct: metric, avgWin: metric, avgLoss: metric, profitFactor: z.union([metric, z.literal('inf')]),
    totalRealized: z.number(), maxDrawdownPct: z.number(), days: count, meanR: metric, meanRInterval: interval.nullable(),
    baseline: z.object({ meanR: z.number(), excessR: z.number(), excessRInterval: interval, tradesNeeded: count.nullable() }).nullable(),
  })),
  baselines: z.object({
    window: z.object({ from: z.iso.datetime(), to: z.iso.datetime(), candles: count }),
    flipFollowing: z.object({ trades: count, winRatePct: metric, totalReturnPct: metric }),
    buyAndHold: z.object({ totalReturnPct: metric }),
  }).nullable(),
  gateDisagreement: z.object({ checked: count, disagreements: count }).nullable(),
  axisExpectancy: z.record(z.string(), z.record(z.string(), z.object({ signals: count, expectancyPct: metric }))).nullable(),
  audit: z.array(attribution.extend({
    id: z.int(), at: z.iso.datetime(), action: z.string(), reason: z.string().nullable(), decision: decisionSchema.nullable(),
    skip: z.string().optional(), // why the ledger refused this decision
    instrument: z.string().nullable(), granularity: z.string().nullable(), event: z.string().nullable(),
  })),
});
export type Evaluation = z.output<typeof evaluationSchema>;

// The paper bot against each agent. An agent without from has no sample on its pair yet, so its checks are empty. Durations are in seconds.
const spread = z.object({ median: z.number(), maximum: z.number() }).nullable();
export const shadowSchema = z.object({
  ok: z.literal(true), start: z.iso.datetime(), events: count,
  agents: z.array(z.object({
    id: z.string(), name: z.string(), instrument: z.string(), granularity: z.string(), from: z.iso.datetime().optional(),
    missing: count, late: count, pending: count, otherViolations: count, otherDuplicates: count,
    invalid: count, recovered: count, recoveredOk: count, freshness: spread, latency: spread, costUsd: z.number(),
    // more time can still pass a minimum
    checks: z.array(z.object({ name: z.string(), value: z.string(), limit: z.string(), minimum: z.boolean(), passed: z.boolean() })),
  })),
});
export type ShadowComparison = z.output<typeof shadowSchema>;

// The weekly strategy reviews, newest first. decision holds the numbers that gave the verdict, the other numbers are of the review time.
export const reviewsSchema = z.object({
  ok: z.literal(true),
  reviews: z.array(z.object({
    dueAt: z.iso.datetime(), reviewedAt: z.iso.datetime(), balanceResetAt: z.iso.datetime().nullable(),
    entries: z.array(z.object({
      name: z.string(), version: z.int(), pairs: z.array(z.string()), verdict: z.string(), reason: z.string(),
      trades: count, days: count, meanR: metric, excessR: metric,
      decision: z.object({ checkpoint: count, days: count, meanR: z.number(), excessR: z.number(), excessRInterval: interval }).nullable(),
    })),
  })),
});
export type Reviews = z.output<typeof reviewsSchema>['reviews'];

// One open trade of the index pullback forward test. The prices are null when the api could not read the index at its last check.
const swingTradeSchema = z.object({
  instrument: z.string(), entryTime: z.iso.datetime({ offset: true }), entryPrice: z.number().nullable(), price: z.number().nullable(),
});
export const swingSchema = z.object({ trades: z.array(swingTradeSchema), error: z.string().nullable() });
export type SwingTrade = z.output<typeof swingTradeSchema>;
export type Swing = z.output<typeof swingSchema>;

export const validationSchema = z.object({
  valid: z.boolean(), reasons: z.array(z.string()), freshnessSeconds: z.number(), priceUsed: z.number(), committed: z.boolean(),
});

// The engine stores its model's reply as sent, so a hold may carry null for fields it does not use.
const withoutNulls = (v: unknown) =>
  v && typeof v === 'object' && !Array.isArray(v) ? Object.fromEntries(Object.entries(v).filter(([, x]) => x !== null)) : v;

// The previous engine's decision, wrapped ({decision, executed, error}) or bare.
const legacyDecisionSchema = z.preprocess(withoutNulls, decisionSchema.partial().extend({
  decision: z.preprocess(withoutNulls, decisionSchema).optional(),
  executed: z.unknown().optional(),
  error: z.string().optional(),
}));

export const runSchema = z.object({
  id: z.number(),
  agentId: z.string(),
  snapshotId: z.number(),
  trigger: z.string(),
  status: statusSchema,
  attemptsMade: z.number(),
  maxAttempts: z.number(),
  followupsUsed: z.number(),
  cancelRequested: z.boolean(),
  waitReason: z.string().optional(),
  waitUntil: z.string().optional(),
  stopReason: z.string().optional(),
  proposal: decisionSchema.optional(),
  validation: validationSchema.optional(),
  // display only: a stored engine reply with a malformed field shows as no engine decision, never a ContractError
  legacyDecision: legacyDecisionSchema.nullish().catch(undefined),
  // the console strategy frozen at enqueue; absent when the paper bot's strategy governs
  strategy: z.object({ name: z.string(), version: z.number() }).optional(),
  comparison: z.string(),
  usage: z.record(z.string(), z.number()),
  createdAt: z.string(),
  updatedAt: z.string(),
  finishedAt: z.string().optional(),
});

export const agentSchema = z.object({
  id: z.string(),
  name: z.string(),
  instrument: z.string(),
  granularity: z.string(),
  runtime: runtimeSchema,
  model: z.string().optional(),
  strategyName: z.string().optional(),
  allowedTools: z.array(z.string()),
  budgets: z.record(z.string(), z.number()),
  enabled: z.boolean(),
});

const attemptSchema = z.object({
  id: z.number(), runId: z.number(), attemptNo: z.number(), workerId: z.string(), status: z.string(), toolCalls: z.number(),
  startedAt: z.string(), endedAt: z.string().optional(), error: z.string().optional(), usage: z.record(z.string(), z.number()),
});

const runEventSchema = z.object({
  id: z.number(), runId: z.number(), attemptId: z.number().optional(), kind: z.string(), payload: z.record(z.string(), z.any()), at: z.string(),
});

export const runDetailSchema = z.object({
  run: runSchema,
  agent: agentSchema,
  snapshot: z.object({
    id: z.number(), idemKey: z.string(), source: z.string(), event: z.string(), digest: z.string(), takenAt: z.string(),
    payload: z.record(z.string(), z.any()),
  }),
  attempts: z.array(attemptSchema),
  events: z.array(runEventSchema),
});

const deskAgentSchema = z.object({
  id: z.string(), name: z.string(), granularity: z.string(), runtime: runtimeSchema, strategy: z.string().optional(),
  enabled: z.boolean(), legacy: z.boolean(), lastRunId: z.number().optional(), lastStatus: statusSchema.optional(), lastAt: z.string().optional(),
  lastProposal: decisionSchema.optional(), lastValidation: validationSchema.optional(),
});

const deskRowSchema = z.object({
  symbol: z.string(), slug: z.string(), name: z.string(), market: z.string(), granularities: z.array(z.string()),
  dataThrough: z.string().optional(), live: z.boolean().optional(), stale: z.boolean().optional(), signals: z.number(), lastSignal: z.string().optional(),
  lastSignalAt: z.string().optional(), trades: z.number(), wins: z.number(), realized: z.number(), agents: z.array(deskAgentSchema),
});

// realized, trades and wins also count the instruments that the operator hides.
export const deskSchema = z.object({ instruments: z.array(deskRowSchema), realized: z.number(), trades: z.number(), wins: z.number() });

export const alertRulesSchema = z.object({
  rules: z.array(z.object({
    id: z.int(), version: z.number(), instrument: z.string(), timeframe: z.string(),
    // loose, because an edit sends each condition back whole
    conditions: z.array(z.looseObject({
      kind: z.string(), dir: z.string().optional(), level: z.number().optional(), reference: z.string().optional(),
      comparator: z.string().optional(), threshold: z.number(), filter: z.string().optional(),
    })),
    cooldownBars: z.number(), expiresAt: z.string(), mode: z.enum(['once', 'repeat']), muted: z.boolean(),
    mutedByCopilot: z.boolean().optional(), // the api sends it only when it is true
    state: z.enum(['active', 'muted', 'expired', 'fired']), reason: z.string(),
    lastFire: z.object({ barTime: z.string(), close: z.number(), delivery: z.string() }).nullable(),
  })),
});
export type AlertRule = z.output<typeof alertRulesSchema>['rules'][number];

export const watchesSchema = z.object({
  watches: z.array(z.object({
    id: z.int(), instrument: z.string(), openedAt: z.string(), deadline: z.string(), hardDeadline: z.string(),
    state: z.enum(['open', 'waiting for data', 'concluded', 'discarded']), outcome: z.string(),
    triggers: z.array(z.object({ granularity: z.string(), barTime: z.string(), signal: z.string(), arrivedAt: z.string() })).min(1),
    events: z.array(z.object({
      time: z.string(), close: z.number(), decision: z.string(), text: z.string(), delivery: z.string(),
      inputs: z.object({ judged: z.object({ signal: z.string() }), impulseOpen: z.number().nullable(), muted: z.string().optional() }),
    })),
  })),
});
export type Watch = z.output<typeof watchesSchema>['watches'][number];
export type WatchEvent = Watch['events'][number];

export type Status = z.output<typeof statusSchema>;
export type Runtime = z.output<typeof runtimeSchema>;
export type Tripwire = z.output<typeof tripwireSchema>;
export type Validation = z.output<typeof validationSchema>;
export type Run = z.output<typeof runSchema>;
export type Agent = z.output<typeof agentSchema>;
export type Attempt = z.output<typeof attemptSchema>;
export type RunEvent = z.output<typeof runEventSchema>;
export type RunDetail = z.output<typeof runDetailSchema>;
export type DeskAgent = z.output<typeof deskAgentSchema>;
export type DeskRow = z.output<typeof deskRowSchema>;

// The cancel body is discarded; the call checks only the contract version and that the body is JSON.
export const cancelSchema = z.unknown();
