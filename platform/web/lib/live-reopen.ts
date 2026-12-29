// A first open without a failed attempt before it loads nothing extra. Every other open refetches the run state and the news card.
export function refetchOnOpen(refetch: boolean): { tick: boolean; news: boolean } {
  return { tick: refetch, news: refetch };
}
