'use client';
import { startTransition, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { flushSync } from 'react-dom';
import Link from 'next/link';
import { useRouter } from 'next/navigation';
import { api, type ApiError } from '@/lib/api';
import { ContractError, evaluationSchema, reviewsSchema, type Evaluation, type Reviews } from '@/lib/contract';
import { FILLED, unmarkReplaced } from '@/lib/copilot-fill';
import { STRATEGIES_CHANGED, strategyConflict } from '@/lib/strategy-conflict';
import { day } from '@/lib/time';
import { Card, ConfirmDialog, Loading } from '@/components/ui';
import { useCopilot } from '@/components/Copilot';
import { BotsRow } from '@/components/MainNav';
import { Sharpen, type Scope } from '@/components/AutoGrill';
import { StrategyWizard } from '@/components/StrategyWizard';

type Summary = { name: string; activeVersion: number | null; versions: number; agents: number; bots: number; updatedAt: string; archived: boolean };
type Filter = "inuse" | "unused" | "archived" | "all";
const FILTERS: [Filter, string][] = [["inuse", "In use"], ["unused", "Unused"], ["archived", "Archived"], ["all", "All"]];
const inUse = (s?: Summary) => !!s && (s.agents > 0 || s.bots > 0);
const matches = (s: Summary, f: Filter) => f === "all" || (f === "archived" ? s.archived : !s.archived && inUse(s) === (f === "inuse"));
const count = (n: number, noun: string) => `${n} ${noun}${n === 1 ? '' : 's'}`;
type Version = { version: number; prompt: string; kind: 'spec' | 'prompt-only'; active: boolean; createdBy: string; createdAt: string };
const readStrategy = (name: string) => api<{ versions: Version[]; scopes: Scope[] }>(`/strategies/${encodeURIComponent(name)}`);
const activeOf = (versions: Version[]) => versions.find((v) => v.active) ?? versions[0];

function Scorecard({ name, board, error }: { name: string; board: Evaluation['scoreboard'] | null; error: string | null }) {
  if (error) return <p role="alert" className="msg err">{error}</p>;
  if (!board) return <Loading />;
  const rows = board.filter((r) => r.strategyName === name).sort((a, b) => b.strategyDbVersion! - a.strategyDbVersion!);
  if (!rows.length) return <p className="muted">No trades to score.</p>;
  return (
    <>
      <div className="scroll"><table>
        <thead><tr><th>Version</th><th className="num">Excess R</th><th className="num">Trades</th><th className="num">Days</th><th className="num">Mean R after costs</th><th className="num">Mean R of random entries</th></tr></thead>
        <tbody style={{ whiteSpace: 'nowrap' }}>{rows.map((r) => (
          <tr key={r.strategyDbVersion}>
            <td>v{r.strategyDbVersion}</td>
            <td className="num">{withInterval(r.baseline?.excessR, r.baseline?.excessRInterval)}</td>
            <td className="num">{r.trades}</td><td className="num">{r.days}</td>
            <td className="num">{withInterval(r.meanR, r.meanRInterval)}</td>
            <td className="num">{withInterval(r.baseline?.meanR)}</td>
          </tr>
        ))}</tbody>
      </table></div>
      {rows.map((r) => <p key={r.strategyDbVersion} style={{ marginBottom: 0 }}><strong>v{r.strategyDbVersion}</strong> {verdict(r)}</p>)}
      <p className="muted small" style={{ marginBottom: 0 }}>R is the result of a trade divided by its initial risk. Parentheses hold the 95% interval. Repeated looks find a difference by chance, so the weekly review gives the verdict.</p>
    </>
  );
}

const verdictLabel = (v: string) => (v === 'retire' ? 'Retire (proposal)' : v.charAt(0).toUpperCase() + v.slice(1));

// reviews is newest first. A strategy that the newest review leaves out keeps its earlier verdicts.
function WeeklyReview({ name, reviews, error }: { name: string; reviews: Reviews | null; error: string | null }) {
  if (error) return <p role="alert" className="msg err">{error}</p>;
  if (!reviews) return <Loading />;
  if (!reviews.length) return <p className="muted">No review yet.</p>;
  const [newest, ...older] = reviews;
  const cur = newest.entries.find((e) => e.name === name);
  const d = cur?.decision;
  const earlier = older.flatMap((r) => r.entries.filter((e) => e.name === name).map((e) => ({ ...e, at: r.reviewedAt })));
  return (
    <>
      {!cur ? <p className="muted">The review of {day(newest.reviewedAt)} does not cover this strategy. A review covers each strategy that an enabled paper bot uses on a watched pair in its scope.</p> : (
        <>
          <div className="decision">{verdictLabel(cur.verdict)}</div>
          <div className="muted small">v{cur.version} · reviewed {day(newest.reviewedAt)}</div>
          <p style={{ overflowWrap: 'anywhere' }}>{cur.reason}</p>
          <dl className="kv">
            <dt>Pairs</dt><dd>{cur.pairs.map((p) => p.replace('|', ' ')).join(', ')}</dd>
            <dt>Trades</dt><dd className="num">{cur.trades} on {cur.days} entry day{cur.days === 1 ? '' : 's'}</dd>
            <dt>Counted from</dt><dd>{newest.balanceResetAt ? `${day(newest.balanceResetAt)}, a balance reset` : 'the first trade'}</dd>
            <dt>Mean R after costs</dt><dd className="num">{withInterval(cur.meanR)}</dd>
            <dt>Excess R</dt><dd className="num">{withInterval(cur.excessR)}</dd>
            {d && <><dt>Decided at</dt><dd className="num">checkpoint {d.checkpoint}, with {d.days} entry days: mean R {fixed(d.meanR)}, excess R {withInterval(d.excessR, d.excessRInterval)}</dd></>}
          </dl>
          {d && <p className="muted small" style={{ marginBottom: 0 }}>The verdict comes from the numbers of its checkpoint. Parentheses hold the 99% interval.</p>}
        </>
      )}
      {earlier.length > 0 && (
        <details open style={{ marginTop: 12 }}>
          <summary>Earlier verdicts</summary>
          <table>
            <thead><tr><th>Reviewed</th><th>Version</th><th>Verdict</th></tr></thead>
            <tbody>{earlier.map((e) => <tr key={e.at}><td>{day(e.at)}</td><td>v{e.version}</td><td>{verdictLabel(e.verdict)}</td></tr>)}</tbody>
          </table>
        </details>
      )}
    </>
  );
}

const fixed = (v: number) => v.toFixed(2).replace('-0.00', '0.00');
const withInterval = (v?: number | null, range?: [number, number] | null) =>
  v == null ? '—' : fixed(v) + (range ? ` (${fixed(range[0])} to ${fixed(range[1])})` : '');

// the paper result of the active version for the list; empty without a scoreboard or an active version
function activeResult(s: Summary, board: Evaluation['scoreboard'] | null) {
  if (!board || s.activeVersion == null) return null;
  const r = board.find((x) => x.strategyName === s.name && x.strategyDbVersion === s.activeVersion);
  return r ? `Mean R after costs ${withInterval(r.meanR)} · ${count(r.trades, 'trade')}` : 'no trades';
}

function verdict({ trades, days, baseline: b }: Evaluation['scoreboard'][number]) {
  if (days < 20) return `${days} of 20 trading days. The comparison with random entries needs 20.`;
  if (!b) return 'No comparison with random entries. The stored bars or the trade data do not cover every trade.';
  if (b.excessRInterval[0] > 0) return 'Beats random entries.';
  if (b.excessRInterval[1] < 0) return 'Loses to random entries.';
  // a skewed interval can include 0 although the version already has the needed trades
  return 'No difference from random entries shown yet.' + (b.tradesNeeded == null || b.tradesNeeded <= trades ? '' : ` An excess of this size needs about ${b.tradesNeeded.toLocaleString('en-US')} trades to show.`);
}

// Line diff by longest common subsequence. Prompts are short, so O(n*m) is fine.
function diffLines(a: string, b: string): { t: ' ' | '+' | '-'; s: string }[] {
  const x = a.split('\n'), y = b.split('\n');
  const L = Array.from({ length: x.length + 1 }, () => new Array<number>(y.length + 1).fill(0));
  for (let i = x.length - 1; i >= 0; i--) for (let j = y.length - 1; j >= 0; j--) L[i][j] = x[i] === y[j] ? L[i + 1][j + 1] + 1 : Math.max(L[i + 1][j], L[i][j + 1]);
  const out: { t: ' ' | '+' | '-'; s: string }[] = [];
  let i = 0, j = 0;
  while (i < x.length && j < y.length) {
    if (x[i] === y[j]) { out.push({ t: ' ', s: x[i] }); i++; j++; }
    else if (L[i + 1][j] >= L[i][j + 1]) out.push({ t: '-', s: x[i++] });
    else out.push({ t: '+', s: y[j++] });
  }
  while (i < x.length) out.push({ t: '-', s: x[i++] });
  while (j < y.length) out.push({ t: '+', s: y[j++] });
  return out;
}

const errorText = (e: unknown) => (e instanceof Error ? e.message : String(e));
type Msg = { ok: boolean; text: string; reload?: boolean; failed?: string }; // failed: the text with the name of the strategy that a tap could not open
// one message for the strategy that failed to open and the result of a request, the same whichever arrives first
const beside = (failed: string, result: Msg): Msg => {
  const text = `${failed} · ${result.text}`;
  return { ...result, ok: false, text, failed: text };
};
// a stable ref, so only the opening of the wizard scrolls and not each render
const intoView = (el: HTMLElement | null) => { el?.scrollIntoView({ block: 'start' }); };
// the list stands above the details, and beside them on a landscape phone of any width, where a long list has scrolled them away
const onPhone = () => document.querySelector('.page')!.clientWidth <= 900 || window.matchMedia('(max-height: 500px) and (min-width: 560px)').matches;

export default function StrategiesPage() {
  const router = useRouter();
  const [list, setList] = useState<Summary[] | null>(null);
  const [sel, setSel] = useState<string | null>(null);
  const [versions, setVersions] = useState<Version[]>([]);
  const [scopes, setScopes] = useState<Scope[]>([]);
  const [draft, setDraft] = useState('');
  const [wizard, setWizard] = useState(false);
  const [msg, setMsg] = useState<Msg | null>(null);
  // the end of a request keeps the error of a strategy that failed to open meanwhile, because the page shows no details for it
  const report = (next: Msg) => setMsg((m) => (m?.failed ? beside(m.failed, next) : next));
  const [busy, setBusy] = useState(false);
  const running = useRef(false); // busy for run and onDone: the wizard calls the onDone of the click on Create, whose busy can be old
  const [filter, setFilter] = useState<Filter>("inuse");
  const [q, setQ] = useState("");
  const [board, setBoard] = useState<Evaluation['scoreboard'] | null>(null);
  const [boardError, setBoardError] = useState<string | null>(null);
  const [reviews, setReviews] = useState<Reviews | null>(null);
  const [reviewsError, setReviewsError] = useState<string | null>(null);
  const latest = useRef<{ name: string } | null>(null); // one object per request, so an earlier answer for the same strategy is stale too
  const intent = useRef(0); // counts visits, taps and runs, so the list read of an earlier visit opens nothing
  const msgEl = useRef<HTMLParagraphElement>(null);
  const archiveDialog = useRef<HTMLDialogElement>(null);
  const archiveToggle = useRef<HTMLButtonElement>(null);
  const refocus = useRef(false);
  const discardDialog = useRef<HTMLDialogElement>(null);
  const afterDiscard = useRef(() => {});
  const wizardName = useRef('');
  const editor = useRef<HTMLTextAreaElement>(null);
  const saveRow = useRef<HTMLDivElement>(null);
  const details = useRef<HTMLDivElement>(null);
  const toDetails = useRef(false);
  // the request disables Archive or Restore, and a disabled button loses the focus; the button shown afterwards gets it unless the operator moved on
  useEffect(() => {
    if (busy || !refocus.current) return;
    refocus.current = false;
    if (document.activeElement === document.body) archiveToggle.current?.focus({ preventScroll: true });
  }, [busy]);
  // the message stands above the list and the editor; it takes the focus only when the pressed button lost it and none got it back above
  useEffect(() => {
    if (!msg) return;
    msgEl.current?.scrollIntoView({ block: 'center' });
    if (document.activeElement?.matches('body, :disabled')) msgEl.current?.focus({ preventScroll: true });
  }, [msg]);
  // a tap in the list or an address with a name on a phone shows the details once they and the list above them have loaded
  useEffect(() => {
    if (!list || !versions.length || !toDetails.current) return;
    toDetails.current = false;
    intoView(details.current);
  }, [versions, list]);

  const loadList = useCallback(async () => {
    const r = await api<{ strategies: Summary[] }>('/strategies');
    startTransition(() => setList(r.strategies)); // the answer can land inside a key press, see the effect below
    return r.strategies;
  }, []);
  const open = useCallback(async (name: string) => {
    setSel(name); setMsg(null);
    // another strategy's versions must not supply this one's baseVersion: no write panel until it loads
    if (latest.current?.name !== name) { setVersions([]); setDraft(''); }
    const request = latest.current = { name };
    const r = await readStrategy(name).catch((e) => { if (latest.current === request) throw e; return null; });
    if (!r || latest.current !== request) return; // a later click already owns the panel
    setVersions(r.versions);
    setScopes(r.scopes ?? []);
    setDraft(activeOf(r.versions).prompt);
  }, []);
  // After a click on a card of the copilot, the list shows the stored state again, and so does the open strategy while its text is
  // a stored one. Typed text stays with the versions that it was based on, so its save meets the conflict.
  const reread = useCallback(async () => {
    const typed = () => {
      const { versions, draft } = held.current, field = editor.current;
      if (!versions.length) return false; // another strategy that open still loads
      // a key press can stand in the field before its onChange runs
      return versions.every((v) => v.prompt !== draft) || (field != null && field.value !== draft.replace(/\r\n?/g, '\n'));
    };
    try {
      await loadList();
      const name = latest.current?.name;
      if (!name) return;
      if (activeText.current == null) return await open(name);
      if (typed()) return;
      const request = latest.current = { name };
      const r = await readStrategy(name);
      if (latest.current !== request || typed()) return;
      // rendered at once, so no key press comes between the check and the new text; a loaded older version stays in the editor
      const replace = activeText.current == null || held.current.draft === activeText.current;
      flushSync(() => { setVersions(r.versions); setScopes(r.scopes ?? []); if (replace) setDraft(activeOf(r.versions).prompt); });
    } catch (e) { setMsg((m) => m ?? { ok: false, text: errorText(e) }); }
  }, [loadList, open]);
  useEffect(() => {
    const onChanged = () => void reread();
    addEventListener(STRATEGIES_CHANGED, onChanged);
    return () => removeEventListener(STRATEGIES_CHANGED, onChanged);
  }, [reread]);
  // Opens the strategy that the address names. The copilot calls it again for a new address, also while the wizard is open.
  // For the shown strategy it only ends an earlier visit that still loads, so the typed text stays.
  // It loads a shown strategy again when its text is missing, for example after a failed read.
  const visit = useCallback((want: string | null, shown = false) => {
    const own = ++intent.current;
    if (shown && activeText.current != null) return;
    setWizard(false);
    // the strategy behind the wizard shows no editor before its read ends, because the read would replace a text of the copilot;
    // the message goes too, because its Reload needs the open strategy
    if (latest.current?.name === want) { setSel(null); setMsg(null); latest.current = null; }
    loadList().then((l) => {
      if (intent.current !== own) return;
      const target = l.find((s) => s.name === want);
      if (want && !target) return setMsg({ ok: false, text: `The strategy ${want} does not exist` });
      toDetails.current = !!target && onPhone();
      if (target) setFilter(target.archived ? "archived" : inUse(target) ? "inuse" : "unused");
      const first = target?.name ?? l.find((s) => matches(s, "inuse"))?.name ?? l[0]?.name;
      if (first) return open(first);
    }).catch((e) => setMsg({ ok: false, text: errorText(e) }));
  }, [loadList, open]);
  useEffect(() => visit(new URLSearchParams(window.location.search).get('name')), [visit]);
  // Each response holds the rows of all strategies, so the page loads it once. It may take seconds and land inside a key press.
  // An urgent render would then put the old text back into the prompt before its onChange runs, so these renders are transitions.
  useEffect(() => {
    const failed = (what: string, e: unknown) => (e instanceof ContractError ? e.message : `${what} unavailable. Check the API connection and reload the page.`);
    api('/evaluation', undefined, evaluationSchema).then((r) => startTransition(() => setBoard(r.scoreboard)), (e) => startTransition(() => setBoardError(failed('Scorecard', e))));
    api('/strategy-reviews', undefined, reviewsSchema).then((r) => startTransition(() => setReviews(r.reviews)), (e) => startTransition(() => setReviewsError(failed('Weekly review', e))));
  }, []);

  const shown = (list ?? []).filter((s) => matches(s, filter) && s.name.toLowerCase().includes(q.trim().toLowerCase()));
  const cur = list?.find((s) => s.name === sel);
  const archived = !!cur?.archived;
  const active = activeOf(versions);
  const activeText = useRef<string | undefined>(undefined); activeText.current = active?.prompt;
  const held = useRef({ versions, draft }); held.current = { versions, draft }; // for an answer that arrives later
  const copilot = useCopilot(), opened = !wizard && active?.active && sel; // the shown strategy, when the api has an active text of it
  useLayoutEffect(() => {
    copilot.report({ strategy: opened || undefined, selected: wizard ? null : sel, visit });
    return () => copilot.report(null);
  }, [copilot, opened, wizard, sel, visit]);
  useEffect(() => unmarkReplaced(editor.current), [draft]); // Discard, Load and the coach replace the text of the copilot
  const dirty = active != null && draft.trim() !== active.prompt.trim();
  const unsaved = versions.length > 0 && versions.every((v) => v.prompt.trim() !== draft.trim());
  const diff = useMemo(() => (active ? diffLines(active.prompt, draft) : []), [active, draft]);

  // Asks before an action that replaces unsaved text or closes a named wizard. Safari does not focus a clicked button, so
  // the opener focuses itself and the dialog returns the focus to it.
  function askFirst(e: { currentTarget: HTMLElement }, go: () => void) {
    if (!unsaved && !(wizard && wizardName.current.trim())) return go();
    e.currentTarget.focus();
    afterDiscard.current = go;
    discardDialog.current?.showModal();
  }
  // A link to the page Bots can stand anywhere in the window, also in the menu. A click that opens a new tab passes.
  useEffect(() => {
    const onClick = (e: MouseEvent) => {
      const link = (e.target as Element).closest<HTMLAnchorElement>('a[href^="/bots"]:not([target])');
      if (!link || e.button || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
      e.preventDefault(); // before the link of the router sees the click
      askFirst({ currentTarget: link }, () => router.push(link.pathname + link.hash));
    };
    addEventListener('click', onClick, true);
    return () => removeEventListener('click', onClick, true);
  });
  const tap = (name: string) => {
    intent.current++;
    const phone = onPhone();
    // the Discard dialog can keep the tap of an old render, so the refs hold the strategy and the text that are open now
    const text = activeText.current;
    if (latest.current?.name === name && text != null) {
      // the open strategy needs no request, and its coach conversation stays; flushSync mounts the details that a wizard replaced
      flushSync(() => { setWizard(false); setDraft(text); });
      if (phone) intoView(details.current);
      return;
    }
    toDetails.current = phone;
    setWizard(false);
    void open(name).catch((e) => {
      const failed = `${name}: ${errorText(e)}`;
      // open cleared the message at the tap, so a message shown now is the result of a request that ended meanwhile
      setMsg((m) => (m ? beside(failed, m) : { ok: false, text: errorText(e), failed }));
    });
  };

  // Opens the named strategy at the end, unless the operator opened another one meanwhile. The editor takes no text while it runs.
  async function run(name: string, fn: () => Promise<unknown>, ok?: string) {
    if (running.current) return;
    const before = latest.current?.name;
    const moved = () => latest.current?.name !== before;
    intent.current++;
    running.current = true; setBusy(true); setMsg(null);
    try {
      await fn(); await loadList();
      if (!moved()) await open(name);
      if (ok) report({ ok: true, text: ok });
    } catch (e) {
      // a stale base keeps the draft; Reload fetches the strategy again and replaces it
      const c = moved() ? null : strategyConflict((e as ApiError).status, (e as ApiError).body);
      report(c ? { ok: false, text: c.text, reload: true } : { ok: false, text: `${name}: ${errorText(e)}` });
    }
    finally { running.current = false; setBusy(false); }
  }
  const baseVersion = versions[0]?.version; // versions are newest first: the highest version this tab loaded
  const save = (name: string, prompt: string) =>
    api<{ version: number }>(`/strategies/${encodeURIComponent(name)}/versions`, { method: 'POST', body: JSON.stringify({ prompt, baseVersion, editedVersion: active.version }) });
  const setArchived = (archived: boolean, ok: string) => {
    refocus.current = true;
    void run(sel!, () => api(`/strategies/${encodeURIComponent(sel!)}/archive`, { method: 'POST', body: JSON.stringify({ archived, baseVersion }) }), `${sel}: ${ok}`);
  };

  return (
    <main className="wrap grid">
      <BotsRow />
      <h1>Strategies</h1>
      <p className="muted small" style={{ margin: 0 }}>
        Agents and paper bots judge entries with the active version of their strategy. Saving adds a new version and makes it active. Older versions stay, so any change can be rolled back.
      </p>
      {msg && <p ref={msgEl} tabIndex={-1} className={`msg ${msg.ok ? 'ok' : 'err'}`} style={{ overflowWrap: 'anywhere' }} role={msg.ok ? 'status' : 'alert'}>{msg.text}{(msg.reload || !list) && <> <button className="ghost" disabled={busy} onClick={(e) => (list ? void run(sel!, async () => {}) : askFirst(e, () => window.location.reload()))}>Reload</button></>}</p>}
      <div className="grid strat">
        <Card title="All strategies">
          <div role="group" aria-label="Filter strategies" data-copilot="Filter strategies" style={{ display: "flex", gap: 6, flexWrap: "wrap", marginBottom: 8 }}>
            {FILTERS.map(([k, label]) => (
              <button key={k} value={label} className={filter === k ? "" : "ghost"} aria-pressed={filter === k} onClick={() => setFilter(k)}>
                {label} ({(list ?? []).filter((s) => matches(s, k)).length})
              </button>
            ))}
          </div>
          {/* uncontrolled, so an answer that lands inside a key press keeps the typed text */}
          <input autoComplete="off" defaultValue={q} onChange={(e) => setQ(e.target.value)} placeholder="Search by name" aria-label="Search strategies" style={{ width: "100%", boxSizing: "border-box", marginBottom: 8 }} />
          {!list ? !msg && <Loading /> : shown.length === 0 ? <p className="muted">No {filter === "all" ? "" : FILTERS.find((f) => f[0] === filter)![1].toLowerCase() + " "}strategies{q ? " match" : ""}.</p> : (
            <ul style={{ listStyle: 'none', margin: 0, padding: 0, display: 'grid', gap: 6 }}>
              {shown.map((s) => (
                <li key={s.name}>
                  <button className={s.name === sel ? '' : 'ghost'} style={{ width: '100%', textAlign: 'left' }} onClick={(e) => askFirst(e, () => tap(s.name))} aria-current={s.name === sel}>
                    <strong>{s.name}</strong>
                    <div className="small">{s.archived ? "archived" : (s.activeVersion == null ? "no active version" : `v${s.activeVersion} active`)} · {count(s.versions, 'version')} · {count(s.agents, 'agent')} · {count(s.bots, 'bot')}</div>
                    {/* the line keeps its height, so a late answer does not push the opened strategy off a phone screen */}
                    <div className="small num" style={{ minHeight: '1lh' }}>{activeResult(s, board)}</div>
                  </button>
                </li>
              ))}
            </ul>
          )}
          <button style={{ width: "100%", marginTop: 12 }} onClick={(e) => { if (!wizard) askFirst(e, () => { if (activeText.current != null) setDraft(activeText.current); setWizard(true); }); }}>New strategy</button>
        </Card>

        {wizard ? (
          <div ref={intoView}><Card title="New strategy">
            <StrategyWizard existing={(list ?? []).map((s) => s.name)} nameRef={wizardName} onCancel={() => setWizard(false)}
              onDone={(n, discarded) => {
                const refresh = () => void loadList().catch(() => {});
                if (discarded) return refresh(); // the user already works on something else, so only the list changes
                const ok = `Created ${n}.`;
                setWizard(false);
                setFilter("all");
                if (running.current) { report({ ok: true, text: ok }); return refresh(); } // the end of the other request opens its strategy
                void run(n, async () => {}, ok);
              }} />
          </Card></div>
        ) : sel && active && (
          <div ref={details} className="grid">
            <Card title={`${sel} · ${archived ? "archived" : active.active ? `v${active.version} active` : `no active version, showing v${active.version}`}`} aside={archived
              ? <button ref={archiveToggle} className="ghost" disabled={busy} onClick={() => setArchived(false, "Restored.")}>Restore</button>
              : <button ref={archiveToggle} className="ghost" disabled={busy || inUse(cur)} title={(cur?.agents ?? 0) > 0 ? "Assign its agents another strategy first" : inUse(cur) ? "Switch its bots off or give them another strategy first" : "Archive this strategy"}
                  onClick={(e) => { e.currentTarget.focus(); archiveDialog.current?.showModal(); }}>Archive</button>}>
              {archived && <p className="msg" style={{ marginTop: 0 }}>This strategy is archived. It is read-only and no agent can use it.</p>}
              {!archived && cur && inUse(cur) && <p className="muted small" style={{ marginTop: 0 }}>Used by {[cur.agents > 0 && count(cur.agents, 'agent'), cur.bots > 0 && count(cur.bots, 'bot')].filter(Boolean).join(' and ')}. A saved text is active there at once. Archive unlocks when none use it.{cur.bots > 0 && <> Switch each bot off or change its strategy under <Link href="/bots">Paper bots</Link>.</>}</p>}
              <form onSubmit={(e) => { e.preventDefault(); void run(sel, () => save(sel, draft), `${sel}: Saved as a new version. It is active now.`); }}>
                <textarea ref={editor} value={draft} onChange={(e) => setDraft(e.target.value)} rows={16} aria-label="Strategy prompt" data-copilot="Strategy prompt" readOnly={archived || busy}
                  style={{ width: '100%', fontFamily: 'ui-monospace, monospace', fontSize: 13, lineHeight: 1.5, boxSizing: 'border-box' }} />
                <div ref={saveRow} style={{ display: 'flex', gap: 8, alignItems: 'center', marginTop: 8, flexWrap: 'wrap' }}>
                  <div className="save-filled">
                    <button type="submit" disabled={busy || !dirty || !draft.trim()}>Save as v{(versions[0]?.version ?? 0) + 1}</button>
                    <span>{FILLED}</span>
                  </div>
                  <button type="button" className="ghost" disabled={!dirty} onClick={() => setDraft(active.prompt)}>Discard changes</button>
                  <span className="muted small">{draft.length.toLocaleString()} / 32,768 characters</span>
                </div>
              </form>
              {dirty && (
                <details open style={{ marginTop: 12 }}>
                  <summary>Changes against v{active.version}</summary>
                  <pre className="diff">{diff.map((d, i) => (
                    <div key={i} className={d.t === '+' ? 'd-add' : d.t === '-' ? 'd-del' : undefined}>{d.t} {d.s}</div>
                  ))}</pre>
                </details>
              )}
            </Card>
            {!archived && (
              <Card title="Sharpen with the coach">
                <Sharpen name={sel} activeVersion={active.version} mode="refine" draft={draft} scopes={scopes} onApply={(p) => setDraft(p)} onReview={dirty ? () => saveRow.current?.scrollIntoView({ block: 'center' }) : undefined} />
              </Card>
            )}
            <Card title="Weekly review"><WeeklyReview name={sel} reviews={reviews} error={reviewsError} /></Card>
            <Card title="Paper scorecard"><Scorecard name={sel} board={board} error={boardError} /></Card>
            <Card title="Versions">
              <div className="scroll"><table className="versions">
                <thead><tr><th>Version</th><th>Saved</th><th>By</th><th /></tr></thead>
                <tbody>{versions.map((v) => (
                  <tr key={v.version}>
                    <td>v{v.version}{v.active && <span className="pill s-succeeded" style={{ marginLeft: 8 }}>Active</span>} <span className="pill">{v.kind}</span></td>
                    <td style={{ whiteSpace: 'nowrap' }}>{day(v.createdAt)}</td>
                    <td>{v.createdBy}</td>
                    <td style={{ textAlign: 'right', whiteSpace: 'nowrap' }}>
                      <button className="ghost" onClick={(e) => askFirst(e, () => { setDraft(v.prompt); intoView(editor.current); })}>Load</button>{' '}
                      {!v.active && !archived && <button className="ghost" disabled={busy} onClick={(e) => askFirst(e, () => void run(sel, () => api(`/strategies/${encodeURIComponent(sel)}/versions/${v.version}/activate`, { method: 'POST', body: JSON.stringify({ baseVersion }) }), `${sel}: v${v.version} is active again.`))}>Activate</button>}
                    </td>
                  </tr>
                ))}</tbody>
              </table></div>
              <p className="muted small" style={{ marginBottom: 0 }}>Load copies a version into the editor, so you can review it or save it as a new version.</p>
            </Card>
            <ConfirmDialog ref={archiveDialog} title={`Archive ${sel}?`} confirmLabel="Archive"
              onConfirm={() => setArchived(true, "Archived. Find it under the Archived filter.")}>
              It leaves the default list and no agent can use it. You can restore it later.{unsaved && ' Your unsaved changes are lost.'}
            </ConfirmDialog>
          </div>
        )}
      </div>
      <ConfirmDialog ref={discardDialog} title="Discard your unsaved changes?" confirmLabel="Discard" onConfirm={() => afterDiscard.current()}>
        If you continue, the text that you wrote is lost.
      </ConfirmDialog>
    </main>
  );
}
