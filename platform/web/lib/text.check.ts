// Wrong examples for `pnpm typecheck`, which fails when one of them has no error any more. No page imports this file.
import type { Text, Texts } from './text.ts';

// @ts-expect-error a text without an entry
export const unknown: Text = 'x';
// @ts-expect-error an entry without French
export const incomplete = { x: ['x', 'x'] } satisfies Texts;
