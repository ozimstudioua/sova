import { i18n, t } from './i18n.svelte.js';

const units = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];

export function bytes(n, digits = 1) {
  if (n == null || isNaN(n)) return '—';
  let i = 0;
  let v = Math.abs(n);
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i++;
  }
  const s = v >= 100 || i === 0 ? Math.round(v).toString() : v.toFixed(digits);
  return `${n < 0 ? '-' : ''}${s} ${t('unit.' + units[i])}`;
}

export function rate(n) {
  return bytes(n) + t('unit.per_s');
}

export function pct(n, digits = 0) {
  if (n == null || isNaN(n)) return '—';
  return n.toFixed(digits) + '%';
}

// Dates and numbers follow the panel's language, not the browser's.
export function locale() {
  return i18n.lang === 'uk' ? 'uk-UA' : 'en-GB';
}

export function dateTime(ts) {
  if (!ts) return '—';
  return new Date(ts * 1000).toLocaleString(locale(), { day: '2-digit', month: 'short', hour: '2-digit', minute: '2-digit' });
}

export function clock(ts) {
  return new Date(ts * 1000).toLocaleTimeString(locale(), { hour: '2-digit', minute: '2-digit' });
}

export function relative(ts) {
  if (!ts) return t('never');
  const diff = Date.now() / 1000 - ts;
  const rtf = new Intl.RelativeTimeFormat(locale(), { numeric: 'auto' });
  if (diff < 60) return rtf.format(-Math.round(diff), 'second');
  if (diff < 3600) return rtf.format(-Math.round(diff / 60), 'minute');
  if (diff < 86400) return rtf.format(-Math.round(diff / 3600), 'hour');
  return rtf.format(-Math.round(diff / 86400), 'day');
}

export function duration(sec) {
  if (!sec) return '—';
  const d = Math.floor(sec / 86400);
  const h = Math.floor((sec % 86400) / 3600);
  const m = Math.floor((sec % 3600) / 60);
  if (d > 0) return t('dur.dh', { d, h });
  if (h > 0) return t('dur.hm', { h, m });
  return t('dur.m', { m });
}

export function axisTime(ts, spanSec) {
  const d = new Date(ts * 1000);
  if (spanSec <= 2 * 86400) return d.toLocaleTimeString(locale(), { hour: '2-digit', minute: '2-digit' });
  return d.toLocaleDateString(locale(), { day: '2-digit', month: '2-digit' });
}

/** First and last name of a user, '' when not given. */
export const fullName = (u) => [u?.first_name, u?.last_name].filter(Boolean).join(' ');
