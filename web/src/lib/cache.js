import { untrack } from 'svelte';
import { api } from './api.js';
import { session } from './session.svelte.js';

// Widgets on one page often want the same list: one request serves them all
// for a short while. The answers are one user's: another one signed in
// never gets them.
const store = new Map();
let owner;

export function cached(path, ttl = 20000) {
  const user = untrack(() => session.user?.id);
  if (user !== owner) {
    store.clear();
    owner = user;
  }
  const hit = store.get(path);
  if (hit && Date.now() - hit.at < ttl) return hit.p;
  const p = api.get(path);
  store.set(path, { at: Date.now(), p });
  p.catch(() => store.get(path)?.p === p && store.delete(path));
  return p;
}
