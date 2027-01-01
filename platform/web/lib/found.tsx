import { headers } from 'next/headers';

// Server side only. A detail page asks the control plane whether its id exists before it
// renders the client view. An unknown id then renders an inline not-found state, and the
// browser never makes a request that answers 404 and logs a console error.
const API = process.env.MS_API_URL ?? 'http://127.0.0.1:8080';

export async function found(path: string): Promise<boolean> {
  try {
    // with the session of the browser, because without one a login answers 401 for every id
    const cookie = (await headers()).get('cookie') ?? '';
    const res = await fetch(`${API}/api/v1${path}`, { cache: 'no-store', headers: { cookie } });
    return res.status !== 404 && res.status !== 400;
  } catch {
    return true; // control plane unreachable: the client view shows the error
  }
}
