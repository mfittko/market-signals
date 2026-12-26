'use client';
import { useEffect, useRef, useState } from 'react';
import { readChat, type Draft, type Memory } from '@/lib/chat-stream';
import Markdown from 'react-markdown';
import remarkGfm from 'remark-gfm';
import { useAddressed } from '@/lib/alerts';
import { api, askLogin, type ApiError } from '@/lib/api';
import { Card } from '@/components/ui';
import { Microphone } from '@/components/Microphone';
import { RuleDraft } from '@/components/RuleDraft';

type Thread = { id: string; title: string; created_at: string; deletable: boolean };
type Tool = { name: string; state: 'running' | 'done' };
type Msg = {
  id: string; role: 'user' | 'assistant'; content: string; unconfirmed?: boolean;
  tools?: Tool[]; memories?: (Memory & { outcome?: string })[]; drafts?: Draft[];
};

const failure = (e: unknown) => e instanceof Error ? e.message : String(e);

const short = (iso: string) => new Date(iso).toLocaleDateString([], { month: 'short', day: 'numeric' });

// InstrumentPage remounts this panel on each instrument or timeframe change.
export function ChatPanel({ symbol, granularity }: { symbol: string; granularity: string }) {
  const [threads, setThreads] = useState<Thread[]>([]);
  const [listError, setListError] = useState<string | null>(null);
  const [threadId, setThreadId] = useState<string | null>(null);
  const [history, setHistory] = useState<'ready' | 'loading' | 'failed'>('ready');
  const [saving, setSaving] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const selected = threads.find(t => t.id === threadId);
  const deleted = useRef(new Set<string>());
  const [msgs, setMsgs] = useState<Msg[]>([]);
  const [text, setText] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const abort = useRef<AbortController | null>(null);
  const log = useRef<HTMLDivElement>(null);
  const input = useRef<HTMLTextAreaElement>(null);
  const q = new URLSearchParams({ instrument: symbol, granularity }).toString();
  useAddressed('chat', 'center');

  useEffect(() => {
    const ctl = new AbortController();
    api<{ threads: Thread[] }>(`/chat/threads?${q}`, { signal: ctl.signal }).then(({ threads }) => {
      ctl.signal.throwIfAborted();
      if (!Array.isArray(threads)) throw new Error('Invalid conversation list.');
      // The initial list can arrive after a new conversation was created and deleted.
      const live = threads.filter(t => !deleted.current.has(t.id));
      setThreads(current => [...current, ...live.filter(t => !current.some(c => c.id === t.id))]);
    }).catch(e => { if (!ctl.signal.aborted) setListError(failure(e)); });
    return () => { ctl.abort(); abort.current?.abort(); };
  }, [q]);

  const open = async (id: string | null) => {
    abort.current?.abort();
    setThreadId(id); setBusy(false); setSaving(false); setError(null);
    setMsgs([]); setHistory(id === null ? 'ready' : 'loading');
    if (threadId !== id) setText('');
    if (id === null) return;
    const ctl = new AbortController();
    abort.current = ctl;
    try {
      const r = await api<{ messages: Msg[] }>(`/chat/threads/${encodeURIComponent(id)}/messages?${q}`, { signal: ctl.signal });
      ctl.signal.throwIfAborted();
      setMsgs(r.messages.filter(m => m.role === 'user' || m.role === 'assistant')
        .map(({ id, role, content }) => ({ id, role, content })));
      setHistory('ready');
    } catch (e) {
      if (!ctl.signal.aborted) { setHistory('failed'); setError(failure(e)); }
    }
  };

  const remove = async () => {
    if (!selected?.deletable || busy || saving || deleting || history !== 'ready') return;
    if (!confirm(`Delete “${selected.title}” for ${symbol} · ${granularity}?\n\nThis removes the conversation and its messages. Importing the legacy source again can restore imported history.`)) return;
    const ctl = new AbortController();
    abort.current = ctl;
    setDeleting(true); setError(null);
    try {
      const result = await api<{ ok: boolean }>(`/chat/threads/${encodeURIComponent(selected.id)}?${q}`, {
        method: 'DELETE', signal: ctl.signal,
      });
      ctl.signal.throwIfAborted();
      if (result.ok !== true) throw new Error('Deletion was not confirmed. Reload to check the conversation.');
      deleted.current.add(selected.id);
      setThreads(ts => ts.filter(t => t.id !== selected.id));
      setThreadId(null); setMsgs([]); setText('');
    } catch (e) {
      if (!ctl.signal.aborted) setError(failure(e));
    } finally { if (!ctl.signal.aborted) setDeleting(false); }
  };

  useEffect(() => { log.current?.scrollTo({ top: log.current.scrollHeight }); }, [msgs]);

  // Seconds since the question was sent, so a slow reply reads as slow, not stuck.
  const [elapsed, setElapsed] = useState(0);
  useEffect(() => {
    if (!busy) return;
    const t0 = Date.now();
    setElapsed(0);
    const t = setInterval(() => setElapsed(Math.floor((Date.now() - t0) / 1000)), 1000);
    return () => clearInterval(t);
  }, [busy]);

  const send = async (e: React.FormEvent) => {
    e.preventDefault();
    const message = text.trim();
    if (!message || history !== 'ready' || busy || saving || deleting || text.length > 4000) return;
    setText(''); setError(null); setBusy(true);
    const ctl = new AbortController();
    abort.current = ctl;
    const draftId = `draft:${msgs.length}`, questionId = `question:${msgs.length}`;
    const update = (patch: Partial<Msg>) => setMsgs(ms => ms.map(m => m.id === draftId ? { ...m, ...patch } : m));
    setMsgs(m => [...m, { id: questionId, role: 'user', content: message, unconfirmed: true }, { id: draftId, role: 'assistant', content: '' }]);
    try {
      const res = await fetch('/api/v1/chat', {
        method: 'POST', signal: ctl.signal, headers: { 'content-type': 'application/json' },
        body: JSON.stringify({ message, instrument: symbol, granularity, threadId, tz: Intl.DateTimeFormat().resolvedOptions().timeZone }),
      });
      if (!res.ok || !res.body) {
        const b = await res.json().catch(() => ({}));
        askLogin(b.code);
        throw new Error(b.error || `chat failed (${res.status})`);
      }
      let content = '';
      const tools: Tool[] = [];
      const { reply, memories, drafts } = await readChat(res.body, ctl.signal, ev => {
        if (ev.type === 'thread') {
          setThreadId(ev.id);
          const thread = { id: ev.id, title: ev.title, created_at: new Date().toISOString(), deletable: true };
          setThreads(ts => [thread, ...ts.filter(t => t.id !== ev.id)]);
        } else if (ev.type === 'turn') {
          setMsgs(ms => ms.map(m => m.id === questionId ? { ...m, id: ev.id, unconfirmed: false } : m));
        } else if (ev.type === 'tool') {
          if (ev.state === 'running') tools.push(ev);
          else tools[tools.length - 1] = ev;
          update({ tools: [...tools] });
        } else if (ev.type === 'delta') {
          content += ev.text;
          update({ content });
        }
      });
      ctl.signal.throwIfAborted();
      update({ content: reply, memories, drafts });
    } catch (err) {
      if (ctl.signal.aborted) return;
      ctl.abort();
      setError(`${failure(err)} Check Settings for an enabled OpenAI, OpenAI-compatible or Claude Code model.`);
      setMsgs(ms => ms.filter(m => m.id !== draftId));
    } finally { if (abort.current === ctl) setBusy(false); }
  };

  const stop = (e: React.MouseEvent<HTMLButtonElement>) => {
    e.preventDefault(); // React can reuse this button for Send before the click finishes.
    abort.current?.abort();
    setBusy(false);
    setMsgs(ms => [...ms.slice(0, -1), { ...ms[ms.length - 1], content: '(stopped)', tools: [] }]);
  };

  const confirmMemory = async (id: string) => {
    const ctl = new AbortController();
    abort.current = ctl;
    setSaving(true); setError(null);
    const finish = (outcome: string) => setMsgs(ms => ms.map(m => ({
      ...m, memories: m.memories?.map(p => p.id === id ? { ...p, outcome } : p),
    })));
    try {
      await api('/chat/confirm', {
        method: 'POST', signal: ctl.signal,
        body: JSON.stringify({ id, threadId, instrument: symbol, granularity }),
      });
      ctl.signal.throwIfAborted();
      finish('Memory saved');
    } catch (e) {
      if (ctl.signal.aborted) return;
      if ((e as ApiError).status === 404) finish('Proposal expired or already used');
      else setError(failure(e));
    } finally { if (!ctl.signal.aborted) setSaving(false); }
  };

  return (
    <Card title="Ask the copilot" aside={<span className="muted small">{symbol} · {granularity}</span>}>
      <div className="chat-bar">
        <select aria-label="Conversation" disabled={deleting} value={threadId ?? ''} onChange={(e) => void open(e.target.value || null)}>
          <option value="">New conversation</option>
          {threads.map((t) => <option key={t.id} value={t.id}>{short(t.created_at)} · {t.title}</option>)}
        </select>
        {selected?.deletable && <button className="ghost" onClick={remove} disabled={busy || saving || deleting || history !== 'ready'}>Delete</button>}
      </div>
      {listError && <div className="msg err" role="alert">Could not load conversations. {listError}</div>}
      <div className="chat-log" ref={log} role="log" aria-live="polite" aria-label="Conversation">
        {history === 'loading' && <p role="status">Loading conversation…</p>}
        {history === 'failed' && <button onClick={() => void open(threadId)}>Retry conversation</button>}
        {history === 'ready' && msgs.length === 0 && <p className="muted small">Ask about this chart. The copilot sees recent candles, signals and your standing rules. It cannot place trades.</p>}
        {msgs.map((m, i) => (
          <div key={m.id} className={`bubble ${m.role}`}>
            <div className="small muted">{m.role === 'user' ? 'You' : 'Copilot'}{m.unconfirmed && ' · Delivery unconfirmed'}</div>
            {m.tools && m.tools.length > 0 && (
              <ul className="tools" aria-label="Tools used">
                {m.tools.map((t, index) => (
                  <li key={index} className={t.state}><span className="dot" aria-hidden="true" />{t.name}<span className="sr-only"> {t.state}</span></li>
                ))}
              </ul>
            )}
            {busy && i === msgs.length - 1 && !m.content && (
              <div className="small muted think"><span className="dot pulse" aria-hidden="true" />{m.tools?.some((t) => t.state === 'running') ? 'Fetching data' : m.tools?.length ? 'Reading the results' : 'Thinking'}… {elapsed}s</div>
            )}
            {m.role === 'assistant' && m.content
              ? <div className="bubble-t md"><Markdown remarkPlugins={[remarkGfm]} disallowedElements={['img']} components={{ a: ({ node: _n, ...p }) => <a {...p} target="_blank" rel="noreferrer noopener" /> }}>{m.content}</Markdown></div>
              : m.content ? <div className="bubble-t">{m.content}</div> : null}
            {m.memories?.map(p => (
              <div key={p.id} className="bubble-t">
                <p>Proposed memory (weight {p.weight})</p>
                <p>{p.content}</p>
                {p.outcome ? <span role="status">{p.outcome}</span> :
                  <button disabled={saving || busy || deleting} onClick={() => void confirmMemory(p.id)}>Confirm memory</button>}
              </div>
            ))}
            {m.drafts?.map((d, index) => <RuleDraft key={index} draft={d} />)}
          </div>
        ))}
      </div>
      {error && <div className="msg err" role="alert">{error}</div>}
      {text.length > 4000 && <div className="msg err" role="alert">Shorten the message to 4000 characters before sending.</div>}
      <form id="chat" onSubmit={send} className="chat-form">
        <textarea ref={input} disabled={deleting} value={text} onChange={(e) => setText(e.target.value)} rows={2} maxLength={4000} aria-label="Message" placeholder="What is the setup here?"
          onKeyDown={(e) => { if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) void send(e); }} />
        {!busy && !deleting && <Microphone key={`${q}:${threadId}`} onError={setError} onText={(words) => {
          setText((draft) => draft ? `${draft} ${words}` : words);
          input.current?.focus();
        }} />}
        {busy ? <button type="button" className="ghost" onClick={stop}>Stop</button> : <button type="submit" disabled={history !== 'ready' || saving || deleting || !text.trim() || text.length > 4000}>Send</button>}
      </form>
    </Card>
  );
}
