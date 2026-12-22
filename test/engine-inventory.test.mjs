// The list of every engine call in the console and every engine path in the Go code. A change that adds, moves or
// removes such a call updates LISTED in the same pull request.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';

// Console: "GET /engine/settings" per call; "?" is a call whose method the scan cannot read.
// Go: the engine path, or the method and route of an entry in the proxy allowlist. A repeated entry is a second use.
const LISTED = {
  'web/app/portfolio/page.tsx': ['GET /engine/portfolio'],
  'web/app/settings/page.tsx': ['GET /engine/settings', 'GET /engine/settings', 'POST /engine/settings'],
  'web/components/PredictionPanel.tsx': ['GET /engine/settings'],
  'web/lib/alerts.ts': ['GET /engine/portfolio', 'GET /engine/settings', 'GET /engine/settings', 'GET /engine/settings', 'GET /engine/signals', 'POST /engine/settings'],
  'web/lib/bots.tsx': ['GET /engine/settings'],
  'internal/api/desk_live.go': ['/api/signals'],
  'internal/api/proxy.go': ['/api', '/api/settings', 'DELETE /threads', 'GET /messages', 'GET /portfolio', 'GET /settings', 'GET /signals', 'GET /threads', 'POST /chat', 'POST /settings'],
  'internal/api/server.go': ['/api/health'],
  'internal/api/signals_overlay.go': ['/api/signals'],
  'internal/api/snapshot.go': ['/api/decision-context', '/api/indicators', '/api/portfolio'],
  'internal/api/watchers_guard.go': ['/api/portfolio', '/api/settings'],
  'internal/monitor/feed_store.go': ['/api/portfolio'],
  'internal/tools/tools.go': ['/api/portfolio', '/api/signals'],
};

// The console finds a call by its path text, so a template, a joined path and a path held in a variable count too.
// The path ends at "?", "${" or the closing quote.
const CONSOLE = /(?:\/engine(?![\w-])|(?<=['"`])engine(?=\/))((?:\/[\w-]*)*)([^'"`\n]*['"`](?:\s*,\s*(\{[^}]*|[^\s,)][^,)]*))?)?/g;
// Go: a path below /api outside our own /api/v1, also when it is joined or formatted; https addresses are other providers.
const GO_PATH = /(?<!https:\/\/[^"`\s]*|internal|cmd)\/api(?=[/"`%])(?!\/v1\b)((?:\/[\w-]*)*)/g;
const GO_ROUTE = /["`]((?:GET|POST|PUT|PATCH|DELETE) \/(?!api\b)[\w/-]*)/g;

function scan(files) {
  const found = {};
  for (const [file, text] of Object.entries(files)) {
    const code = text.replace(/^\s*\/\/.*$/gm, ''); // a comment line is no call
    const calls = file.endsWith('.go')
      ? [...[...code.matchAll(GO_PATH)].map((m) => m[0]), ...[...code.matchAll(GO_ROUTE)].map((m) => m[1])]
      : [...code.matchAll(CONSOLE)].map(([, path, , init]) => {
        const method = !init || init === 'undefined' ? 'GET' : /\bmethod:\s*['"`](\w+)/.exec(init)?.[1] ?? '?';
        return `${method} /engine${path}`;
      });
    if (calls.length) found[file] = calls.sort();
  }
  return found;
}

// One line per call that is found but not listed, or listed but not found.
function drift(listed, found) {
  const lines = (map) => Object.entries(map).flatMap(([file, calls]) => calls.map((c, i) => `${file}: ${c} (use ${calls.slice(0, i + 1).filter((x) => x === c).length})`));
  const [want, got] = [lines(listed), lines(found)];
  return [...got.filter((l) => !want.includes(l)).map((l) => `not listed: ${l}`), ...want.filter((l) => !got.includes(l)).map((l) => `listed but gone: ${l}`)];
}

function sources() {
  const root = join(import.meta.dirname, '..', 'platform');
  const skip = new Set(['node_modules', '.next', 'e2e']); // top-level folders of the console without console code
  const walk = (dir, wanted) => readdirSync(join(root, dir), { recursive: true }).map((f) => join(dir, f)).filter((f) => wanted.test(f) && !/_test\.go$|\.test\.\w+$/.test(f));
  const web = readdirSync(join(root, 'web'), { withFileTypes: true }).filter((e) => !skip.has(e.name))
    .flatMap((e) => (e.isDirectory() ? walk(join('web', e.name), /\.[cm]?[jt]sx?$/) : /\.[cm]?[jt]sx?$/.test(e.name) ? [join('web', e.name)] : []));
  return Object.fromEntries([...web, ...walk('cmd', /\.go$/), ...walk('internal', /\.go$/)].map((f) => [f, readFileSync(join(root, f), 'utf8')]));
}

test('every engine call of the console and every engine path in Go is listed', () => {
  assert.deepEqual(drift(LISTED, scan(sources())), [], 'update LISTED in test/engine-inventory.test.mjs');
});

test('an added, moved or removed engine call is reported', () => {
  const files = { 'web/a.ts': "api('/engine/settings');", 'internal/a.go': 'eng.Get(ctx, "/api/signals", q, &out)' };
  const listed = scan(files);
  assert.deepEqual(drift(listed, scan(files)), []);
  const after = (change) => drift(listed, scan({ ...files, ...change }));
  assert.deepEqual(after({ 'web/b.ts': "api('/engine/portfolio')" }), ['not listed: web/b.ts: GET /engine/portfolio (use 1)']);
  assert.deepEqual(after({ 'web/a.ts': "api('/engine/settings'); api('/engine/settings')" }), ['not listed: web/a.ts: GET /engine/settings (use 2)']);
  assert.deepEqual(after({ 'internal/b.go': 'eng.Get(ctx, "/api/chart", nil, &out)' }), ['not listed: internal/b.go: /api/chart (use 1)']);
  assert.deepEqual(after({ 'web/a.ts': '' }), ['listed but gone: web/a.ts: GET /engine/settings (use 1)']);
  assert.deepEqual(after({ 'internal/a.go': '' }), ['listed but gone: internal/a.go: /api/signals (use 1)']);
});

test('the scan reads each form of a console call', () => {
  for (const [code, want] of [
    ["api<{ a: string }>('/engine/settings')", 'GET /engine/settings'],
    ["api('/engine/portfolio', undefined, schema)", 'GET /engine/portfolio'],
    ["api('/engine/settings', { method: 'POST', body: JSON.stringify(p) })", 'POST /engine/settings'],
    ["api('/engine/settings', {\n  method: 'POST',\n})", 'POST /engine/settings'],
    ["api('/engine/settings', init)", '? /engine/settings'],
    ['api(`/engine/signals?instrument=${encodeURIComponent(i)}&limit=6`)', 'GET /engine/signals'],
    ['api(`/engine/${name}`)', 'GET /engine/'],
    ["const base = '/engine';", 'GET /engine'],
    ["fetch('/api/v1/engine/settings')", 'GET /engine/settings'],
    ["fetch(API + 'engine/settings')", 'GET /engine/settings'],
  ]) assert.deepEqual(scan({ 'web/a.ts': code }), { 'web/a.ts': [want] }, code);
  for (const code of ["api('/runs')", "// api('/engine/settings')", "const s = 'engine';", "import x from './engine-state'", 'the engine answers'])
    assert.deepEqual(scan({ 'web/a.ts': code }), {}, code);
});

test('the scan reads each form of an engine path in Go', () => {
  for (const [code, want] of [
    ['s.eng.GetCached(ctx, ttl, "/api/signals", q, &raw)', '/api/signals'],
    ['path := "/api/settings"', '/api/settings'],
    ['r2.URL.Path = "/api" + sub', '/api'],
    ['u := fmt.Sprintf("%s/api/chart?n=%d", base, n)', '/api/chart'],
    ['u := fmt.Sprintf("/api/%s", name)', '/api/'],
    ['u := `http://127.0.0.1:1/api/chart`', '/api/chart'],
    ['var engineRoutes = map[string]bool{"POST /settings": true}', 'POST /settings'],
  ]) assert.deepEqual(scan({ 'internal/a.go': code }), { 'internal/a.go': [want] }, code);
  for (const code of ['m.HandleFunc("GET /api/v1/health", s.health)', '// reads "/api/settings"', 'import "x/platform/internal/api"', 'const u = "https://api.example.com/api/v2/doc"'])
    assert.deepEqual(scan({ 'internal/a.go': code }), {}, code);
});
