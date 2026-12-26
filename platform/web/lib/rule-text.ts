import type { AlertRule } from './contract.ts';

type Condition = AlertRule['conditions'][number];

// The kinds that compare with a threshold. The api sends a threshold of 0 for every other kind and refuses another value.
export const THRESHOLD_LABEL: Record<string, string> = {
  volume_ratio: 'Volume threshold, times the average',
  rsi: 'RSI threshold, 0 to 100',
  atr_distance: 'Distance threshold in ATR, negative is below',
  vwap_distance: 'Distance threshold in ATR, negative is below',
  extreme_distance: 'Distance threshold in ATR',
};

const REFERENCE: Record<string, string> = { ema20: 'EMA 20', ema50: 'EMA 50', ema200: 'EMA 200' };

// The distance is signed: a close below the reference has a negative one.
function distance(c: Condition, reference: string): string {
  const atLeast = c.comparator === '>=', atr = `${Math.abs(c.threshold)} ATR`;
  if (c.threshold === 0) return `the bar closes at or ${atLeast ? 'above' : 'below'} ${reference}`;
  if (c.threshold > 0) return atLeast ? `the bar closes at least ${atr} above ${reference}` : `the bar closes at most ${atr} above ${reference}, or below it`;
  return atLeast ? `the bar closes at most ${atr} below ${reference}, or above it` : `the bar closes at least ${atr} below ${reference}`;
}

export function conditionText(c: Condition): string {
  const reference = c.reference === 'level' ? String(c.level) : REFERENCE[c.reference ?? ''] ?? 'VWAP';
  switch (c.kind) {
    case 'close_beyond': return `the bar closes ${c.dir} ${c.level}`;
    case 'price_cross': return `the price reaches ${c.level} from ${c.dir === 'up' ? 'below' : 'above'}`;
    case 'volume_ratio': return `volume is at least ${c.threshold} times the average of the 20 bars before`;
    case 'rsi': return `RSI is at ${c.comparator === '>=' ? 'least' : 'most'} ${c.threshold}`;
    case 'atr_distance':
    case 'vwap_distance': return distance(c, reference);
    case 'ema_position': return `the bar closes ${c.dir} ${reference}`;
    case 'extreme_distance': return `the bar closes at ${c.threshold === 0 ? '' : `most ${c.threshold} ATR ${c.reference === 'high' ? 'below' : 'above'} `}the 20-bar ${c.reference}`;
    case 'fresh_flip': return `the supertrend flips${c.filter === 'buy' || c.filter === 'sell' ? ` to ${c.filter}` : ''}`;
    case 'impulse': return `a volume impulse${c.filter === 'buy' ? ' up' : c.filter === 'sell' ? ' down' : ''} appears`;
    case 'news_escalation': return 'news escalates';
  }
  return `the condition ${c.kind} matches`;
}

export const modeText = (r: Pick<AlertRule, 'mode' | 'cooldownBars'>) =>
  r.mode === 'once' ? 'Fires once' : r.cooldownBars === 0 ? 'Fires on every match' : `Repeats, silent for ${r.cooldownBars} bar${r.cooldownBars === 1 ? '' : 's'} after a fire`;

export const conditionsText = (r: Pick<AlertRule, 'conditions'>) => r.conditions.map(conditionText).join(' and ');
export const firesWhen = (r: Pick<AlertRule, 'conditions'>) => `Fires when ${conditionsText(r)}.`;

export const UNWATCHED = 'This instrument and timeframe are not watched, so the rule is not evaluated.';
export const DELIVERY = 'Browser notifications follow the signal preference in Settings.';

// The pill label, its class and a sentence for a rule that cannot fire now.
export function ruleState({ state, reason, conditions }: Pick<AlertRule, 'state' | 'reason' | 'conditions'>): { label: string; cls: string; note?: string } {
  // a watch cannot repair a news rule, so its sentence comes first
  const news = conditions.some((c) => c.kind === 'news_escalation');
  const note = news ? 'News conditions are not available yet, so this rule never fires.' : reason === 'pair not watched' ? UNWATCHED : undefined;
  if (state === 'fired') return { label: 'Fired', cls: '', note };
  if (state === 'expired') return { label: 'Expired', cls: '', note };
  if (state === 'muted') return { label: 'Muted', cls: '', note };
  if (note) return { label: news ? 'Disabled' : 'Not watched', cls: 's-waiting_for_event', note };
  if (reason === '') return { label: 'Active', cls: 's-succeeded' };
  if (reason === 'waiting for data') return { label: 'Waiting for data', cls: 's-waiting_for_event', note: 'Price data that this rule needs is missing or not usable yet.' };
  return { label: 'Cannot fire', cls: 's-failed', note: `This rule cannot fire: ${reason}.` };
}

// The value of a datetime-local field, in the time zone of the browser.
export const localInput = (ms: number) => new Date(ms - new Date(ms).getTimezoneOffset() * 60000).toISOString().slice(0, 16);

// The body of a create or an edit. edits holds only the fields that the operator changed, as text: mode, cooldown, expires,
// and level or threshold with the index of its condition. An empty number becomes null in JSON, never 0.
export function ruleBody(rule: Omit<AlertRule, 'id' | 'muted' | 'state' | 'reason' | 'lastFire'>, edits: Record<string, string>) {
  const number = <T,>(key: string, stored: T) => (key in edits ? parseFloat(edits[key]) : stored);
  return {
    version: rule.version, instrument: rule.instrument, timeframe: rule.timeframe,
    mode: edits.mode ?? rule.mode,
    cooldownBars: number('cooldown', rule.cooldownBars),
    expiresAt: 'expires' in edits ? new Date(edits.expires).toISOString() : rule.expiresAt,
    conditions: rule.conditions.map((c, i) => ({ ...c, level: number(`level${i}`, c.level), threshold: number(`threshold${i}`, c.threshold) })),
  };
}
