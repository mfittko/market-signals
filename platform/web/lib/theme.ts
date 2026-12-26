// The colours of this browser. Without a choice, globals.css follows the mode of the device.
export type Theme = 'light' | 'dark';
const KEY = 'ms-theme';

// Runs in the head, so the first frame has the chosen colours. A constant text: a content security policy can allow it by its hash.
export const THEME_SCRIPT = `try{const t=localStorage.getItem('${KEY}');if(t==='light'||t==='dark')document.documentElement.dataset.theme=t}catch{}`;

export const shownTheme = () => document.documentElement.dataset.theme as Theme | undefined;

export function setTheme(theme?: Theme) {
  const root = document.documentElement;
  if (theme) root.dataset.theme = theme; else delete root.dataset.theme;
  try { if (theme) localStorage.setItem(KEY, theme); else localStorage.removeItem(KEY); } catch { /* blocked storage: the choice lasts until the next load */ }
}
