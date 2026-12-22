// How long the free space of a storage will last if copies go on growing as
// they did in the last month. null: too early to say, or they do not grow.
export function daysLeft(space) {
  const d = (space?.days || []).slice(-31);
  if (!space?.total || d.length < 2) return null;
  const span = d[d.length - 1].day - d[0].day;
  const grew = d[d.length - 1].used - d[0].used;
  if (span < 7 || grew <= 0) return null;
  const n = Math.floor(space.free / (grew / span));
  return n <= 180 ? n : null;
}

// The three parts of a storage in percent; other: what is not copies.
export function parts(space) {
  if (!space?.total) return null;
  const used = Math.min(space.used, space.total - space.free);
  const other = Math.max(0, space.total - space.free - used);
  const p = (n) => (n / space.total) * 100;
  return { used, other, usedPct: p(used), otherPct: p(other), freePct: p(space.free) };
}

export const level = (space) => (!space?.total ? '' : space.free / space.total < 0.05 ? 'crit' : space.free / space.total < 0.1 ? 'warn' : '');
