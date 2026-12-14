import { z } from 'zod';

const id = z.string().min(1);
const memory = z.object({ type: z.literal('memory'), id, content: z.string(), weight: z.string() });
const progress = z.discriminatedUnion('type', [
  z.object({ type: z.literal('thread'), id, title: z.string() }),
  z.object({ type: z.literal('turn'), id }),
  z.object({ type: z.literal('tool'), name: z.string(), state: z.enum(['running', 'done']) }),
  z.object({ type: z.literal('delta'), text: z.string() }),
]);
const frame = z.union([
  progress, memory,
  z.object({ type: z.literal('done'), reply: z.string().min(1) }),
  z.object({ type: z.literal('error'), error: z.string() }),
]);

export type Memory = z.infer<typeof memory>;

// Go flushes one JSON data line per event. Proposals become usable only after done.
export async function readChat(body: ReadableStream<Uint8Array>, signal: AbortSignal, update: (event: z.infer<typeof progress>) => void) {
  const reader = body.getReader(), decoder = new TextDecoder();
  const memories: Memory[] = [];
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
      if (event.type === 'done') return { reply: event.reply, memories };
      if (event.type === 'memory') memories.push(event);
      else update(event);
    }
  }
}
