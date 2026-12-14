const PERIOD = 20;

export function bollingerBands(candles: { close: number }[]) {
  return candles.map(({ close }, i) => {
    if (i < PERIOD - 1) return null;
    const window = candles.slice(i + 1 - PERIOD, i + 1);
    // Summing identical decimals can otherwise stretch rounding noise across a flat chart.
    if (window.every(c => c.close === close)) return { mid: close, upper: close, lower: close };
    const mid = window.reduce((sum, c) => sum + c.close, 0) / PERIOD;
    const variance = window.reduce((sum, c) => sum + (c.close - mid) ** 2, 0) / PERIOD;
    const offset = 2 * Math.sqrt(variance);
    return { mid, upper: mid + offset, lower: mid - offset };
  });
}
