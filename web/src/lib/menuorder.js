// The order of the menu's blocks and favourites, apart from the screen.

// arrange puts the known keys in the user's order. A key the user never saw (a
// new block) stands after the one it follows by default, or first.
export function arrange(keys, order) {
  const out = order.filter((k) => keys.includes(k));
  keys.forEach((k, i) => {
    if (out.includes(k)) return;
    const before = keys.slice(0, i).reverse().find((x) => out.includes(x));
    out.splice(before === undefined ? 0 : out.indexOf(before) + 1, 0, k);
  });
  return out;
}

// moved takes key out of the list and puts it before or after another one.
export function moved(list, key, target, after) {
  if (key === target || !list.includes(key) || !list.includes(target)) return list;
  const out = list.filter((k) => k !== key);
  out.splice(out.indexOf(target) + (after ? 1 : 0), 0, key);
  return out;
}

export const same = (a, b) => a.length === b.length && a.every((x, i) => x === b[i]);
