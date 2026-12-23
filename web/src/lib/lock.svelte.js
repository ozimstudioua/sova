// The screen lock of phones and tablets: a page that comes back after the
// screen was off or another app was open waits for a slide, so a touch by
// accident presses nothing. It guards against accidents, not against people.
const KEY = 'sova.lock';
const HIDDEN = 'sova.hidden';
const GRACE = 5000; // a shorter look away does not lock

export const touch = window.matchMedia('(pointer: coarse)').matches;
export const lock = $state({ enabled: localStorage.getItem(KEY) !== 'off', on: false });

export function setLock(enabled) {
  lock.enabled = enabled;
  localStorage.setItem(KEY, enabled ? 'on' : 'off');
}

function away() {
  const since = Number(sessionStorage.getItem(HIDDEN));
  sessionStorage.removeItem(HIDDEN);
  return since > 0 && Date.now() - since >= GRACE;
}

if (touch) {
  // The browser may have dropped the page meanwhile and be loading it anew.
  if (!document.hidden) lock.on = lock.enabled && away();
  document.addEventListener('visibilitychange', () => {
    if (document.hidden) {
      // Locked while still leaving: the first frame on return is covered.
      if (lock.on || !lock.enabled) return;
      sessionStorage.setItem(HIDDEN, String(Date.now()));
      lock.on = true;
    } else if (sessionStorage.getItem(HIDDEN)) {
      lock.on = lock.enabled && away();
    }
  });
  // Reloaded or closed while locked: it must not open unlocked.
  window.addEventListener('pagehide', () => {
    if (lock.on && !sessionStorage.getItem(HIDDEN)) sessionStorage.setItem(HIDDEN, '1');
  });
}
