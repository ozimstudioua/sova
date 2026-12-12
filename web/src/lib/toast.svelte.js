export const toasts = $state([]);
let seq = 0;

export function toast(text, kind = 'ok', ms = 4000) {
  const id = ++seq;
  toasts.push({ id, text, kind });
  setTimeout(() => {
    const i = toasts.findIndex((t) => t.id === id);
    if (i >= 0) toasts.splice(i, 1);
  }, ms);
}
