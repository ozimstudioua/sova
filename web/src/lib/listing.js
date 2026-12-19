// Search, sorting and their memory for the lists of the panel.

// matches: whether every word of q is in one of the fields.
export function matches(q, ...fields) {
  const words = q.trim().toLowerCase().split(/\s+/).filter(Boolean);
  if (!words.length) return true;
  const text = fields
    .flat()
    .filter((v) => v !== null && v !== undefined)
    .join(' ')
    .toLowerCase();
  return words.every((w) => text.includes(w));
}

const collator = new Intl.Collator(undefined, { numeric: true, sensitivity: 'base' });

// compare by what get gives: numbers as numbers, the rest as text; the
// empty last whichever the direction.
export function comparer(get, dir) {
  return (a, b) => {
    const x = get(a);
    const y = get(b);
    const ex = x === '' || x === null || x === undefined;
    const ey = y === '' || y === null || y === undefined;
    if (ex || ey) return ex === ey ? 0 : ex ? 1 : -1;
    const c = typeof x === 'number' && typeof y === 'number' ? x - y : collator.compare(String(x), String(y));
    return c * dir;
  };
}

// remembered: a value kept in the browser between visits.
export function remembered(name, fallback) {
  try {
    const v = JSON.parse(localStorage.getItem('sova.' + name));
    return v ?? fallback;
  } catch {
    return fallback;
  }
}
export function remember(name, value) {
  try {
    localStorage.setItem('sova.' + name, JSON.stringify(value));
  } catch {
    /* private mode: nothing is kept */
  }
}

// userTree lays users out as the panel holds them: administrators first;
// under the server its users and resellers, under each reseller its
// clients. cmp orders users of one level; keep says which match a search,
// and a match keeps its reseller in view (context: shown, not matched).
// A client whose reseller is gone stands among the server's users.
export function userTree(list, cmp, keep = () => true) {
  const ids = new Set(list.map((u) => u.id));
  const parent = (u) => (u.role !== 'admin' && u.reseller_of && ids.has(u.reseller_of) ? u.reseller_of : 0);
  const kids = new Map();
  for (const u of list) {
    const p = parent(u);
    if (!kids.has(p)) kids.set(p, []);
    kids.get(p).push(u);
  }
  const out = [];
  const admins = (kids.get(0) || []).filter((u) => u.role === 'admin').sort(cmp);
  const top = (kids.get(0) || []).filter((u) => u.role !== 'admin').sort(cmp);
  for (const u of admins) if (keep(u)) out.push({ u, depth: 0, context: false });
  const depth = admins.length ? 1 : 0;
  for (const u of top) {
    const under = (kids.get(u.id) || []).sort(cmp).filter(keep);
    const self = keep(u);
    if (!self && !under.length) continue;
    out.push({ u, depth, context: !self, clients: (kids.get(u.id) || []).length });
    for (const c of under) out.push({ u: c, depth: depth + 1, context: false });
  }
  return out;
}

// ownerGroups splits sites by owner account, owners by name.
export function ownerGroups(sites) {
  const map = new Map();
  for (const s of sites) {
    if (!map.has(s.owner)) map.set(s.owner, []);
    map.get(s.owner).push(s);
  }
  return [...map.entries()].sort((a, b) => collator.compare(a[0], b[0])).map(([owner, list]) => ({ owner, sites: list }));
}
