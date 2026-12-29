'use client';
import { usePathname, useRouter } from 'next/navigation';
import { createContext, useCallback, useContext, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore, type FormEvent, type ReactNode } from 'react';
import { flushSync } from 'react-dom';
import { ChatPanel, type Leave, type Place } from '@/components/ChatPanel';
import { MainNav } from '@/components/MainNav';
import { ConfirmDialog } from '@/components/ui';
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
  const [asked, setAsked] = useState<{ label: string; go: () => void } | null>(null);
  const [status, setStatus] = useState('');
  const covers = !useSyncExternalStore(onBeside, () => beside().matches, () => true) && open;
  const button = useRef<HTMLButtonElement>(null);
  const panel = useRef<HTMLElement>(null);
  const dialog = useRef<HTMLDialogElement>(null);
  const typed = useRef(false); // the operator typed on this page
  const here = useRef<Omit<Place, 'href'> & Pick<Shown, 'selected' | 'visit'>>(null!); // the page of now, for an event that arrives later
  // the title of a panel over the page, so that the keyboard of a phone stays closed
  const inside = () => panel.current!.querySelector<HTMLElement>(beside().matches ? 'textarea' : 'h2')!;
  const toggle = useCallback((next: boolean) => {
    if (next) setStatus(''); // so that a second opening of the same page is a new text
    flushSync(() => setOpen(next)); // the target of the focus is neither hidden nor inert after it
    (next ? inside() : button.current!).focus();
  }, []);
  const context = useMemo(() => ({ report: setShown, show: () => toggle(true) }), [toggle]);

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
        if (!same) typed.current = false;
        visit(new URL(href, location.origin).searchParams.get('name'), same);
      } else if (!same || leaving() || loading) {
        push(href, { scroll: !same }); // for the shown page it cancels a change to another page or timeframe that still loads
      }
      if (!beside().matches && !panel.current!.hidden) toggle(false);
      if (panel.current!.hidden) setStatus(`Opened ${to.label}`);
    };
    // a strategy without an active version has no id, only `selected`
    const isShown = ({ page, id, href }: typeof to) => !href && page === here.current.page && (!id || id === (here.current.selected ?? here.current.id));
    if (!typed.current || isShown(to)) return go();
    setAsked({ label: to.label, go });
    dialog.current!.showModal();
  }, [push, replace, toggle]);
  const onInput = (e: FormEvent) => {
    if ((e.target as Element).matches('textarea, input:not([type=checkbox], [type=radio], [type=range])')) typed.current = true;
  };
  // the operator left the page with the text, so an open question about it has no subject
  useLayoutEffect(() => { typed.current = false; dialog.current!.close(); }, [path]);

  // a window that became smaller made the focused part of the page inert
  useEffect(() => { if (covers && !panel.current!.contains(document.activeElement)) inside().focus(); }, [covers]);

  // the keyboard of a phone makes only the visual viewport lower
  useLayoutEffect(() => {
    const view = window.visualViewport;
    if (!covers || !view) return;
    const fit = () => { panel.current!.style.cssText = `--view-top: ${view.offsetTop}px; --view-height: ${view.height}px`; };
    fit();
    view.addEventListener('resize', fit);
    view.addEventListener('scroll', fit);
    return () => { view.removeEventListener('resize', fit); view.removeEventListener('scroll', fit); };
  }, [covers]);

  // the chart of an earlier page never counts for the page of this address
  const reported = section === 'instruments' && shown?.slug === slug ? shown : null;
  const waiting = section === 'instruments' && !reported;
  const chart = reported?.symbol && reported.granularity ? { instrument: reported.symbol, granularity: reported.granularity } : null;
  const { page, id, title, sees, questions } = copilotPage(path, shown?.strategy);
  const label = chart ? `${reported!.name}, ${chart.granularity}` : title;
  useLayoutEffect(() => { here.current = { page, id: chart ? `${chart.instrument} ${chart.granularity}` : id ?? '', label, selected: shown?.selected, visit: shown?.visit }; });
  return (
    <CopilotContext value={context}>
      <MainNav button={button} open={open} covered={covers} onToggle={() => toggle(!open)} />
      <div className={open ? 'page beside' : 'page'} inert={covers} onInput={onInput}>{children}</div>
      <aside ref={panel} id="copilot" className="copilot" aria-labelledby="copilot-title" hidden={!open} tabIndex={-1}
        onKeyDown={(e) => { if (e.key === 'Escape' && !(e.target as Element).closest('dialog')) toggle(false); }}>
        <ChatPanel open={open} view={{ page, id, ...chart }} questions={questions} waiting={waiting} onClose={() => toggle(false)} onLeave={leave}>
          {waiting ? 'Reading the chart of this page…'
            : reported && !chart ? 'The chart could not be read. The copilot sees no data of this page.'
              : sees ? <>Sees <strong>{label}</strong>: {sees}</>
                : <><strong>{title}</strong>: the copilot sees no data of this page</>}
        </ChatPanel>
      </aside>
      <p role="status" className="sr-only">{status}</p>
      <ConfirmDialog ref={dialog} title="Leave this page?" confirmLabel="Leave" onConfirm={() => asked?.go()}>
        You typed on this page. If the copilot opens “{asked?.label}”, text that you did not save is lost.
      </ConfirmDialog>
    </CopilotContext>
  );
}
