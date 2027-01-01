'use client';
import { useEffect, useId, useRef, useState } from 'react';
import type { DeskRow } from '@/lib/api';
import { findItems, shortName } from '@/lib/desk-order';
import { mergeMatches, useInstrumentSearch } from '@/lib/instrument-search';

export type Found = Pick<DeskRow, 'symbol' | 'name' | 'market'>;
const label = (row: Found) => { const { lead, second } = shortName(row); return `${lead}, ${second}`; };

// The field "Instrument" with the search of the Desk. It lists instruments only for a typed text, and only an entry of the
// list is a choice: each change of the text takes the choice back, so an old one is never saved beside another text.
export function InstrumentSearch({ rows, value, choose, className }: { rows?: Found[]; value: string; choose: (symbol: string) => void; className?: string }) {
  const { text, found, type, enter, clear, opened } = useInstrumentSearch();
  const [marked, setMarked] = useState(''); // the symbol that the arrow keys reached
  const box = useRef<HTMLInputElement>(null), panel = useRef<HTMLDivElement>(null), id = useId();
  const chosen = rows?.find((r) => r.symbol === value);
  const open = !!text.trim() && !!found.query;
  const own = open ? findItems((rows ?? []).map((row) => ({ row })), found.query).map((i) => i.row.symbol) : [];
  const list = open ? mergeMatches(own, found).flatMap((symbol) => rows?.filter((r) => r.symbol === symbol) ?? []) : [];
  const at = list.findIndex((r) => r.symbol === marked);
  const pick = (row: Found) => { choose(row.symbol); clear(); setMarked(''); box.current?.focus(); };
  const move = (to: number) => {
    const next = list[(to + list.length) % list.length];
    setMarked(next.symbol);
    document.getElementById(`${id}-${next.symbol}`)?.scrollIntoView({ block: 'nearest' });
  };
  // only for Enter, which waits for the answer; a late one takes no focus back from another field
  useEffect(() => { if (opened && list[0] && document.activeElement === box.current) pick(list[0]); }, [opened]);
  useEffect(() => { box.current?.setCustomValidity(text && !chosen ? 'Choose an instrument from the list.' : ''); }, [text, chosen]);
  useEffect(() => { if (chosen && document.activeElement === box.current) box.current?.select(); }, [value]); // the next typed text replaces the choice
  useEffect(() => { if (open) panel.current?.scrollIntoView({ block: 'nearest' }); }, [open, list.length]);
  return <>
    <label className={className}><span>Instrument</span>
      <input ref={box} type="text" role="combobox" aria-autocomplete="list" aria-expanded={list.length > 0} aria-controls={`${id}-list`} aria-activedescendant={at < 0 ? undefined : `${id}-${marked}`}
        placeholder="Find an instrument" autoComplete="off" autoCorrect="off" required disabled={!rows} value={text || (chosen ? label(chosen) : '')}
        onClick={(e) => { if (chosen) e.currentTarget.select(); }} onInput={(e) => e.stopPropagation()} // a search is no typed text that the copilot protects
        onChange={(e) => { type(e.target.value); setMarked(''); choose(''); }}
        onKeyDown={(e) => {
          if (e.key === 'Escape') { type(''); setMarked(''); }
          else if (e.key === 'Enter' && text.trim()) { e.preventDefault(); if (at < 0) enter(); else pick(list[at]); }
          else if (list.length && (e.key === 'ArrowDown' || e.key === 'ArrowUp')) { e.preventDefault(); move(e.key === 'ArrowDown' ? at + 1 : at < 0 ? -1 : at - 1); }
        }} />
    </label>
    <div ref={panel} className={`matches${open ? ' open' : ''}`}>
      <ul id={`${id}-list`} role="listbox" aria-label="Instruments" tabIndex={-1} hidden={!list.length}>
        {list.map((r) => <li key={r.symbol} id={`${id}-${r.symbol}`} role="option" aria-selected={r.symbol === marked} onMouseDown={(e) => e.preventDefault()} onClick={() => pick(r)}>{label(r)}</li>)}
      </ul>
      <div role="status" className="small muted">{open && (list.length ? `${list.length} ${list.length === 1 ? 'match' : 'matches'}.` : !found.open && 'No instrument matches. Add a US stock or fund in Settings, tab Providers.')}
        {open && found.failed && ' Other words could not be searched.'}</div>
    </div>
  </>;
}
