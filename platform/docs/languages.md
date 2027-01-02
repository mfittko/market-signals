# Languages of the console

The console is prepared for English, Spanish, German and French. The language stands in the browser storage under
`ms-language` with the value `es`, `de` or `fr`. Each other value, and a blocked storage, means English. A script in the head
sets `lang` of the page before the first frame, and [text.ts](../web/lib/text.ts) reads it once. Settings has no choice of a
language yet, and most pages are still English.

## Add a text

1. Write the English text in the code, inside one of these functions of `text.ts`:

   | Text | Call |
   |---|---|
   | Plain, or with values | `t('Open run #{run}', { run })` |
   | With a link | `rich('Read the {link} first.', { link: <Link key="link" href="/alerts">{t('rules')}</Link> })` |
   | With a number of things | `count(n, '{n} trade', '{n} trades')`. Both texts hold `{n}`, because French uses the first one for 0 too. |

2. Add one line to a file in [texts](../web/lib/texts/), with the Spanish, the German and the French text in this order:
   `'Log in': ['Iniciar sesión', 'Anmelden', 'Se connecter'],`. A new file also needs its place in `TEXTS` of `text.ts`.
3. Run `pnpm typecheck` and `pnpm test` in `platform/web`.

- The English text is the key. After a change of an English text, change its key and read its three translations again.
- An English word with two roles gets a mark that nobody sees: `t('Stop')` for the price and `t('Stop|button')` for the button.
- The server does not know the console language. A component with texts shows them only in the browser, as
  [NotFound.tsx](../web/components/NotFound.tsx) does. A text from the server would appear in English first.
- When a translation does not fit, make it shorter. After that, let it wrap. Do not cut it and do not make the font smaller.
- "Paper" always gets words that say that no real money moves.

## Dates and numbers

| Value | Function | English | German |
|---|---|---|---|
| Date and time | `when(at)` in [time.ts](../web/lib/time.ts) | Dec 31, 15:04 | 31. Dez., 15:04 |
| Date | `day(at)` in `time.ts` | Dec 31 | 31. Dez. |
| Time | `time(at)` in `time.ts` | 15:04 | 15:04 |
| Amount | `amount(value, 2)` in `text.ts` | 1,234.56 | 1.234,56 |
| Price, without a separator for thousands | `price(value, 1)` in `text.ts` | 4079.9 | 4079,9 |

Dates and times use the time zone of the browser. Number fields stay browser fields of the type `number`.

## Push messages

The English Go format is the key in [api.json](../web/lib/texts/api.json), which Go embeds through
[embed.go](../web/lib/texts/embed.go). A producer calls `say.Format` with a literal English format. The syntax-tree
check in [say_test.go](../internal/say/say_test.go) fails when an entry is missing, changed or has other values in
its format.

## Words that stay in English

- Names of instruments, tickers, strategies, agents, models and providers
- Timeframes such as M5, and currency codes
- Market Signals, Copilot, Desk, Supertrend, EMA, RSI, VWAP, ATR, long, short
- Texts of strategies, prompts and trader memories, and the reasons that a model writes
- The page `/catalogue`

A text that is exactly one of the words from Market Signals to short needs no `t`.

## Fixed words

| English | Spanish | German | French |
|---|---|---|---|
| run | ejecución | Lauf | exécution |
| position | posición | Position | position |
| instrument | instrumento | Instrument | instrument |
| address of a page | dirección | Adresse | adresse |
| not found | no encontrado, no encontrada | nicht gefunden | introuvable |

Never use "ejecución" or "exécution" for the filling of an order, because a reader can take it for a run.

Add a word here when a second page needs it.

## Checks

`pnpm typecheck` fails for a text without an entry and for an entry without one of the three languages. The test
[text.test.mjs](../web/lib/text.test.mjs) names the text and the file of each other fault: an empty translation, other names in
the braces, an entry that no code uses, the same key twice, a text of `count` without `{n}`, a text with names in braces that gets
no values, and a text that does not go through `t`. The list `UNTRANSLATED` in this test holds the files that are not translated
yet. Take a file off the list when all its texts go through `t`.

The checks do not prove that a translation is right. They also do not see that one English word has two roles, so read each
text with one word at its place. The test does not find a text with only one lowercase word in a code literal, also in a template
with values such as `${total} recorded`, so search a file for these texts before it leaves the list.
