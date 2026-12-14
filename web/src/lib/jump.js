// After the quick search opened a page: find the setting on it by its text,
// scroll there and light it up. Pages load their data after they show, so it
// looks for a few seconds; a block this server does not have is just not found.
// A heading may begin with the number of its step.
const clean = (s) => s.replace(/\s+/g, ' ').trim().replace(/^\d+(?=\p{L})/u, '').toLowerCase();

function locate(texts) {
  const main = document.getElementById('content');
  if (!main) return null;
  for (const text of texts) {
    const want = clean(text.split('#{')[0]);
    if (!want) continue;
    for (const sel of ['h2, h3', 'legend, label, summary, button, a.btn, strong, b, dt, th', 'span, p']) {
      for (const el of main.querySelectorAll(sel)) {
        // The notices at the foot of a page name the same things.
        if (el.offsetParent && !el.closest('[data-aside]') && clean(el.textContent).startsWith(want)) return el;
      }
    }
  }
  return null;
}

let run = 0;
export function jump({ at, tab }) {
  const mine = ++run;
  const until = Date.now() + 6000;
  let pressed = !tab;
  let moved = false;
  const stop = () => (moved = true);
  const events = ['wheel', 'touchstart', 'keydown', 'pointerdown'];
  const done = () => events.forEach((e) => window.removeEventListener(e, stop));
  const step = () => {
    if (mine !== run || moved) return done();
    if (!pressed) {
      const b = [...document.querySelectorAll('#content [role="tab"]')].find((x) => clean(x.textContent) === clean(tab));
      if (b) {
        b.click();
        pressed = true;
        return done();
      }
    }
    // The setting itself is worth a wait; the block it is in is second best.
    const left = until - Date.now();
    const el = pressed && (locate(at.slice(0, 1)) || (left < 4800 && locate(at)));
    if (!el) {
      if (left > 0) setTimeout(step, 150);
      else done();
      return;
    }
    const box = /^H[23]$/.test(el.tagName) ? el.closest('section, fieldset, .panel') || el : el.closest('label, button, a, fieldset') || el;
    const go = (behavior) => {
      if (mine !== run || moved) return;
      box.style.scrollMarginTop = '5.5rem';
      box.scrollIntoView({ block: 'start', behavior });
    };
    go('auto');
    box.classList.add('found');
    setTimeout(() => box.classList.remove('found'), 2600);
    // Blocks above may still be growing.
    for (const ms of [300, 800, 1500]) setTimeout(() => go('auto'), ms);
    setTimeout(done, 1600);
  };
  setTimeout(() => {
    events.forEach((e) => window.addEventListener(e, stop, { passive: true }));
    step();
  }, 60);
}
