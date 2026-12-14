// Matching for the quick search: plain functions, tested in web/test.

// The list is gone through at every key: the same few texts, many times over.
const seen = new Map();
export function norm(s) {
  if (!s) return '';
  let r = seen.get(s);
  if (r === undefined) {
    if (seen.size > 20000) seen.clear();
    seen.set(s, (r = s.toLowerCase().replace(/[’'ʼ`"«»“”]/g, '').replace(/ё/g, 'е')));
  }
  return r;
}

// The same keys on the other keyboard layout: "еудупкфь" is "telegram".
const EN = "qwertyuiop[]asdfghjkl;'zxcvbnm,.";
const UK = 'йцукенгшщзхїфівапролджєячсмитьбю';
const layout = {};
[...EN].forEach((c, i) => {
  layout[c] = UK[i];
  layout[UK[i]] = c;
});
Object.assign(layout, { ы: 's', э: "'", ъ: ']' });
export const otherLayout = (q) => [...q.toLowerCase()].map((c) => layout[c] ?? c).join('');

const wordsOf = (s) => s.split(/[^\p{L}\p{N}]+/u).filter(Boolean);

// One letter wrong, missing, extra or two swapped, at the start of word w.
function typo(q, w) {
  let i = 0;
  while (i < q.length && q[i] === w[i]) i++;
  if (i === 0 || i >= w.length) return false;
  const rest = (a, b) => w.slice(b).startsWith(q.slice(a));
  return rest(i + 1, i + 1) || rest(i + 1, i) || rest(i, i + 1) || (q[i] === w[i + 1] && q[i + 1] === w[i] && rest(i + 2, i + 2));
}

// How well one word of the query fits a text: 0 is not at all, 1 a word
// begins with it, less for the middle of a word or another ending
// ("порту" finds "порт", "сповіщень" finds "сповіщення").
function fit(q, text, loose) {
  const i = text.indexOf(q);
  if (i === 0 || (i > 0 && !/[\p{L}\p{N}]/u.test(text[i - 1]))) return 1;
  if (i > 0) {
    if (q.length >= 3 && (' ' + text).search(new RegExp('[^\\p{L}\\p{N}]' + q.replace(/[^\p{L}\p{N}]/gu, '\\$&'), 'u')) >= 0) return 1;
    return q.length >= 3 ? 0.5 : 0.2;
  }
  const ws = wordsOf(text);
  for (let cut = 1; cut <= 3 && q.length - cut >= Math.max(3, q.length * 0.6); cut++) {
    const stem = q.slice(0, -cut);
    // The word must not go on much further than the query: another ending, not another word.
    if (ws.some((w) => w.startsWith(stem) && w.length <= q.length + 2)) return 0.6 - cut * 0.1;
  }
  if (loose && q.length >= 5 && ws.some((w) => typo(q, w))) return 0.2;
  return 0;
}

// Every word has to be found somewhere; the name counts most.
// it: {label, sub, keys, kind, tab, owner}; owner is the site a setting is of.
export function score(it, words, loose) {
  const label = norm(it.label), sub = norm(it.sub), keys = norm(it.keys), kind = norm(it.kind), owner = norm(it.owner);
  let sc = 0, mine = !it.owner, what = !it.owner;
  for (const w of words) {
    const inOwner = owner && Math.max(fit(w, owner, false), fit(w, norm(it.ownerKeys), false));
    const best = Math.max(label.startsWith(w) ? 32 : 0, 28 * fit(w, label, loose), 20 * fit(w, keys, loose), 8 * fit(w, sub, false), 8 * fit(w, kind, false), 14 * (inOwner || 0));
    if (best <= 0) return -1;
    if (inOwner) mine = true;
    if (Math.max(fit(w, label, loose), fit(w, keys, loose)) > 0 && !inOwner) what = true;
    sc += best;
  }
  // A site's setting shows when the query names both: "shop пароль".
  if (!mine || !what) return -1;
  if (it.tab) sc -= words.length > 1 ? 0 : 20;
  if (label === words.join(' ')) sc += 20;
  return sc + (it.boost || 0);
}

function run(list, q, loose) {
  const words = norm(q).split(/\s+/).filter(Boolean);
  if (!words.length) return [];
  return list
    .map((it) => ({ it, sc: score(it, words, loose) }))
    .filter((x) => x.sc >= 0)
    .sort((a, b) => b.sc - a.sc)
    .map((x) => x.it);
}

// As typed, then as if the keyboard layout was wrong, then with a typo.
export function find(list, q, max = 30) {
  for (const [text, loose] of [[q, false], [otherLayout(q), false], [q, true], [otherLayout(q), true]]) {
    const r = run(list, text, loose);
    if (r.length) return r.slice(0, max);
  }
  return [];
}
