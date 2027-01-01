'use client';
import { useEffect, useLayoutEffect, useRef, useState, type ReactNode } from 'react';
import { flushSync } from 'react-dom';
import { RULES_CHANGED } from '@/lib/alerts';
import { readChat, type Action, type Change, type Draft, type Fill, type Progress, type Target } from '@/lib/chat-stream';
import Markdown from 'react-markdown';
import remarkGfm from 'remark-gfm';
import { api, askLogin, type ApiError } from '@/lib/api';
import { t } from '@/lib/text';
import { ActionCard } from '@/components/ActionCard';
import { ConfirmDialog, Loading, returnFocus } from '@/components/ui';
import { Microphone } from '@/components/Microphone';
import { RuleDraft } from '@/components/RuleDraft';
import { VoiceBar, type Voice } from '@/components/Voice';

type Thread = { id: string; title: string; instrument: string | null; granularity: string | null; created_at: string; deletable: boolean };
type Tool = { name: string; state: 'running' | 'done' };
export type Place = Target & { href: string }; // a page with its full address
export type Leave = (to: Target & { href?: string }, opened?: (back?: Place) => void) => void;
export type FillIn = (event: Fill, at: Omit<Target, 'label'>, signal: AbortSignal, done: (filled: boolean) => void) => void;
type Msg = {
  fills?: { label: string; done?: boolean }[]; // the forms and filters that the answer filled in, or did not
  id: string; role: 'user' | 'assistant'; content: string; unconfirmed?: boolean;
  tools?: Tool[]; card?: Draft | Action; // the one change that waits for a click
  opened?: { label: string; done?: boolean; back?: Place }; // the page that the answer opened, or did not open
  change?: Change; // the one stored change that the answer made
};

const STOPPED = '(stopped)'; // in place of an answer that the operator ended

const failure = (e: unknown) => e instanceof Error ? e.message : String(e);

const short = (iso: string) => new Date(iso).toLocaleDateString([], { month: 'short', day: 'numeric' });

// A change that the copilot made, with its Undo. The line keeps its result until the conversation is loaded again.
function ChangeLine({ change: { id, label, state } }: { change: Change }) {
  const [result, setResult] = useState(''); // it takes the place of the button
  const [problem, setProblem] = useState('');
  const busy = useRef(false); // a guard instead of a disabled button, because a disabled button loses the focus
  const said = useRef<HTMLSpanElement>(null);
  useEffect(() => { if (result) returnFocus(said.current); }, [result]); // the clicked button is gone
  const undo = async () => {
    if (busy.current) return;
    busy.current = true; setProblem('');
    try {
      await api('/chat/undo', { method: 'POST', body: JSON.stringify({ id }) });
      setResult(`Undone. The rule is ${state === 'on' ? 'off' : 'on'} again.`);
    } catch (e) {
      const { status, message } = e as ApiError;
      // only a 4xx proves that nothing is stored
      if (status && status >= 400 && status < 500) setResult(`Nothing changed. ${message}`);
      else setProblem('No usable answer arrived, so the change may be undone. Check the Alerts page or press Undo again.');
    } finally { busy.current = false; dispatchEvent(new Event(RULES_CHANGED)); }
  };
  return (
    <div className="opened small">
      <span><strong>{label}</strong> was switched {state}.</span>
      {result ? <span ref={said} tabIndex={-1} role="status">{result}</span> : <button type="button" className="ghost" onClick={() => void undo()}>Undo</button>}
      {problem && <span role="alert">{problem}</span>}
    </div>
  );
}

type Props = {
  open: boolean; // a closed panel stays mounted
  view: { page: string; id?: string; instrument?: string; granularity?: string }; // of the page, sent with each question
  questions: string[]; // of the page, until the model gives better ones; a tap sends one
  waiting: boolean; // the page has not reported its chart yet
  voice: Voice;
  onClose: () => void;
  onLeave: Leave;
  onFill: FillIn;
  onSay: (text: string) => void; // to a screen reader while the panel is closed; an empty text lets it hear the same text again
  children: ReactNode; // what the copilot sees of the page
};

// The content of the panel: the title with its buttons, one conversation or the list of all, and the message field.
export function ChatPanel({ open: shown, view, questions, waiting, voice, onClose, onLeave, onFill, onSay, children }: Props) {
  const [listed, setListed] = useState(false); // the list stands in place of the conversation
  const [threads, setThreads] = useState<Thread[] | null>(null);
  const [listError, setListError] = useState<string | null>(null);
  const [doomed, setDoomed] = useState<Thread | null>(null);
  const [threadId, setThreadId] = useState<string | null>(null);
  const [start, setStart] = useState<string | null>(null); // the conversation as it was opened; the id that its first question gives does not change it
  const [found, setFound] = useState<Record<string, string[]>>({}); // the suggestions of the model, by the page and the last answer
  const [history, setHistory] = useState<'ready' | 'loading' | 'failed'>('ready');
  const [deleting, setDeleting] = useState(false);
  const [msgs, setMsgs] = useState<Msg[]>([]);
  const [text, setText] = useState('');
  const [busy, setBusy] = useState(false);
  const [dictating, setDictating] = useState(false); // a tapped suggestion would discard the recording
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState(''); // about a voice conversation that goes on
  const abort = useRef<AbortController | null>(null);
  const log = useRef<HTMLDivElement>(null);
  const away = useRef(new Map<Element, number>()); // the containers in which the operator scrolled away from the end, with their position
  const input = useRef<HTMLTextAreaElement>(null);
  const historyButton = useRef<HTMLButtonElement>(null);
  const dialog = useRef<HTMLDialogElement>(null);
  const voiceButton = useRef<HTMLButtonElement>(null);
  const asked = useRef(0); // the number of questions, for the ids of the new messages

  useEffect(() => () => abort.current?.abort(), []);
  const place = { ...view, loading: waiting };
  useEffect(() => voice.move(place), [voice.move, JSON.stringify(place)]);
  // each opening of the list reads it again, but a read during a deletion could bring the deleted row back
  useEffect(() => {
    if (!shown || !listed || deleting) return;
    const ctl = new AbortController();
    setThreads(null); setListError(null);
    api<{ threads: Thread[] }>('/chat/threads', { signal: ctl.signal }).then(({ threads }) => {
      ctl.signal.throwIfAborted();
      if (!Array.isArray(threads)) throw new Error('Invalid conversation list.');
      setThreads(threads);
    }).catch(e => { if (!ctl.signal.aborted) setListError(failure(e)); });
    return () => ctl.abort();
  }, [shown, listed, deleting]);

  const open = async (id: string | null) => {
    voice.end();
    abort.current?.abort();
    away.current.clear();
    setThreadId(id); setStart(id); setBusy(false); setError(null);
    setMsgs([]); setHistory(id === null ? 'ready' : 'loading');
    if (threadId !== id) setText('');
    if (id === null) return;
    const ctl = new AbortController();
    abort.current = ctl;
    try {
      const r = await api<{ messages: Msg[] }>(`/chat/threads/${encodeURIComponent(id)}/messages`, { signal: ctl.signal });
      ctl.signal.throwIfAborted();
      setMsgs(r.messages.filter(m => m.role === 'user' || m.role === 'assistant')
        .map(({ id, role, content }) => ({ id, role, content })));
      setHistory('ready');
    } catch (e) {
      if (!ctl.signal.aborted) { setHistory('failed'); setError(failure(e)); }
    }
  };

  // The clicked button goes away, and History shows again what it hid.
  const pick = (id: string) => {
    setListed(false);
    if (id !== threadId || history === 'failed') void open(id); // the shown one keeps its running answer and its drafts
    historyButton.current?.focus();
  };

  const occupied = busy || deleting || history === 'loading'; // a request of the shown conversation runs
  const held = occupied || waiting || !!voice.state || history !== 'ready'; // no question can leave
  const blocked = held || !text.trim() || text.length > 4000; // the typed one cannot leave
  const remove = async ({ id }: Thread) => {
    if (occupied) return;
    if (id === threadId) voice.end();
    const ctl = new AbortController();
    abort.current = ctl;
    setDeleting(true); setError(null);
    try {
      const result = await api<{ ok: boolean }>(`/chat/threads/${encodeURIComponent(id)}`, {
        method: 'DELETE', signal: ctl.signal,
      });
      ctl.signal.throwIfAborted();
      if (result.ok !== true) throw new Error('Deletion was not confirmed. Reload to check the conversation.');
      if (id === threadId) { setThreadId(null); setStart(null); setMsgs([]); setText(''); setHistory('ready'); }
    } catch (e) {
      if (ctl.signal.aborted) return;
      setError(failure(e));
    }
    flushSync(() => setDeleting(false)); // a disabled button takes no focus
    returnFocus(historyButton.current); // the new read of the list removes the clicked row, also after a failure
  };

  // The suggestions belong to the page and to the last complete answer, or to the start of the conversation. The newest known
  // ones of this conversation on this page are shown. A stopped or a failed answer gives no new point, so it causes no request.
  // An answer has the id of its question, because its own id differs after the conversation is loaded again.
  const points = [start, ...msgs.flatMap((m, i) => m.role === 'assistant' && m.content && m.content !== STOPPED ? [(msgs[i - 1]?.role === 'user' ? msgs[i - 1] : m).id] : [])]
    .map((id) => JSON.stringify([view, id])).reverse();
  const [point] = points;
  const suggestions = points.map((p) => found[p]).find(Boolean) ?? questions;
  const answered = useRef(new Set<string>()); // each point is asked once, also after an error
  const group = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!shown || held || answered.current.has(point)) return;
    const ctl = new AbortController();
    const wait = setTimeout(async () => { // so that quick page changes cost one call
      try {
        const { suggestions: next } = await api<{ suggestions: unknown }>('/chat/suggestions', {
          // without a complete answer the reply belongs to the start, so it must not see a stopped first question
          method: 'POST', signal: ctl.signal, body: JSON.stringify({ ...view, threadId: points.length > 1 ? threadId : start, tz: Intl.DateTimeFormat().resolvedOptions().timeZone }),
        });
        // the keyboard keeps the suggestion that it stands on
        if (!ctl.signal.aborted && Array.isArray(next) && next.length === 3 && next.every((q) => typeof q === 'string') && !group.current?.contains(document.activeElement)) {
          setFound((all) => ({ ...all, [point]: next }));
        }
      } catch { /* the operator did not ask for it, so the present ones stay without a message */ }
      if (!ctl.signal.aborted) answered.current.add(point);
    }, 1000);
    return () => { clearTimeout(wait); ctl.abort(); };
  }, [shown, held, point]);

  // In a low panel the parent of the conversation scrolls, up to the end of the last answer, and the questions follow below it.
  const endOf = (el: Element) => Math.max(0, (el === log.current ? el.scrollHeight : log.current!.offsetHeight + 8) - el.clientHeight); // with the padding
  const scrolled = ({ currentTarget: el }: React.UIEvent) => {
    if (endOf(el) - el.scrollTop > 2) away.current.set(el, el.scrollTop); // 2 px for rounding
    else away.current.delete(el);
  };
  const writing = busy && !!msgs.at(-1)?.content; // the text of the answer is not complete yet
  useLayoutEffect(() => away.current.clear(), [shown, listed]); // a hidden conversation cannot scroll, so it scrolls again when it shows
  useLayoutEffect(() => away.current.forEach((top, el) => el.scrollTo({ top })), [writing]); // the new element of the complete answer can move it
  // before the next scroll event, which would otherwise find the old position in the longer text
  useLayoutEffect(() => {
    for (const el of [log.current!, log.current!.parentElement!]) if (!away.current.has(el)) el.scrollTo({ top: el === log.current ? el.scrollHeight : endOf(el) });
  }, [msgs, shown, listed]);

  const add = (words: string) => setText((draft) => draft ? `${draft} ${words}` : words); // behind the typed text

  // Seconds since the question was sent, so a slow reply reads as slow, not stuck.
  const [elapsed, setElapsed] = useState(0);
  useEffect(() => {
    if (!busy) return;
    const t0 = Date.now();
    setElapsed(0);
    const t = setInterval(() => setElapsed(Math.floor((Date.now() - t0) / 1000)), 1000);
    return () => clearInterval(t);
  }, [busy]);

  // Before the text of the last answer goes away. The focus on one of its links would otherwise fall to the page.
  const keepFocus = () => {
    if (log.current?.querySelector('.bubble:last-child .bubble-t')?.contains(document.activeElement)) log.current.focus({ preventScroll: true });
  };

  // Adds a question, typed or spoken, with its empty answer. `at` is the page that the copilot sees. `show` applies an event of the answer.
  const begin = (message: string, at: Omit<Target, 'label'>, signal: AbortSignal) => {
    const n = ++asked.current, draftId = `draft:${n}`, questionId = `question:${n}`;
    const update = (patch: Partial<Msg>) => setMsgs(ms => ms.map(m => m.id === draftId ? { ...m, ...patch } : m));
    away.current.clear();
    setMsgs(m => [...m, { id: questionId, role: 'user', content: message, unconfirmed: true }, { id: draftId, role: 'assistant', content: '' }]);
    let content = '';
    const tools: Tool[] = [];
    const fills: NonNullable<Msg['fills']> = [];
    const show = (ev: Progress) => {
      if (ev.type === 'thread') setThreadId(ev.id);
      else if (ev.type === 'turn') {
        setMsgs(ms => ms.map(m => m.id === questionId ? { ...m, id: ev.id, unconfirmed: false } : m));
      } else if (ev.type === 'fill') {
        const line = { label: ev.label }, i = fills.push(line) - 1;
        update({ fills: [...fills] }); // so that a broken connection keeps the message
        onFill(ev, at, signal, (done) => { fills[i] = { ...line, done }; update({ fills: [...fills] }); });
      } else if (ev.type === 'tool') {
        if (ev.state === 'running') tools.push(ev);
        else tools[tools.findIndex((t) => t.name === ev.name && t.state === 'running')] = ev; // calls can end in another order
        content = ''; // text before a call is no answer
        keepFocus();
        update({ content, tools: [...tools] });
      } else if (ev.type === 'delta') {
        content += ev.text;
        update({ content: content.trim() && content }); // white space alone keeps the line with the seconds
      } else if (ev.type === 'change') {
        update({ change: ev });
        dispatchEvent(new Event(RULES_CHANGED));
      } else {
        at = ev; // the later fields of the answer belong to the opened page
        update({ opened: { label: ev.label } }); // until the operator agrees to leave the page
        onLeave(ev, (back) => update({ opened: { label: ev.label, done: true, back } }));
      }
    };
    return { draftId, update, show };
  };

  const talk = () => {
    const ctl = new AbortController(); // for the fields that an answer still waits to fill in
    let answer: ReturnType<typeof begin> | undefined, card: Msg['card'];
    setError(null); setNotice(''); voice.setWaits(false); setListed(false);
    voice.start(place, threadId, (ev) => {
      if (ev.type === 'notice') setNotice(ev.text);
      else if (ev.type === 'question') { answer = begin(ev.text, ev, ctl.signal); card = undefined; voice.setWaits(false); onSay(''); }
      else if (ev.type === 'card') card = ev;
      else if (ev.type === 'done') { answer?.update({ content: ev.reply, card }); answer = undefined; voice.setWaits(!!card); }
      else answer?.show(ev);
    }, (reason) => {
      ctl.abort();
      answer?.update({ content: STOPPED, tools: [] });
      if (reason) { setError(reason); onSay('Voice ended. Open the copilot for the reason.'); }
    });
  };

  const submit = (e: React.FormEvent) => {
    e.preventDefault();
    if (blocked) return;
    setText('');
    void send(text.trim());
  };

  const send = async (message: string) => {
    setError(null); setBusy(true); setListed(false);
    const ctl = new AbortController();
    abort.current = ctl;
    const { draftId, update, show } = begin(message, { page: view.page, id: view.id ?? '' }, ctl.signal);
    let written = false; // the operator saw text of this answer, also before a call
    try {
      const res = await fetch('/api/v1/chat', {
        method: 'POST', signal: ctl.signal, headers: { 'content-type': 'application/json' },
        body: JSON.stringify({ message, ...view, threadId, tz: Intl.DateTimeFormat().resolvedOptions().timeZone }),
      });
      if (!res.ok || !res.body) {
        const b = await res.json().catch(() => ({}));
        askLogin(b.code);
        throw new Error(b.error || `chat failed (${res.status})`);
      }
      const { reply, card } = await readChat(res.body, ctl.signal, (ev) => { written ||= ev.type === 'delta' && !!ev.text.trim(); show(ev); });
      ctl.signal.throwIfAborted();
      keepFocus();
      update({ content: reply, card });
    } catch (err) {
      if (ctl.signal.aborted) return;
      ctl.abort();
      keepFocus();
      setError(written ? t('The answer broke off, so its text was removed. Ask again.') : `${failure(err)} Check Settings for an enabled OpenAI, OpenAI-compatible or Claude Code model.`);
      // the way back from an opened page, the Undo of a change and the lines about fields stay
      setMsgs(ms => ms.filter(m => m.id !== draftId || m.opened || m.change || m.fills).map(m => m.id === draftId ? { ...m, content: '', tools: [] } : m));
    } finally { if (abort.current === ctl) setBusy(false); }
  };

  const stop = (e: React.MouseEvent<HTMLButtonElement>) => {
    e.preventDefault(); // React can reuse this button for Send before the click finishes.
    abort.current?.abort();
    setBusy(false);
    setMsgs(ms => [...ms.slice(0, -1), { ...ms[ms.length - 1], content: STOPPED, tools: [] }]);
  };

  return (
    <>
      <header className="copilot-h">
        <h2 id="copilot-title" tabIndex={-1}>Copilot</h2>
        <button type="button" className="ghost" aria-label="New conversation" disabled={deleting} onClick={() => { setListed(false); void open(null); }}>New</button>
        <button type="button" className="ghost" ref={historyButton} aria-expanded={listed} disabled={deleting} onClick={() => setListed(!listed)}>History</button>
        <button type="button" className="ghost" aria-label="Close" onClick={onClose}>✕</button>
      </header>
      <p className="copilot-sees">{children}</p>
      {listed && (
        <div className="chat-log">
          {listError ? <div className="msg err" role="alert">Could not load conversations. {listError}</div>
            : !threads ? <Loading /> : threads.length === 0 ? <p className="muted small">No conversations yet.</p> : (
              <ul className="copilot-list" aria-label="Conversations">
                {threads.map((t) => (
                  <li key={t.id}>
                    <button type="button" className="choice" aria-current={t.id === threadId || undefined} disabled={deleting} onClick={() => pick(t.id)}>
                      <strong>{t.title}</strong><span className="small muted">{[t.instrument, t.granularity].filter(Boolean).join(' ') || 'No instrument'} · {short(t.created_at)}</span>
                    </button>
                    {t.deletable && <button type="button" className="ghost" aria-label={`Delete ${t.title}`} disabled={occupied}
                      onClick={(e) => { e.currentTarget.focus(); setDoomed(t); dialog.current?.showModal(); }}>Delete</button>}
                  </li>
                ))}
              </ul>
            )}
        </div>
      )}
      <ConfirmDialog ref={dialog} title="Delete this conversation?" confirmLabel="Delete" onConfirm={() => { if (doomed) void remove(doomed); }}>
        This removes “{doomed?.title}” and its messages. Importing the legacy source again can restore imported history.
      </ConfirmDialog>
      {/* only hidden behind the list, because a card keeps its own state */}
      <div className="copilot-body" hidden={listed} onScroll={scrolled}>
        {/* while voice is on, the conversation announces nothing, because the answer is spoken */}
        <div className="chat-log" ref={log} tabIndex={0} role="log" aria-live={voice.state ? 'off' : 'polite'} aria-busy={writing} aria-label="Conversation" onScroll={scrolled}>
          {history === 'loading' && <p role="status">Loading conversation…</p>}
          {history === 'failed' && <button onClick={() => pick(threadId!)}>Retry conversation</button>}
          {history === 'ready' && msgs.length === 0 && <p className="muted small">Ask a question. The copilot cannot place trades.</p>}
          {msgs.map((m, i) => (
            // shortcut: a click that the card refuses counts too, until a card can report its result
            <div key={m.id} className={`bubble ${m.role}`} onClick={(e) => { if (i === msgs.length - 1 && (e.target as Element).closest('form button')) voice.setWaits(false); }}>
              <div className="small muted">{m.role === 'user' ? 'You' : 'Copilot'}{m.unconfirmed && ' · Delivery unconfirmed'}</div>
              {m.tools && m.tools.length > 0 && (
                <ul className="tools" aria-label="Tools used">
                  {m.tools.map((t, index) => (
                    <li key={index} className={t.state}><span className="dot" aria-hidden="true" />{t.name}<span className="sr-only"> {t.state}</span></li>
                  ))}
                </ul>
              )}
              {m.opened && (
                <div className="opened small">
                  <span>{m.opened.done ? 'Opened' : 'Not opened:'} <strong>{m.opened.label}</strong></span>
                  {m.opened.back && <button type="button" className="ghost" onClick={() => onLeave(m.opened!.back!)}>Back to {m.opened.back.label}</button>}
                </div>
              )}
              {m.change && <ChangeLine change={m.change} />}
              {m.fills?.map((f, index) => f.done !== undefined && <div key={index} className="opened small"><span>{f.done ? 'Filled in' : 'Not filled in:'} <strong>{f.label}</strong></span></div>)}
              {busy && i === msgs.length - 1 && !m.content && (
                <div className="small muted think"><span className="dot pulse" aria-hidden="true" />{m.tools?.some((t) => t.state === 'running') ? 'Fetching data' : m.tools?.length ? 'Reading the results' : 'Thinking'}… {elapsed}s</div>
              )}
              {/* the complete answer is a new element, because a screen reader can ignore what changed while the log was busy */}
              {m.role === 'assistant' && m.content
                ? <div key={writing && i === msgs.length - 1 ? 'part' : 'whole'} className="bubble-t md"><Markdown remarkPlugins={[remarkGfm]} disallowedElements={['img']} components={{ a: ({ node: _n, ...p }) => <a {...p} target="_blank" rel="noreferrer noopener" /> }}>{m.content}</Markdown></div>
                : m.content ? <div className="bubble-t">{m.content}</div> : null}
              {m.card && (m.card.action === 'draft_alert_rule' ? <RuleDraft card={m.card} threadId={threadId} /> : <ActionCard card={m.card} threadId={threadId} />)}
            </div>
          ))}
        </div>
        {!voice.state && <div className="chips" ref={group} role="group" aria-label="Questions about this page">
          {/* the focus leaves the button, which is disabled next, and opens no keyboard of a phone */}
          {suggestions.map((q) => <button key={q} type="button" className="ghost" disabled={held || dictating} onClick={() => { log.current!.focus({ preventScroll: true }); void send(q); }}>{q}</button>)}
        </div>}
      </div>
      {shown && voice.state && <VoiceBar voice={voice} onGone={() => returnFocus(voiceButton.current)} />}
      {voice.state && notice && <div className="small" role="alert">{notice}</div>}
      {error && <div className="msg err" role="alert">{error}</div>}
      {text.length > 4000 && <div className="msg err" role="alert">Shorten the message to 4000 characters before sending.</div>}
      <form onSubmit={submit} className="chat-form">
        <textarea ref={input} disabled={deleting} value={text} onChange={(e) => setText(e.target.value)} rows={2} maxLength={4000} aria-label="Message" placeholder="Ask the copilot"
          onKeyDown={(e) => { if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) submit(e); }} />
        <div className="chat-buttons">
          {!voice.state && !busy && <button type="button" className="ghost" ref={voiceButton} disabled={occupied || history !== 'ready'} onClick={talk}>Voice</button>}
          {/* its removal ends a recording, so no closed panel records */}
          {shown && !voice.state && !busy && !deleting && <Microphone key={threadId} onActive={setDictating} onError={setError} onText={(words) => { add(words); returnFocus(input.current); }} />}
          {voice.state ? null : busy ? <button type="button" className="ghost" onClick={stop}>Stop</button> : <button type="submit" disabled={blocked}>Send</button>}
        </div>
      </form>
    </>
  );
}
