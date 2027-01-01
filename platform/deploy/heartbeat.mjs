// Calls the address in MS_HEARTBEAT_URL each minute while the copy is healthy. A service outside the cluster sends a
// message when these calls stop. The log names the reason for each missing call and never holds the address, because
// everyone who knows it can fake a call. Only the test passes arguments: the address of health and the interval.
import { setTimeout as sleep } from 'node:timers/promises';

const [health = 'http://127.0.0.1:8080/api/v1/health', interval = 60_000] = process.argv.slice(2);
const MAX_BACKUP_AGE = 26 * 60 * 60;
// The first one is a notice that starts 60 days before a date. The second one lasts until 00:00 UTC.
const QUIET = ['calendar_ends', 'model_cap_reached'];

// node is the first process of the container, which gets no default action for this signal
process.on('SIGTERM', () => process.exit(143));

const log = (text) => console.log(new Date().toISOString(), text);
// A redirect is no success: its target can be any page. The time limit also ends an answer that stops in the middle.
const get = (url) => fetch(url, { redirect: 'manual', signal: AbortSignal.timeout(interval / 6) });
// only the code, because the message of an error can hold the address
const code = (e) => e.cause?.code ?? e.name;

const address = URL.parse(process.env.MS_HEARTBEAT_URL ?? '');
// fetch refuses an address with a name or a password
if (!['http:', 'https:'].includes(address?.protocol) || address.username || address.password) {
  console.error('error: MS_HEARTBEAT_URL is missing or is no web address without a login;',
    'set the key MS_HEARTBEAT_URL in the secret of the copy, then start the copy again');
  process.exit(1);
}

// reason: says why the copy is not healthy, or nothing
async function reason() {
  let state;
  try {
    const answer = await get(health);
    if (!answer.ok) return `health answers with status ${answer.status}`;
    state = await answer.json();
  } catch (e) {
    return `health does not answer (${code(e)})`;
  }
  if (!Array.isArray(state?.degraded)) return 'health holds no list of conditions';
  const names = state.degraded.map((c) => c?.name ?? 'an unknown condition').filter((name) => !QUIET.includes(name));
  if (names.length) return `health lists ${names.join(', ')}`;
  const age = state.backup?.ageSeconds;
  if (typeof age !== 'number') return 'health shows no age of a backup';
  if (age > MAX_BACKUP_AGE) return 'the newest backup is older than 26 hours';
}

async function beat() {
  const why = await reason();
  if (why) return log(`no call: ${why}`);
  try {
    const answer = await get(address);
    if (!answer.ok) log(`the call failed: the outside service answers with status ${answer.status}`);
    await answer.body?.cancel();
  } catch (e) {
    log(`the call failed: the outside service does not answer (${code(e)})`);
  }
}

for (;;) await Promise.all([beat(), sleep(Number(interval))]);
