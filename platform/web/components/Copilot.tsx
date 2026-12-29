'use client';
import { usePathname } from 'next/navigation';
import { createContext, useCallback, useContext, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore, type ReactNode } from 'react';
import { flushSync } from 'react-dom';
import { ChatPanel } from '@/components/ChatPanel';
import { MainNav } from '@/components/MainNav';
import { copilotPage } from '@/lib/copilot-pages';

// what an instrument page shows; without a symbol its first read failed. The Strategies page reports its open strategy.
type Shown = { slug?: string; symbol?: string; name?: string; granularity?: string; strategy?: string };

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
  const path = usePathname(), [, section, slug] = path.split('/');
  const [open, setOpen] = useState(false);
  const [shown, setShown] = useState<Shown | null>(null);
  const covers = !useSyncExternalStore(onBeside, () => beside().matches, () => true) && open;
  const button = useRef<HTMLButtonElement>(null);
  const panel = useRef<HTMLElement>(null);
  // the title of a panel over the page, so that the keyboard of a phone stays closed
  const inside = () => panel.current!.querySelector<HTMLElement>(beside().matches ? 'textarea' : 'h2')!;
  const toggle = useCallback((next: boolean) => {
    flushSync(() => setOpen(next)); // the target of the focus is neither hidden nor inert after it
    (next ? inside() : button.current!).focus();
  }, []);
  const context = useMemo(() => ({ report: setShown, show: () => toggle(true) }), [toggle]);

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
  return (
    <CopilotContext value={context}>
      <MainNav button={button} open={open} covered={covers} onToggle={() => toggle(!open)} />
      <div className={open ? 'page beside' : 'page'} inert={covers}>{children}</div>
      <aside ref={panel} id="copilot" className="copilot" aria-labelledby="copilot-title" hidden={!open} tabIndex={-1}
        onKeyDown={(e) => { if (e.key === 'Escape' && !(e.target as Element).closest('dialog')) toggle(false); }}>
        <ChatPanel open={open} view={{ page, id, ...chart }} questions={questions} waiting={waiting} onClose={() => toggle(false)}>
          {waiting ? 'Reading the chart of this page…'
            : reported && !chart ? 'The chart could not be read. The copilot sees no data of this page.'
              : sees ? <>Sees <strong>{chart ? `${reported!.name}, ${chart.granularity}` : title}</strong>: {sees}</>
                : <><strong>{title}</strong>: the copilot sees no data of this page</>}
        </ChatPanel>
      </aside>
    </CopilotContext>
  );
}
