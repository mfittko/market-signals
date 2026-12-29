import type { Fill } from './chat-stream.ts';

type Field = Fill['fields'][number];
type Control = HTMLInputElement | HTMLTextAreaElement | HTMLSelectElement | HTMLButtonElement;

export const FILLED = 'Filled in by the copilot, not saved';
const filled = new WeakMap<Element, string>(); // the text of each marked field
const optionOf = (el: HTMLSelectElement, name: string) => [...el.options].find((o) => o.text === name);

// The control that takes the value of a field, or none while the page cannot take it. Only a text field takes any text, so a
// password field is refused here too. A group of buttons takes the value of one button.
function controlOf({ field, value }: Field): Control | undefined {
  const el = document.querySelector<HTMLElement>(`main [data-copilot="${CSS.escape(field)}"]`);
  if (el instanceof HTMLSelectElement) return !el.disabled && optionOf(el, value) ? el : undefined;
  if (el instanceof HTMLTextAreaElement) return el.disabled || el.readOnly ? undefined : el;
  if (el instanceof HTMLInputElement) {
    const takes = el.type === 'checkbox' ? value === 'on' || value === 'off' : el.type === 'text' && !el.readOnly;
    return takes && !el.disabled ? el : undefined;
  }
  return [...el?.querySelectorAll('button') ?? []].find((b) => b.value === value && !b.disabled);
}

// All controls of the fields, or none when one is missing.
export function controlsOf(fields: Field[]): Control[] | undefined {
  const found = fields.map(controlOf);
  return found.every((el) => el) ? found as Control[] : undefined;
}

export const isMarked = (el: Element) => filled.has(el);
export function unmark(el: Element) {
  if (!filled.delete(el)) return;
  el.removeAttribute('data-filled');
  el.removeAttribute('aria-description');
}
// for a page that replaces the text of a field itself
export const unmarkReplaced = (el: HTMLTextAreaElement | null) => { if (el && filled.get(el) !== el.value) unmark(el); };

// Sets the value with the setter of the element and sends the event of a user, so the page calls its own onChange. A field of a
// form gets a mark, and a filter acts at once.
export function fillControl(el: Control, value: string) {
  if (el instanceof HTMLButtonElement) return el.click();
  if (el instanceof HTMLInputElement && el.type === 'checkbox') {
    if (el.checked !== (value === 'on')) el.click();
  } else {
    const select = el instanceof HTMLSelectElement;
    Object.getOwnPropertyDescriptor(Object.getPrototypeOf(el), 'value')!.set!.call(el, select ? optionOf(el, value)!.value : value);
    el.dispatchEvent(new Event(select ? 'change' : 'input', { bubbles: true }));
  }
  if (!el.form) return;
  filled.set(el, el.value);
  el.dataset.filled = '';
  el.setAttribute('aria-description', FILLED);
}

// Shows a field, also when it stands in another tab of the Settings page.
export function reveal(el: Control) {
  const tab = el.closest<HTMLElement>('[data-tab][hidden]');
  if (tab) document.getElementById(`settings-tab-${tab.dataset.tab}`)!.click();
  requestAnimationFrame(() => el.scrollIntoView({ block: 'nearest' })); // the tab has rendered
}
