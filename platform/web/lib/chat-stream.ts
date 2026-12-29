import { z } from 'zod';
import { alertRulesSchema } from './contract.ts';
import { pageAddress } from './copilot-pages.ts';

const id = z.string().min(1);
const memory = z.object({ type: z.literal('memory'), id, content: z.string(), weight: z.string() });
const draft = z.object({
  type: z.literal('rule'), watched: z.boolean(),
  rule: alertRulesSchema.shape.rules.element.pick({ version: true, instrument: true, timeframe: true, conditions: true, cooldownBars: true, expiresAt: true, mode: true }),
});
// the label names the form or the filter, and a wrong value finds no control on the page
const fill = z.strictObject({ type: z.literal('fill'), label: z.string().min(1), fields: z.array(z.strictObject({ field: z.string().min(1), value: z.string() })).min(1) });
const open = z.object({ type: z.literal('open'), page: z.string(), id: z.string(), label: z.string().min(1) })
  .refine((e) => pageAddress(e.page, e.id)); // an unknown page or a malformed id is an invalid event
const change = z.strictObject({ type: z.literal('change'), id, label: z.string().min(1), state: z.enum(['on', 'off']) });
const progress = z.discriminatedUnion('type', [
  fill,
  z.object({ type: z.literal('thread'), id, title: z.string() }),
  z.object({ type: z.literal('turn'), id }),
  z.object({ type: z.literal('tool'), name: z.string(), state: z.enum(['running', 'done']) }),
  z.object({ type: z.literal('delta'), text: z.string() }),
  open, change,
]);
const frame = z.union([
  progress, memory, draft,
  z.object({ type: z.literal('done'), reply: z.string().min(1) }),
  z.object({ type: z.literal('error'), error: z.string() }),
]);

export type Fill = z.infer<typeof fill>;
export type Memory = z.infer<typeof memory>;
export type Draft = z.infer<typeof draft>;
export type Change = z.infer<typeof change>;
export type Target = Omit<z.infer<typeof open>, 'type'>;

// Go flushes one JSON data line per event. Proposals and drafts become usable only after done.
export async function readChat(body: ReadableStream<Uint8Array>, signal: AbortSignal, update: (event: z.infer<typeof progress>) => void) {
  const reader = body.getReader(), decoder = new TextDecoder();
  const memories: Memory[] = [], drafts: Draft[] = [];
  let buffer = '';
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
      if (event.type === 'done') return { reply: event.reply, memories, drafts };
      if (event.type === 'memory') memories.push(event);
      else if (event.type === 'rule') drafts.push(event);
      else update(event);
    }
  }
}
