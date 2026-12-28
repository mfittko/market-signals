// What the panel of the copilot says and asks on a page. `page` and `id` go to the api, which reads the data itself, so
// `sees` promises only what internal/api/chat_page.go sends. Without `sees`, the page has no data.
export type CopilotPage = { page: string; id?: string; title: string; sees?: string; questions: [string, string, string] };

// by the path without an id
const PAGES: Record<string, CopilotPage> = {
  '/': { page: 'desk', title: 'Desk', sees: 'system state, bots and instrument names', questions: ['Is anything wrong right now?', 'Which bots are on?', 'What did the models cost today?'] },
  '/instruments': { page: 'instrument', title: 'Instrument', sees: 'candles, signals and your standing rules', questions: ['What is the setup here?', 'Explain the last signal', 'What would change this view?'] },
  '/portfolio': { page: 'portfolio', title: 'Portfolio', sees: 'balance, positions and closed trades', questions: ['How did my bots do this week?', 'Worst bot in the last trades?', 'Explain the last trade'] },
  '/evaluation': { page: 'evaluation', title: 'Evaluation', sees: 'paper account, positions and closed trades', questions: ['How many trades won?', 'Best pair in the last trades?', 'Are these enough trades to judge?'] },
  '/positions': { page: 'position', title: 'Position', sees: 'paper account, all open positions and closed trades', questions: ['Which positions are open?', 'Which stop is the closest?', 'How did the last trades end?'] },
  '/strategies': { page: 'strategies', title: 'Strategies', sees: 'active versions and their use', questions: ['Which strategies are in use?', 'Which strategies are unused?', 'What changed last?'] },
  '/runs': { page: 'runs', title: 'Runs', sees: 'newest runs with proposal and check result', questions: ['What did the last runs propose?', 'Which runs were rejected?', 'Did any run fail?'] },
  '/runs/coverage': { page: 'coverage', title: 'Missed decisions', sees: 'newest runs with proposal and check result', questions: ['Did any of the newest runs fail?', 'When did each agent run last?', 'How long did the last runs take?'] },
  '/alerts': { page: 'alerts', title: 'Alerts', sees: 'alert rules and follow-through watches', questions: ['Which rules can still fire?', 'Which rule fired last?', 'How did the last watch end?'] },
  '/settings': { page: 'settings', title: 'Settings', sees: 'system state, model spend and bots, no other setting', questions: ['Which bots are on?', 'How much of the daily cap is used?', 'Is anything wrong right now?'] },
  '/catalogue': { page: 'catalogue', title: 'Catalogue', questions: ['What is a volume impulse?', 'What does a supertrend flip mean?', 'How do I size a position?'] },
};

// `strategy` is the open one of the Strategies page. The api refuses a name or a number of another form, so none is sent.
export function copilotPage(path: string, strategy?: string): CopilotPage {
  const [, section, id] = path.split('/');
  if (section === 'runs' && /^[1-9]\d{0,17}$/.test(id)) {
    return { page: 'run', id, title: `Run ${id}`, sees: 'its proposal, status and check result', questions: ['Explain this proposal', 'Did it pass the check?', 'How long did it take?'] };
  }
  if (section === 'strategies' && strategy && /^[A-Za-z0-9]([A-Za-z0-9 _.-]{0,62}[A-Za-z0-9_.-])?$/.test(strategy)) {
    return { ...PAGES['/strategies'], id: strategy, title: `Strategies, ${strategy}`, sees: 'its active version and the list of all', questions: ['Explain this strategy', 'What are its weak points?', 'Which strategies are unused?'] };
  }
  const known = PAGES[path] ?? (['instruments', 'positions'].includes(section) ? PAGES[`/${section}`] : undefined);
  return known ?? { ...PAGES['/catalogue'], title: 'This page' };
}
