// An entry is an instrument and a timeframe, such as XAU/USD|M5. Anything else would corrupt the watcher list.
export const validPair = (key: string) => /^[^|,\s][^|,]*\|[A-Za-z0-9]+$/.test(key);

// Go reads a watcher entry by trimming its parts, keeping their case, and defaulting the
// timeframe to M5 only when the entry has no separator. Every console reader of the list uses this
// one rule, so a bare entry such as WTICO/USD shows as WTICO/USD|M5 everywhere. A stored value that is no string has no entries.
export function watcherEntries(csv: unknown): string[] {
  return (typeof csv === 'string' ? csv : '').split(',').map((c) => c.trim()).filter(Boolean).map((c) => {
    const [instrument, ...rest] = c.split('|');
    return `${instrument.trim()}|${rest.length ? rest[0].trim() : 'M5'}`;
  });
}

// Go mutes only an exact pair, so an entry of mutedPairs with more than one separator mutes nothing.
export const mutedEntries = (csv: unknown) =>
  watcherEntries(typeof csv === 'string' ? csv.split(',').filter((c) => c.split('|').length <= 2).join(',') : '');
