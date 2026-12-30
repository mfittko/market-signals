'use client';
import { usePathname, useRouter } from 'next/navigation';
import { createContext, useCallback, useContext, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore, type FormEvent, type MouseEvent, type ReactNode } from 'react';
import { flushSync } from 'react-dom';
import { ChatPanel, type FillIn, type Leave, type Place } from '@/components/ChatPanel';
import { MainNav } from '@/components/MainNav';
import { ConfirmDialog, returnFocus } from '@/components/ui';
import { useVoice, VoiceBar } from '@/components/Voice';
import { controlsOf, fillControl, isMarked, reveal, unmark } from '@/lib/copilot-fill';
import { copilotPage, pageAddress } from '@/lib/copilot-pages';
import { leaving } from '@/lib/page-change';

// what an instrument page shows; without a symbol its first read failed. The Strategies page reports its open strategy as
// `selected`, and also as `strategy` when the api has an active text of it. `visit` opens the one that a new address names,
// because that page reads its address only once.
type Shown = { slug?: string; symbol?: string; name?: string; granularity?: string; strategy?: string; selected?: string | null; visit?: (name: string | null, shown: boolean) => void };

const CopilotContext = createContext<{ report: (shown: Shown | null) => void; show: () => void }>({ report() {}, show() {} });
export const useCopilot = () => useContext(CopilotContext);

// the panel stands beside the page, by the same limits as in globals.css; in each smaller window it covers the page
const beside = () => matchMedia('(min-width: 1024px) and (height > 500px)');
const onBeside = (changed: () => void) => {
  const query = beside();
  query.addEventListener('change', changed);
  return () => query.removeEventListener('change', changed);
};

// The menu, the page and the panel of the copilot. It stays mounted while the pages change, so the conversation, a running
// answer and the typed text stay too, also in a closed panel.
export function Copilot({ children }: { children: ReactNode }) {
  const path = usePathname(), [, section, slug] = path.split('/'), { push, replace } = useRouter();
  const [open, setOpen] = useState(false);
  const [shown, setShown] = useState<Shown | null>(null);
  const [asked, setAsked] = useState<{ label: string; go: () => void; fills?: boolean } | null>(null);
  const [status, setStatus] = useState('');
  const covers = !useSyncExternalStore(onBeside, () => beside().matches, () => true) && open;
  const button = useRef<HTMLButtonElement>(null);
  const panel = useRef<HTMLElement>(null);
  const dialog = useRef<HTMLDialogElement>(null);
  const typed = useRef<'' | 'operator' | 'copilot'>(''); // who first wrote text on this page
  const fills = useRef(Promise.resolve()); // the fields of one event wait until those of the event before are done
  const here = useRef<Omit<Place, 'href'> & Pick<Shown, 'selected' | 'visit'>>(null!); // the page of now, for an event that arrives later
  // the title of a panel over the page, so that the keyboard of a phone stays closed
  const inside = () => panel.current!.querySelector<HTMLElement>(beside().matches ? 'textarea' : 'h2')!;
  const voice = useVoice(), { end } = voice;
  const toggle = useCallback((next: boolean) => {
    if (next) setStatus(''); // so that a second opening of the same page is a new text
    flushSync(() => setOpen(next)); // the target of the focus is neither hidden nor inert after it
    (next ? inside() : button.current!).focus();
  }, []);
  const say = (text: string) => { if (panel.current!.hidden) setStatus(text); }; // an open panel shows it itself
  const close = () => { end(); toggle(false); }; // by the operator; a page that opens over the panel leaves voice on
  const context = useMemo(() => ({ report: setShown, show: () => toggle(true) }), [toggle]);

  // the page of now, with the open strategy also when it has no active version
  const where = () => ({ page: here.current.page, id: here.current.selected ?? here.current.id });
  const shows = ({ page, id }: { page: string; id: string }) => page === where().page && (!id || id === where().id);
  const ask = (question: NonNullable<typeof asked>) => {
    setAsked(question);
    dialog.current!.close(); // the newest question replaces an open one
    dialog.current!.showModal();
  };

  // Opens a page for the copilot, and asks first when typed text could be lost. `opened` gets the page that it left, if any.
  const leave = useCallback<Leave>((to, opened) => {
    const go = () => {
      const { selected, visit, ...from } = here.current, same = isShown(to);
      const href = to.href ?? pageAddress(to.page, to.id)!;
      // a click on a timeframe changes the address before the chart
      const timeframe = new URLSearchParams(location.search).get('granularity');
      const loading = from.page === 'instrument' && from.id && timeframe && !from.id.endsWith(` ${timeframe}`);
      // a tap on the Strategies page opens another strategy without a change of the address
      const at = selected ? pageAddress('strategies', selected) : loading && pageAddress('instrument', from.id);
      opened?.(same ? undefined : { ...from, href: at || location.href.slice(location.origin.length) });
      if (to.page === from.page && visit && (!same || to.id)) {
        replace(href, { scroll: !same }); // the page reads its address only once, so it would not follow the history of the browser
        if (!same) typed.current = '';
        visit(new URL(href, location.origin).searchParams.get('name'), same);
      } else if (!same || leaving() || loading) {
        push(href, { scroll: !same }); // for the shown page it cancels a change to another page or timeframe that still loads
      }
      if (!beside().matches && !panel.current!.hidden) toggle(false);
      say(`Opened ${to.label}`);
    };
    const isShown = (at: typeof to) => !at.href && shows(at);
    if (!typed.current || isShown(to)) return go();
    ask({ label: to.label, go });
  }, [push, replace, toggle]);

  // Fills in fields for the copilot on the page `at`. It asks first when the operator typed on the page and a field of the form
  // has no mark. `done` gets false when nothing is filled in, and true when the operator agrees later.
  const fill = useCallback<FillIn>(({ label, fields }, at, signal, done) => {
    // a question without an id saw no open strategy, so its answer fills in no form of one, only filters
    const ready = () => { const found = controlsOf(fields); return shows(at) && (at.id === where().id || !found?.some((el) => el.form)) ? found : undefined; };
    const write = () => {
      const controls = ready();
      if (!controls) return done(false);
      const before = typed.current;
      controls.forEach((el, i) => fillControl(el, fields[i].value));
      typed.current = before || (controls.some((el) => el.form) ? 'copilot' : '');
      reveal(controls[0]);
      say(`Filled in ${label}`);
      done(true);
    };
    fills.current = fills.current.then(async () => {
      // the page and its fields have 5 seconds to appear, without the time of an open question
      for (let left = 50; left >= 0 && !signal.aborted;) {
        const controls = !dialog.current!.open && ready();
        if (controls) {
          if (typed.current !== 'operator' || !controls.some((el) => el.form && !isMarked(el))) return write();
          ask({ label, go: write, fills: true });
          break;
        }
        if (!dialog.current!.open) left--;
        await new Promise((next) => setTimeout(next, 100));
      }
      done(false);
    });
  }, []);
  const onInput = ({ target }: FormEvent) => {
    unmark(target as Element);
    if ((target as Element).matches('textarea, input:not([type=checkbox], [type=radio], [type=range])')) typed.current = 'operator';
  };
  // a press of Save ends the marks of its form, also when the save is refused
  const onClick = ({ target }: MouseEvent) => {
    (target as Element).closest<HTMLButtonElement>('button[type=submit]')?.form?.querySelectorAll('[data-filled]').forEach(unmark);
  };
  // the operator left the page with the text, so an open question about it has no subject
  useLayoutEffect(() => { typed.current = ''; dialog.current!.close(); }, [path]);

  // a window that became smaller made the focused part of the page inert
  useEffect(() => { if (covers && !panel.current!.contains(document.activeElement)) inside().focus(); }, [covers]);

  // the keyboard of a phone makes only the visual viewport lower, and the panel and the strip stay inside it
  const strip = !open && !!voice.state, fits = covers || strip;
  useLayoutEffect(() => {
    const view = window.visualViewport;
    if (!fits || !view) return;
    const { style } = document.documentElement;
    const fit = () => {
      style.setProperty('--view-top', `${view.offsetTop}px`);
      style.setProperty('--view-height', `${view.height}px`);
      style.setProperty('--keyboard', `${innerHeight - view.offsetTop - view.height}px`); // not from the two in CSS, because 100dvh changes before the event of a turned window
    };
    fit();
    view.addEventListener('resize', fit);
    view.addEventListener('scroll', fit);
    return () => { view.removeEventListener('resize', fit); view.removeEventListener('scroll', fit); };
  }, [fits]);

  // the chart of an earlier page never counts for the page of this address
  const reported = section === 'instruments' && shown?.slug === slug ? shown : null;
  const waiting = section === 'instruments' && !reported;
  const chart = reported?.symbol && reported.granularity ? { instrument: reported.symbol, granularity: reported.granularity } : null;
  const { page, id, title, sees, questions } = copilotPage(path, shown?.strategy);
  const label = chart ? `${reported!.name}, ${chart.granularity}` : title;
  useLayoutEffect(() => { here.current = { page, id: chart ? `${chart.instrument} ${chart.granularity}` : id ?? '', label, selected: shown?.selected, visit: shown?.visit }; });
  return (
    <CopilotContext value={context}>
      <MainNav button={button} open={open} covered={covers} onToggle={() => (open ? close() : toggle(true))} />
      <div className={open ? 'page beside' : 'page'} inert={covers} onInput={onInput} onClick={onClick}>{children}</div>
      <aside ref={panel} id="copilot" className="copilot" aria-labelledby="copilot-title" hidden={!open} tabIndex={-1}
        onKeyDown={(e) => { if (e.key === 'Escape' && !(e.target as Element).closest('dialog')) close(); }}>
        <ChatPanel open={open} view={{ page, id, ...chart }} questions={questions} waiting={waiting} voice={voice} onClose={close} onLeave={leave} onFill={fill} onSay={say}>
          {waiting ? 'Reading the chart of this page…'
            : reported && !chart ? 'The chart could not be read. The copilot sees no data of this page.'
              : sees ? <>Sees <strong>{label}</strong>: {sees}</>
                : <><strong>{title}</strong>: the copilot sees no data of this page</>}
        </ChatPanel>
      </aside>
      <p role="status" className="sr-only">{status}</p>
      <p role="status" className="sr-only">{voice.state && `Voice: ${voice.state}`}</p>
      <p role="status" className="sr-only">{voice.state && voice.waits && <>A card needs your click.{!open && ' Open the copilot.'}</>}</p>
      {/* the bar stands in the open panel or here, so voice is never on without it; an opened panel has taken the focus already */}
      {strip && (
        <div className="voice-strip">
          {voice.waits && <p>A card needs your click. Open the copilot.</p>}
          <VoiceBar voice={voice} onGone={() => { if (panel.current?.hidden) returnFocus(button.current); }} />
        </div>
      )}
      <ConfirmDialog ref={dialog} title={asked?.fills ? 'Replace your text?' : 'Leave this page?'} confirmLabel={asked?.fills ? 'Replace' : 'Leave'} onConfirm={() => asked?.go()}>
        {asked?.fills ? <>You typed on this page. If the copilot fills in “{asked.label}”, the present text of its fields is lost.</>
          : <>This page has text that is perhaps not saved. If the copilot opens “{asked?.label}”, that text is lost.</>}
      </ConfirmDialog>
    </CopilotContext>
  );
}
