// The side menu as the user arranged it, kept with the account so it is the
// same on every device. Hiding a page only takes it out of the menu.
import { api } from './api.js';
import { toast } from './toast.svelte.js';
import { t, errorText } from './i18n.svelte.js';
import { menu, menuItems, visible } from './nav.js';
import { arrange, moved, same } from './menuorder.js';

export const prefs = $state({ order: [], hidden: [], fav: [], editing: false });

let loaded = false;
let saved = { order: [], hidden: [], fav: [] };
const now = () => ({ order: [...prefs.order], hidden: [...prefs.hidden], fav: [...prefs.fav] });

// From the session, once: later answers may be older than what was changed here.
export function applyMenu(m) {
  if (loaded) return;
  loaded = true;
  saved = { order: m?.order || [], hidden: m?.hidden || [], fav: m?.fav || [] };
  Object.assign(prefs, { order: [...saved.order], hidden: [...saved.hidden], fav: [...saved.fav] });
}

// One request at a time, always with the latest state.
let busy = false;
let again = false;
async function save() {
  loaded = true;
  if (busy) {
    again = true;
    return;
  }
  busy = true;
  do {
    again = false;
    const body = now();
    try {
      await api.put('/profile/menu', body);
      saved = body;
    } catch (e) {
      if (again) continue;
      Object.assign(prefs, { order: [...saved.order], hidden: [...saved.hidden], fav: [...saved.fav] });
      toast(errorText(e), 'error');
    }
  } while (again);
  busy = false;
}

const blockKeys = () => ['fav', ...menu().map((g) => g.key).filter((k) => k !== 'account')];

// What the menu shows: blocks in the user's order with the pages they may open.
export function blocks(user) {
  const all = menu();
  const items = menuItems().filter((i) => visible(i, user));
  return arrange(blockKeys(), prefs.order).map((key) => ({
    key,
    items: key === 'fav' ? prefs.fav.map((k) => items.find((i) => i.key === k)).filter(Boolean) : all.find((g) => g.key === key).items.filter((i) => visible(i, user) && !i.hidden),
  }));
}

export const isHidden = (key) => prefs.hidden.includes(key);
export const isFav = (key) => prefs.fav.includes(key);

export function setShown(keys, on) {
  prefs.hidden = on ? prefs.hidden.filter((k) => !keys.includes(k)) : [...new Set([...prefs.hidden, ...keys])];
  save();
}

export function toggleFav(key) {
  prefs.fav = isFav(key) ? prefs.fav.filter((k) => k !== key) : [...prefs.fav, key];
  save();
}

export function moveBlock(key, target, after) {
  const was = arrange(blockKeys(), prefs.order);
  const next = moved(was, key, target, after);
  if (same(was, next)) return;
  prefs.order = next;
  save();
}

export function moveFav(key, target, after) {
  const next = moved(prefs.fav, key, target, after);
  if (same(prefs.fav, next)) return;
  prefs.fav = next;
  save();
}

export const changed = () => prefs.order.length + prefs.hidden.length + prefs.fav.length > 0;

export function resetMenu() {
  Object.assign(prefs, { order: [], hidden: [], fav: [] });
  save();
}
