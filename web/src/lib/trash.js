import { api } from './api.js';
import { t } from './i18n.svelte.js';

// How long deleted things stay in the trash, in words; "" when they do not.
export function keepText(hours) {
  if (!hours) return '';
  return hours % 24 || hours < 48 ? t('trash.n_hours', { n: hours }) : t('trash.n_days', { n: hours / 24 });
}

// What to say before deleting: can it be undone, and for how long.
export async function trashHint() {
  try {
    const { hours } = await api.get('/trash');
    return hours ? t('trash.hint', { time: keepText(hours) }) : t('trash.hint_off');
  } catch {
    return '';
  }
}

// What to say after it: res is the answer of the DELETE.
export const goneText = (res, name) => t(res?.purge_at ? 'trash.moved' : 'trash.deleting', { n: name });
