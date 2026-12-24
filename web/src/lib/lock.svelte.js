// The screen lock of phones and tablets: a page that comes back after the
// screen was off or another app was open waits for a slide, so a touch by
// accident presses nothing. It guards against accidents, not against people.
const KEY = 'sova.lock';
// When this tab was left unlocked, by a reload or a link. A page that opens
// without a fresh mark is locked: nothing has to be saved for that, so it holds
// however the browser was closed or killed. A mark "locked" was lost at times.
const LEFT = 'sova.left';
const RELOAD = 5000;

export const touch = window.matchMedia('(pointer: coarse)').matches;
export const lock = $state({ enabled: localStorage.getItem(KEY) !== 'off', on: false });

export function unlock() {
  lock.on = false;
}

export function setLock(enabled) {
  lock.enabled = enabled;
  localStorage.setItem(KEY, enabled ? 'on' : 'off');
  if (!enabled) unlock();
}

// Whether the page showing since `at` continues the one just left. Once only.
function continues(at) {
  const left = Number(sessionStorage.getItem(LEFT));
  sessionStorage.removeItem(LEFT);
  return left > 0 && at - left < RELOAD;
}

if (touch) {
  localStorage.removeItem('sova.locked'); // of 0.3.119 to 0.3.121
  // From the start of loading, so that a slow network does not count.
  lock.on = lock.enabled && !continues(Date.now() - performance.now());
  // A page being reloaded or left by its user gets pagehide first and hides
  // after it: that is no reason to lock.
  let leaving = false;
  window.addEventListener('pagehide', () => {
    leaving = true;
    if (!lock.on) sessionStorage.setItem(LEFT, String(Date.now()));
  });
  window.addEventListener('pageshow', (e) => {
    leaving = false;
    // "Back" to a page the browser kept whole.
    if (e.persisted && lock.enabled && !continues(Date.now())) lock.on = true;
  });
  document.addEventListener('visibilitychange', () => {
    // Locked at once, while still leaving: the first frame on return is
    // covered. A page cannot tell the screen going off from another app.
    if (document.hidden && !leaving && lock.enabled) lock.on = true;
  });
}
