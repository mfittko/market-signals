#!/usr/bin/env node
// Records the Node news parse, escalation and merge that the Go news package must reproduce.
// Run from the repository root: node scripts/record-news-golden.mjs
// It writes platform/internal/news/testdata/node.json. It reads the test/fixtures/sentinel_* feeds and stubs the
// fetcher with bodies built in this file, so it makes no network call. The file stays as frozen data when the Node
// engine is removed.
import { readFileSync, writeFileSync } from 'node:fs';
import {
  ESCALATION_LEXICON, computeEscalation, fetchSentinelNews, normalizeGdeltArticle, normalizeRssItem, parseFeedItems,
} from '../skills/market-sentinel/scripts/sentinel_news.mjs';

const fixture = (name) => readFileSync(new URL(`../test/fixtures/${name}`, import.meta.url), 'utf8');
const pick = ({ source, title, timeIso, summary, url, tone, themes, escalation }) => ({ source, title, timeIso, summary, url, tone, themes, escalation });

const rssFixtures = [
  ['sentinel_google_news.xml', 'google-news'],
  ['sentinel_aljazeera.xml', 'al-jazeera'],
  ['sentinel_oilprice.xml', 'oilprice'],
  ['sentinel_yahoo.xml', 'yahoo'],
  ['sentinel_atom.xml', 'atom'],
];
const fixtures = rssFixtures.map(([file, source]) => ({
  file, source, items: parseFeedItems(fixture(file)).map((r) => pick(normalizeRssItem(source, r))),
}));
fixtures.push({
  file: 'sentinel_gdelt.json', source: 'gdelt', items: JSON.parse(fixture('sentinel_gdelt.json')).articles.map((a) => pick(normalizeGdeltArticle(a))),
});

const escalationCases = [
  ...ESCALATION_LEXICON.map((kw) => ({ title: `Report: ${kw} news`, summary: null, tone: null })),
  { title: 'Workers strike at the port', summary: null, tone: null },
  { title: 'Exporter strikes a deal', summary: null, tone: null },
  { title: 'Trade war fears', summary: null, tone: null },
  { title: 'CEO wins an award', summary: null, tone: null },
  { title: 'Analysts warn of a glut', summary: null, tone: null },
  { title: 'Quiet session', summary: 'Talk of an EMBARGO grows', tone: null },
  { title: 'Quiet session', summary: null, tone: -5.1 },
  { title: 'Quiet session', summary: null, tone: -4.9 },
  { title: 'Quiet session', summary: null, tone: -5 },
].map((c) => ({ ...c, want: computeEscalation(c) }));

const rssBody = (items) => `<rss><channel>${items.map((it) => `<item><title>${it.title}</title><link>${it.url}</link>${
  it.time ? `<pubDate>${new Date(it.time).toUTCString()}</pubDate>` : ''}<description>${it.summary ?? ''}</description></item>`).join('\n')}</channel></rss>`;
const gdeltBody = (items) => JSON.stringify({
  articles: items.map((it) => ({
    url: it.url, title: it.title, seendate: it.time && it.time.replace(/[-:]/g, '').replace(/\.\d{3}/, ''), tone: it.tone, themes: it.themes,
  })),
});
const hostSource = {
  'news.google.com': 'google-news', 'api.gdeltproject.org': 'gdelt', 'www.aljazeera.com': 'al-jazeera', 'oilprice.com': 'oilprice', 'feeds.finance.yahoo.com': 'yahoo',
};

// A source given as a string is sent as that body, unchanged.
async function merge(name, nowIso, sources) {
  const bodies = Object.fromEntries(Object.entries(sources).map(([s, items]) => [s,
    typeof items === 'string' ? items : s === 'gdelt' ? gdeltBody(items) : rssBody(items)]));
  const fetcher = async (url) => {
    const body = bodies[hostSource[new URL(url).hostname]];
    return body == null ? { ok: false, status: 404 } : { ok: true, status: 200, text: async () => body };
  };
  const result = await fetchSentinelNews({ query: 'oil', yahooSymbol: 'CL=F', fetcher, now: Date.parse(nowIso), log: () => {} });
  return { name, now: nowIso, bodies, items: result.items.map(pick) };
}

const now = '2026-07-23T12:00:00.000Z';
const at = (t, day = '23') => `2026-07-${day}T${t}.000Z`;
const rules = await merge('rules', now, {
  'google-news': [
    { title: 'Tanker hit near Hormuz - Reuters', url: 'https://n.example/dup', time: at('11:00:00') },
    { title: 'Fed holds rates', url: 'https://n.example/undated-1' },
    { title: 'Edge of the window', url: 'https://n.example/edge', time: at('00:00:00') },
    { title: 'Old story', url: 'https://n.example/old', time: at('23:59:59', '22') },
    // Suffixes normTitle keeps: 31 UTF-16 units, 5 words, and one with ':'. Each has a bare twin in al-jazeera.
    { title: 'Pipeline restarts - Northern Hemisphere Energy Wire', url: 'https://n.example/long-suffix', time: at('08:10:00') },
    { title: 'Refinery output climbs - Oil and Gas News Today', url: 'https://n.example/five-words', time: at('08:20:00') },
    { title: 'Oil rises - Analysts say: more', url: 'https://n.example/colon', time: at('08:30:00') },
  ],
  gdelt: [
    { title: 'Tanker hit near Hormuz', url: 'https://n.example/gdelt-1', time: at('11:05:00'), tone: -6.5, themes: 'MARITIME_INCIDENT;' },
    { title: 'Another headline on the same url', url: 'https://n.example/dup', time: at('10:00:00') },
    { title: 'Equal time A', url: 'https://n.example/eq-a', time: at('09:00:00'), themes: '' },
  ],
  'al-jazeera': [
    { title: 'Equal time B', url: 'https://n.example/eq-b', time: at('09:00:00') },
    { title: 'Undated two', url: 'https://n.example/undated-2' },
    { title: 'Pipeline restarts', url: 'https://n.example/long-suffix-twin', time: at('08:15:00') },
    { title: 'Refinery output climbs', url: 'https://n.example/five-words-twin', time: at('08:25:00') },
    { title: 'Oil rises', url: 'https://n.example/colon-twin', time: at('08:35:00') },
  ],
  oilprice: [
    { title: 'Old story, retold', url: 'https://n.example/old', time: at('08:00:00') },
    { title: 'OPEC cut talk', url: 'https://n.example/opec', time: at('10:30:00') },
  ],
  yahoo: [{ title: 'Stocks rally - Yahoo Finance', url: 'https://n.example/stocks', time: at('07:00:00') }],
});

// 37 items in the bodies; the per-source cap of 10 leaves 35, the total cap 30. Some times repeat across sources.
let n = 0;
const counts = { 'google-news': 12, gdelt: 8, 'al-jazeera': 8, oilprice: 5, yahoo: 4 };
const cap = await merge('cap', now, Object.fromEntries(Object.entries(counts).map(([source, count]) => [source, Array.from({ length: count }, (_, j) => ({
  title: `${source} story ${j}`, url: `https://n.example/${source}/${j}`, time: new Date(Date.parse(now) - ((n++ * 13) % 30) * 1200000).toISOString(),
}))])));

// Malformed replies: a failing source adds nothing, the others stay.
const edges = await merge('edges', now, {
  'google-news': '<rss><item><title>Unclosed first</title><item><title>Inner</title><link>https://n.example/inner</link></item>'
    + '<item><title>No link</title><pubDate>Thu, 23 Jul 2026 11:00:00 GMT</pubDate></item>'
    + '<item><title>No weekday, offset</title><link>https://n.example/no-weekday</link><pubDate>23 Jul 2026 10:00:00 +0000</pubDate></item>'
    + '<item><title>No weekday, zone</title><link>https://n.example/no-weekday-zone</link><pubDate>23 Jul 2026 09:30:00 EDT</pubDate></item>'
    + '<item><title>Unclosed last</title><link>https://n.example/unclosed</link></channel></rss>',
  gdelt: 'Your query was too short or too long.',
  'al-jazeera': '',
  oilprice: [{ title: 'OPEC cut talk', url: 'https://n.example/opec', time: at('10:30:00') }],
});
const noArticles = await merge('gdelt-no-articles', now, {
  gdelt: '{"status":"no results"}',
  oilprice: [{ title: 'OPEC cut talk', url: 'https://n.example/opec', time: at('10:30:00') }],
});

writeFileSync(new URL('../platform/internal/news/testdata/node.json', import.meta.url), `${JSON.stringify({ fixtures, escalation: escalationCases, merges: [rules, cap, edges, noArticles] }, null, 2)}\n`);
