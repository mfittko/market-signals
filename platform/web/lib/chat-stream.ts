import { z } from 'zod';
import { alertRulesSchema } from './contract.ts';
import { pageAddress } from './copilot-pages.ts';

const id = z.string().min(1), listed = alertRulesSchema.shape.rules.element;
const rule = listed.pick({ version: true, instrument: true, timeframe: true, conditions: true, cooldownBars: true, expiresAt: true, mode: true }).strict();
const stored = rule.extend({ muted: listed.shape.muted, lastFire: z.string().min(1).nullable() }); // the bar time of the last fire
// a card shows one change as the server read it, and an unknown action has no button
const card = { type: z.literal('card'), id, object: z.string().min(1), notes: z.array(z.string()) };
const draft = z.strictObject({ ...card, action: z.literal('draft_alert_rule'), old: stored.nullable(), new: rule, watched: z.boolean() });
const action = z.strictObject({ ...card, action: z.enum(['delete_alert_rule', 'save_memory']), old: z.union([z.string(), stored]).nullable(), new: z.string().min(1) });
const state = z.enum(['on', 'off']);
const toggle = z.strictObject({ ...card, action: z.enum(['switch_bot', 'switch_pair_messages']), old: state, new: state });
const version = z.string().regex(/^v\d+$/);
const activation = z.strictObject({ ...card, action: z.literal('activate_strategy'), old: version.nullable(), new: version });
const check = z.strictObject({ ...card, action: z.literal('start_check'), old: z.null(), new: z.literal('one run') });
// the label names the form or the filter, and a wrong value finds no control on the page
const fill = z.strictObject({ type: z.literal('fill'), label: z.string().min(1), fields: z.array(z.strictObject({ field: z.string().min(1), value: z.string() })).min(1) });
const open = z.object({ type: z.literal('open'), page: z.string(), id: z.string(), label: z.string().min(1) })
  .refine((e) => pageAddress(e.page, e.id)); // an unknown page or a malformed id is an invalid event
const change = z.strictObject({ type: z.literal('change'), id, label: z.string().min(1), state });
const progress = z.discriminatedUnion('type', [
  fill,
  z.object({ type: z.literal('thread'), id, title: z.string() }),
  z.object({ type: z.literal('turn'), id }),
  z.object({ type: z.literal('tool'), name: z.string(), state: z.enum(['running', 'done']) }),
  z.object({ type: z.literal('delta'), text: z.string() }),
  open, change,
]);
const frame = z.union([
  progress, draft, action, toggle, activation, check,
  z.object({ type: z.literal('done'), reply: z.string().min(1) }),
  z.object({ type: z.literal('error'), error: z.string() }),
]);

const spoken = z.union([
  frame,
  z.strictObject({ type: z.literal('ready') }),
  z.strictObject({ type: z.literal('speech') }),
  z.strictObject({ type: z.literal('notice'), text: z.string().min(1) }),
  z.strictObject({ type: z.literal('question'), text: z.string().min(1), page: z.string(), id: z.string(), speechInterrupts: z.boolean(), stopped: z.boolean().optional() }),
]);

export type Progress = z.infer<typeof progress>;
export type Spoken = z.infer<typeof spoken>;
// One JSON message of the voice route. It throws for an invalid one.
export const readSpoken = (text: string) => spoken.parse(JSON.parse(text));

export type Fill = z.infer<typeof fill>;
export type Draft = z.infer<typeof draft>;
export type Action = z.infer<typeof action> | z.infer<typeof toggle> | z.infer<typeof activation> | z.infer<typeof check>;
export type Change = z.infer<typeof change>;
export type Target = Omit<z.infer<typeof open>, 'type'>;

// Go flushes one JSON data line per event. A card becomes usable only after done, and an answer has at most one.
export async function readChat(body: ReadableStream<Uint8Array>, signal: AbortSignal, update: (event: Progress) => void) {
  const reader = body.getReader(), decoder = new TextDecoder();
  let buffer = '', card: Draft | Action | undefined;
  for (;;) {
    const { done, value } = await reader.read();
    signal.throwIfAborted();
    if (done) throw new Error('Chat interrupted before completion.');
    const lines = (buffer + decoder.decode(value, { stream: true })).split('\n\n');
    buffer = lines.pop()!;
    for (const line of lines) {
      let event: z.infer<typeof frame>;
      try { event = frame.parse(JSON.parse(line.replace(/^data: /, ''))); }
      catch { throw new Error('Invalid chat event.'); }
      if (event.type === 'error') throw new Error(event.error);
      if (event.type === 'done') return { reply: event.reply, card };
      if (event.type === 'card') card = event;
      else update(event);
    }
  }
}
