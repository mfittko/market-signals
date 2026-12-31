---
title: Guide · Market Signals
description: How to run Market Signals on your own machine, and what a trading day looks like in the console.
---

# Using Market Signals

<p class="lede">You run Market Signals on your own machine. It needs macOS or Linux, Go, Node 22.18 or later, pnpm, jq, openssl and sqlite3, and a language model key or a Claude Code login. Market data needs no key.</p>

## Start the console

One command starts the control plane, the worker and the console. They keep their data in one SQLite file, `platform/.dev/dev/ms.db`, which the first `up` creates.

```sh
git clone https://github.com/mfittko/market-signals
cd market-signals/platform
scripts/dev.sh up
open http://127.0.0.1:3000
```

In the console's Settings, choose a model provider and enter its endpoint and key. This provider drives the copilot chat. It also drives the alert filter of the Go control plane, unless the card "Model of the alert filter" holds its own model. The console's `llm` agents need an OpenAI-compatible endpoint and key. Only agents with the `claude-code` runtime use your local Claude Code login. Then tick the markets and timeframes you want to watch.

The console saves these settings in the same database.

## Check the desk

The desk lists every watched market. Each card shows the live price, a strip of recent candles, the bot state, the agents, the last signal and the age of its data. Star a market to keep it at the top, and pick a small, medium or large tile.

![The desk with its watched markets.](screen:desk "You can filter the desk by market type, or show only markets with a bot or agent on.")

## Open a market

The instrument page shows the live chart with the supertrend line, each flip, volume and news markers. The table below it lists every signal with the filter's verdict and reason. The right column holds the advisory prediction, the agents and the latest headlines. You can zoom the chart along its time axis.

![The WTI M5 instrument page.](screen:instrument "Live candles, signals with their verdicts, agents and news on one page.")

Each ◆ below a candle marks news that arrived during that candle. A red ◆ includes an escalation. Hover a candle to see its open, high, low and close, the supertrend, any flip or paper trade on it, and up to three of its headlines with their source.

![The WTI M5 chart with a candle tooltip that lists three headlines.](screen:chart-news "Hovering a candle with a news marker shows its prices, the supertrend and the headlines from that candle.")

## Read the news

The news card on the instrument page shows headlines in English and only those that can move this market. The model translates each headline, judges its relevance and summarizes the article, and the console keeps those results. The card opens on escalations, and you can switch to all relevant headlines. Hover a headline to read its summary.

![The news card for WTI.](screen:news "Each headline names its source and shows whether it was translated, summarized or flagged as an escalation.")

The free news stack needs no key: Google News, GDELT, Al Jazeera, OilPrice.com and Yahoo Finance. For fresher articles, get a [NewsAPI.ai](https://newsapi.ai) key. The copilot chat uses it when you ask for news. It reads `NEWSAPI_AI_KEY` from the settings. The Settings page has no field for this key, so send it with `PATCH /api/v1/settings`. Choose the NewsAPI.ai mode, `auto`, `shadow` or `off`, on the Settings page. These chat requests are not counted against a budget.

The alert filter, the bots and the agents read the free sources only. In `shadow` the chat fetches the NewsAPI.ai articles but does not show them to the model. GNews is a second provider for the chat and stays off until you enable it.

## Ask for a prediction

The prediction card on the instrument page asks a paid prediction provider whether to enter long, short or not at all on the current candle, judged over the next 3 candles. It shows the three probabilities, the confidence, a setup quality score and earlier runs. Press "Predict now", or tick "Auto-update" to run it on each new candle while the console tab is visible. When the tab comes back from the background, it runs once to catch up on a candle it missed. Predictions run on M1, M5, M15, M30, H1 and H4.

![The prediction card for WTI M5.](screen:prediction "One prediction with its probabilities, setup quality and the warning that it has no demonstrated edge.")

Prediction is off by default. Enter the provider key and switch it on in the "Prediction model" card on the console Settings page. Every run is a paid provider call. The prediction is advisory: the bots, the alert filter and the notifier never read it. When an auto-updated prediction flips between long and short, the visible console tab can send a desktop notification. This needs the browser's notification permission and the "Prediction flips between long and short" option under "Desktop notifications from this console" on the Settings page. In a historic backtest these predictions were not more accurate than chance, so treat a prediction as one input among others.

## Ask the copilot

The copilot is available on every page of the console. In a wide window, the button "Copilot" in the menu opens a panel beside the page. On a phone or in another small window, a round button at the lower right opens it over the whole window. The panel stays open when you change the page, and a running answer continues. A line at the top names what the copilot sees of the page. A tap on one of the three questions sends it at once, and text that you typed stays in the message field. With a stored OpenAI key or an OpenAI-compatible endpoint and its key, that provider writes these questions for the open page and the last answer, and each new set is one short paid call. This is also the case when the copilot runs on your Claude Code login. While the panel is open, the console sends your trader memory, the list of all instruments, the data of the open page and the last messages of the conversation to the provider of this key, without a question from you. Without such a key, or with a selected provider that cannot run the copilot, each page keeps its fixed questions.

The copilot runs on your configured model provider: on OpenAI, on an OpenAI-compatible endpoint or on your Claude Code login. It has no backend for the Anthropic API or for pi. Each question carries your trader memory, the list of all instruments of the console and the last messages of the conversation. On an instrument page it also carries the chart: the quote, the latest candles, the latest signals and the indicator summary. On every other page except the catalogue it carries the data of that page: the system state on the Desk and in Settings, the paper account on the Portfolio, and the strategies, runs or alert rules on their pages. This data goes to your model provider. Keys, logins, error texts and headlines stay out of it. The proposal text of an open run goes in as untrusted data, and it can mention a headline or a signal reason. For news, a prediction or an alert rule on such a page, name the instrument in your question. With OpenAI or an OpenAI-compatible endpoint, the copilot can widen that context with tools: FXEmpire articles, the breaking-news feed (with NewsAPI.ai when it is configured), Truth Social posts, live rates and, when predictions are on, the market prediction. Claude Code answers without tools.

![The copilot chat on the WTI page, answering with linked headlines.](screen:chat "The copilot ties fresh headlines to the chart and the last signal, with links to each article.")

A conversation is not tied to a chart, so you can continue it on another page. "History" lists all saved conversations, the newest first, and you can reopen one there. With tools, the copilot can open a page for you, for example when you ask "Show me the silver chart", and a button in the conversation leads back to the page before. When you typed on a page, it asks before it leaves that page. On your Claude Code login it cannot open pages. With tools, it can also save an inactive draft of a strategy or gate prompt, which you activate yourself. It can also propose a memory, a new alert rule, the change or the deletion of a stored rule, the switch of a paper bot or of the flip and impulse messages of a watched pair, the activation of a strategy version, and the start of one check of an agent. Each proposal is a card with the old and the new value as the console stores them. The card of a bot also says what happens to its open position, or why the bot opens nothing after you switch it on. The card of a check says whether it makes paid model calls. Nothing is done before you press the button of the card, "Create", "Change rule", "Delete rule", "Save memory", "Switch on", "Switch off", "Activate" or "Start check", and a written "yes" confirms nothing. A card expires after 15 minutes. With tools, the copilot also switches a stored alert rule on or off at once when you ask for it. The line in the conversation has the button "Undo", and the Alerts page shows "Muted by the copilot" beside a rule that it switched off. One answer makes at most one change, draft or card, so ask for the next one in a new message.

With tools, the copilot can also set the filters of a page, change the tab of the Settings page and fill in two forms: the text of a strategy and "Signal filter and news" in Settings. Ask for example "Open the strategy silver-trend and add a time stop". A filled field has a dashed frame and the text "Filled in by the copilot, not saved". The copilot never presses Save. Read the text first, because Save makes a strategy text the active version. When you typed on the page, the copilot asks before it replaces text in a form.

## Ask an agent

Press "Check this one now" on an agent, or "Check all now" to ask every model agent of the market. The console freezes the current state and asks the agent whether its strategy's entry conditions hold, and the answer arrives within seconds. The run page shows every tool call, every model round and the result of the safety checks.

![A finished run.](screen:run "The run page shows whether the agent chose hold or open, and why.")

The Runs page lists the newest 50 runs. The top of the page shows how many workers are online, and the summary line of the list includes the model spend of the day. The pipeline health card shows the queue, "Runs in progress", the cancel requests and "Last position check". It stands below the runs while all is well and above them when there is a fault. The Portfolio page shows the paper account, its open positions and its closed trades.

![The Runs page with the list of runs and the agents beside it.](screen:runs "The list of runs with the status, the agent proposal and the engine decision of each run, and the agents beside it.")

## Refine a strategy

A strategy is a versioned prompt. You can edit it, compare it with an earlier version or refine it with the coach. The guided coach asks one question at a time and marks a recommended answer. The automatic test replays past signals and reports which settings held up on data it did not tune on.

![The strategy editor.](screen:strategies "Each save creates a new version, and nothing changes until you press save.")

## Follow the alerts

The alerts page puts signals, agent proposals, paper trades, alert rule fires and follow-through watch messages on one time line. A desktop notification opens the matching instrument page.

![The alerts page.](screen:alerts "Signals and other alerts in time order.")

## Keep it local

Market Signals trades paper money only, and agents can only propose. Keep the console on your own machine, because remote access has no authentication yet.
