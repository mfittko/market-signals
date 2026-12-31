// The look of this browser: its colours, its design and its Desk. Without a choice, globals.css follows the mode of the device
// and shows its own design, which has the name Standard. designs.css holds the other designs, and DeskSplit.tsx the other Desk.
export const LOOKS = { theme: ['light', 'dark'], design: ['ledger', 'grid', 'signpost'], desk: ['split'] };
export type Look = keyof typeof LOOKS;
const keyOf = (look: Look) => `ms-${look}`;

// Runs in the head, so the first frame has the chosen look. A constant text: a content security policy can allow it by its hash.
export const THEME_SCRIPT = `try{for(const[k,all]of ${JSON.stringify(Object.entries(LOOKS))}){const v=localStorage.getItem('ms-'+k);if(all.includes(v))document.documentElement.dataset[k]=v}}catch{}`;

export const shownLook = (look: Look) => document.documentElement.dataset[look];

export function setLook(look: Look, value?: string) {
  const root = document.documentElement;
  if (value) root.dataset[look] = value; else delete root.dataset[look];
  try { if (value) localStorage.setItem(keyOf(look), value); else localStorage.removeItem(keyOf(look)); } catch { /* blocked storage: the choice lasts until the next load */ }
}
