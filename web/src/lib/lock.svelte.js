// The screen lock of phones and tablets: a page that comes back after the
// screen was off or another app was open waits for a slide, so a touch by
// accident presses nothing. It guards against accidents, not against people.
const KEY = 'sova.lock';
// Locked, until the slide. Kept outside the page: a phone's browser often
// drops a page out of sight and loads it anew (Firefox nearly each time). For
// the tab and for the browser both, as a dropped tab may lose its own storage.
const LOCKED = 'sova.locked';

export const touch = window.matchMedia('(pointer: coarse)').matches;
export const lock = $state({ enabled: localStorage.getItem(KEY) !== 'off', on: false });

export function unlock() {
  lock.on = false;
  sessionStorage.removeItem(LOCKED);
  localStorage.removeItem(LOCKED);
}

export function setLock(enabled) {
  lock.enabled = enabled;
  localStorage.setItem(KEY, enabled ? 'on' : 'off');
  if (!enabled) unlock();
}

if (touch) {
  lock.on = lock.enabled && !!(sessionStorage.getItem(LOCKED) || localStorage.getItem(LOCKED));
  // A page being reloaded or left by its user gets pagehide first and hides
  // after it: that is no reason to lock.
  let leaving = false;
  window.addEventListener('pagehide', () => (leaving = true));
  window.addEventListener('pageshow', () => (leaving = false));
  document.addEventListener('visibilitychange', () => {
    // Locked at once, while still leaving: the first frame on return is
    // covered. A page cannot tell the screen going off from another app.
    if (!document.hidden || leaving || !lock.enabled) return;
    lock.on = true;
    sessionStorage.setItem(LOCKED, '1');
    localStorage.setItem(LOCKED, '1');
  });
}
