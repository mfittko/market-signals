// The styles of the strategy wizard and the prompt that its answers produce.
export type Style = { id: string; title: string; blurb: string; entry: string; adx: number; vol: number; exhaustion: boolean; htf: boolean; stop: number; rr: number };
export const STYLES: Style[] = [
  { id: 'trend', title: 'Trend following', blurb: 'Enter when the Supertrend flips with the trend already strong.',
    entry: 'Enter in the direction of a fresh Supertrend flip. The flip must be recent and the close must be on the flip side of the Supertrend line.', adx: 25, vol: 1, exhaustion: true, htf: true, stop: 1.5, rr: 2 },
  { id: 'breakout', title: 'Breakout', blurb: 'Enter when price breaks the 20-bar high or low on real volume.',
    entry: 'Enter when the close breaks the 20-bar high (long) or low (short) with the impulse axis confirming. Skip breaks that come after an extended run.', adx: 20, vol: 1.3, exhaustion: true, htf: true, stop: 1.2, rr: 2 },
  { id: 'reversion', title: 'Mean reversion', blurb: 'Fade a stretched move back toward VWAP or the mean.',
    entry: 'Enter against a stretched move when price is far from VWAP and RSI is above 70 for a short or below 30 for a long. An exhaustion veto confirms the stretched move and is not a reason to hold. Target a return toward VWAP.', adx: 0, vol: 0, exhaustion: false, htf: false, stop: 1, rr: 1.5 },
  { id: 'blank', title: 'Start blank', blurb: 'Write the entry rule yourself.', entry: '', adx: 0, vol: 0, exhaustion: true, htf: false, stop: 1.5, rr: 2 },
];

export type Answers = { name: string; instrument: string; granularity: string; direction: 'both' | 'long' | 'short'; style: string;
  entry: string; adx: number; vol: number; exhaustion: boolean; htf: boolean; stop: number; rr: number; maxBars: number };

// A second choice of the same style changes nothing, and a new style keeps an entry rule that the user wrote.
export function withStyle(f: Answers, s: Style): Answers {
  if (s.id === f.style) return f;
  const written = f.entry.trim() !== '' && f.entry !== STYLES.find((x) => x.id === f.style)?.entry;
  return { ...f, style: s.id, entry: written ? f.entry : s.entry, adx: s.adx, vol: s.vol, exhaustion: s.exhaustion, htf: s.htf, stop: s.stop, rr: s.rr };
}

export function buildPrompt(f: Answers): string {
  const dir = f.direction === 'both' ? 'Trade long and short.' : `Trade ${f.direction} only.`;
  const rules = [f.entry.trim()].filter(Boolean);
  if (f.adx > 0) rules.push(`Require ADX of at least ${f.adx}.`);
  if (f.vol > 0) rules.push(`Require a volume ratio of at least ${f.vol}.`);
  if (f.exhaustion) rules.push('Do not enter when the exhaustion axis vetoes the move.');
  if (f.htf) rules.push('Trade only with the higher-timeframe trend.');
  const hold = ['when any condition is unclear'];
  if (f.style === 'trend') hold.push('when the flip is stale');
  if (f.htf) hold.push('when the higher-timeframe trend disagrees');
  const lines = [
    `Strategy ${f.name} for ${f.instrument} on ${f.granularity}. ${dir}`,
    '',
    'Entry:', ...rules.map((r) => `- ${r}`),
    '',
    'Risk:',
    `- Place the stop ${f.stop} ATR from the entry, and beyond the nearest 20-bar extreme when that is further.`,
    ...(f.rr > 0 ? [`- Set the target at ${f.rr} times the stop distance.`] : []),
    ...(f.maxBars > 0 ? [`- Close the trade after ${f.maxBars} one-minute bars (${f.maxBars} minutes) without progress.`] : []),
    '',
    `Hold ${new Intl.ListFormat('en', { type: 'disjunction' }).format(hold)}.`,
  ];
  return lines.join('\n');
}
