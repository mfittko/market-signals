'use client';
import { useEffect, useId, useMemo, useRef, useState, type RefObject } from 'react';
import { api, botGrans, isModelAgent, keptGran, noSignals, type DeskRow } from '@/lib/api';
import { STYLES, buildPrompt, withStyle, type Answers } from '@/lib/strategy-prompt';
import { Sharpen } from '@/components/AutoGrill';

const STEPS = ['Basics', 'Style', 'Entry', 'Risk', 'Review'] as const;
const NAME_OK = /^[A-Za-z0-9][A-Za-z0-9 _.\-]{0,63}$/;
const withInstrument = (f: Answers, instrument: string): Answers => ({ ...f, instrument, granularity: keptGran(instrument, f.granularity) });

// The text and number fields are uncontrolled. An api answer that lands inside a key press renders a controlled field
// with its old text before onChange runs, and the typed text is lost.
export function StrategyWizard({ existing, nameRef, onDone, onCancel }: { existing: string[]; nameRef: RefObject<string>; onDone: (name: string, discarded: boolean) => void; onCancel: () => void }) {
  const [step, setStep] = useState(0);
  const [desk, setDesk] = useState<DeskRow[]>([]);
  const [f, setF] = useState<Answers>({ name: '', instrument: '', granularity: 'M5', direction: 'both', style: 'trend',
    entry: STYLES[0].entry, adx: STYLES[0].adx, vol: STYLES[0].vol, exhaustion: STYLES[0].exhaustion, htf: STYLES[0].htf, stop: STYLES[0].stop, rr: STYLES[0].rr, maxBars: 0 });
  const promptId = useId();
  const [prompt, setPrompt] = useState('');
  const [edited, setEdited] = useState(false);
  const [replaced, setReplaced] = useState(0); // the key of the prompt field, so a replaced text mounts it again
  const replacePrompt = (p: string, byHand: boolean) => { setPrompt(p); setEdited(byHand); setReplaced((n) => n + 1); };
  const [assign, setAssign] = useState<Record<string, boolean>>({});
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const set = <K extends keyof Answers>(k: K, v: Answers[K]) => setF((x) => ({ ...x, [k]: v }));
  // on blur the box shows the number that the prompt uses, for example 0 after an entry of -5
  const number = (k: 'adx' | 'vol' | 'stop' | 'rr' | 'maxBars', min: number, step: number, use = (v: number) => Math.max(0, v)) => (
    <input type="number" min={min} step={step} defaultValue={f[k]} onChange={(e) => set(k, use(+e.target.value))} onBlur={(e) => { e.target.value = String(f[k]); }} style={{ width: 110 }} />
  );
  const alive = useRef(true); // a list tap can close the wizard while Create runs
  useEffect(() => { alive.current = true; return () => { alive.current = false; }; }, []);
  // a ref, so typing does not render the page
  useEffect(() => { nameRef.current = f.name; }, [nameRef, f.name]);

  useEffect(() => {
    api<{ instruments: DeskRow[] }>('/desk').then((r) => {
      const usable = r.instruments.filter((d) => botGrans(d.symbol).length);
      setDesk(usable);
      setF((x) => (x.instrument ? x : withInstrument(x, usable[0]?.symbol ?? '')));
    }).catch(() => {});
  }, []);
  // the generated prompt follows the answers until the trader edits it by hand
  const generated = useMemo(() => buildPrompt(f), [f]);
  useEffect(() => { if (!edited) setPrompt(generated); }, [generated, edited]);

  const nameError = !f.name.trim() ? 'Give the strategy a name.' : !NAME_OK.test(f.name.trim()) ? 'Use letters, digits, spaces, dots, dashes or underscores (up to 64).'
    : existing.some((n) => n.toLowerCase() === f.name.trim().toLowerCase()) ? 'A strategy with this name exists.' : null;
  const problem = step === 0 ? nameError ?? (!f.instrument ? 'Pick an instrument.' : null)
    : step === 2 ? (!f.entry.trim() ? 'Describe when to enter.' : null)
    : step === 3 ? (f.stop <= 0 ? 'The stop distance must be above zero.' : null) : null;

  const candidates = (desk.find((d) => d.symbol === f.instrument)?.agents ?? []).filter((a) => isModelAgent(a) && a.granularity === f.granularity);
  const brief = `Instrument ${f.instrument}, ${f.granularity}, direction ${f.direction}, style ${f.style}.`;

  async function create() {
    setBusy(true); setError(null);
    const name = f.name.trim();
    try {
      await api(`/strategies/${encodeURIComponent(name)}/versions`, { method: 'POST', body: JSON.stringify({ prompt, instrument: f.instrument, granularity: f.granularity }) });
      for (const a of candidates.filter((c) => assign[c.id])) {
        await api(`/agents/${a.id}`, { method: 'PATCH', body: JSON.stringify({ strategy: name }) });
      }
      onDone(name, !alive.current);
    } catch (e) { setError(e instanceof Error ? e.message : String(e)); setBusy(false); }
  }

  return (
    <div>
      <ol className="wizard-steps" aria-label="Steps">
        {STEPS.map((s, i) => <li key={s} className={i === step ? 'on' : i < step ? 'done' : ''} aria-current={i === step ? 'step' : undefined}>{i + 1}. {s}</li>)}
      </ol>

      {step === 0 && (
        <div>
          <label className="field"><span>Name</span>
            <input defaultValue={f.name} onChange={(e) => set('name', e.target.value)} placeholder="For example: Oil breakout M5" autoFocus />
          </label>
          <label className="field"><span>Instrument</span>
            <select value={f.instrument} onChange={(e) => { const { value } = e.target; setF((x) => withInstrument(x, value)); }}>
              {desk.map((d) => <option key={d.symbol} value={d.symbol}>{d.symbol} · {d.name}</option>)}
            </select>
          </label>
          <div className="field"><span>Timeframe</span>
            <div style={{ display: 'flex', gap: 6, flexWrap: 'wrap' }}>
              {botGrans(f.instrument).map((t) => <button key={t} type="button" className={f.granularity === t ? '' : 'ghost'} aria-pressed={f.granularity === t} onClick={() => set('granularity', t)}>{t}</button>)}
            </div>
          </div>
          <div className="field"><span>Direction</span>
            <div style={{ display: 'flex', gap: 6, flexWrap: 'wrap' }}>
              {(['both', 'long', 'short'] as const).map((d) => <button key={d} type="button" className={f.direction === d ? '' : 'ghost'} aria-pressed={f.direction === d} onClick={() => set('direction', d)}>{d === 'both' ? 'Long and short' : d === 'long' ? 'Long only' : 'Short only'}</button>)}
            </div>
          </div>
        </div>
      )}

      {step === 1 && (
        <div className="choices" role="group" aria-label="Style">
          {STYLES.map((s) => (
            <button key={s.id} type="button" className="choice" aria-pressed={f.style === s.id} onClick={() => setF((x) => withStyle(x, s))}>
              <strong>{s.title}</strong><span className="muted small">{s.blurb}</span>
            </button>
          ))}
        </div>
      )}

      {step === 2 && (
        <div>
          <label className="field"><span>When should the agent enter?</span>
            <textarea rows={4} defaultValue={f.entry} onChange={(e) => set('entry', e.target.value)} placeholder="Describe the setup in plain sentences." />
          </label>
          <div style={{ display: 'flex', gap: 16, flexWrap: 'wrap' }}>
            <label className="field"><span>Minimum ADX (0 = off)</span>{number('adx', 0, 1)}</label>
            <label className="field"><span>Minimum volume ratio (0 = off)</span>{number('vol', 0, 0.1)}</label>
          </div>
          <label className="small" style={{ display: 'block', marginBottom: 6 }}><input type="checkbox" checked={f.exhaustion} onChange={(e) => set('exhaustion', e.target.checked)} /> Skip entries when the exhaustion axis vetoes</label>
          <label className="small" style={{ display: 'block' }}><input type="checkbox" checked={f.htf} onChange={(e) => set('htf', e.target.checked)} /> Trade only with the higher-timeframe trend</label>
        </div>
      )}

      {step === 3 && (
        <div style={{ display: 'flex', gap: 16, flexWrap: 'wrap' }}>
          <label className="field"><span>Stop distance (ATR)</span>{number('stop', 0.1, 0.1, (v) => v)}</label>
          <label className="field"><span>Target (times the stop, 0 = none)</span>{number('rr', 0, 0.5)}</label>
          <label className="field"><span>Time stop (minutes held, 0 = none)</span>{number('maxBars', 0, 1, (v) => Math.max(0, Math.round(v)))}<span className="muted small">Counted in one-minute bars, whatever the chart timeframe.</span></label>
        </div>
      )}

      {step === 4 && (
        <div className="grid">
          <div className="field"><span><label htmlFor={promptId}>Strategy prompt. You can edit it.</label> {edited && <button type="button" className="ghost" onClick={() => replacePrompt(generated, false)}>Regenerate from my answers</button>}</span>
            <textarea key={replaced} id={promptId} rows={14} defaultValue={prompt} readOnly={busy} onChange={(e) => { setPrompt(e.target.value); setEdited(true); }} style={{ fontFamily: 'ui-monospace, monospace', fontSize: 13, lineHeight: 1.5 }} />
          </div>
          <details>
            <summary>Sharpen it with the coach (optional)</summary>
            <div style={{ marginTop: 8 }}>
              <Sharpen name={f.name.trim()} mode="create" draft={prompt} brief={brief} scopes={f.instrument ? [{ instrument: f.instrument, granularity: f.granularity }] : []} onApply={(p) => replacePrompt(p, true)} />
            </div>
          </details>
          <div className="field"><span>Use it now</span>
            {noSignals(f.instrument) ? <span className="muted small">{f.instrument} has no agents. You can choose this strategy later in the row of a bot on the page Bots.</span>
              : candidates.length === 0 ? <span className="muted small">No LLM agent exists for {f.instrument} {f.granularity}. You can assign it later from the instrument page.</span>
              : candidates.map((a) => (
                <label key={a.id} className="small" style={{ display: 'block' }}>
                  <input type="checkbox" checked={!!assign[a.id]} onChange={(e) => setAssign((x) => ({ ...x, [a.id]: e.target.checked }))} /> Assign to {a.name}
                  {a.strategy ? <span className="muted"> (replaces {a.strategy})</span> : null}
                </label>
              ))}
          </div>
        </div>
      )}

      {(problem || error) && <p className={`msg ${error ? 'err' : ''}`} role={error ? 'alert' : undefined}>{error ?? problem}</p>}
      <div style={{ display: 'flex', gap: 8, marginTop: 12, flexWrap: 'wrap' }}>
        <button className="ghost" type="button" onClick={step === 0 ? onCancel : () => setStep(step - 1)} disabled={busy}>{step === 0 ? 'Cancel' : 'Back'}</button>
        {step < STEPS.length - 1
          ? <button type="button" disabled={!!problem} onClick={() => setStep(step + 1)}>Next</button>
          : <button type="button" disabled={busy || !prompt.trim()} onClick={() => void create()}>{busy ? 'Creating…' : 'Create strategy'}</button>}
      </div>
    </div>
  );
}
