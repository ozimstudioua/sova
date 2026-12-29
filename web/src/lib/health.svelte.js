import { api } from './api.js';
import { t, whyDown } from './i18n.svelte.js';

// Shared server snapshot (/api/system), refreshed while someone is signed in.
export const system = $state({ data: null, error: null, at: 0 });

let timer = null;

export async function refreshSystem() {
  try {
    system.data = await api.get('/system');
    system.error = null;
    system.at = Date.now();
  } catch (e) {
    system.error = e;
  }
}

export function startSystemPolling() {
  if (timer) return;
  refreshSystem();
  timer = setInterval(() => {
    if (!document.hidden) refreshSystem();
  }, 10000);
}

export function stopSystemPolling() {
  clearInterval(timer);
  timer = null;
  system.data = null;
}

// ok | warning | critical | unknown
export function healthLevel(data, error) {
  if (error || !data) return 'unknown';
  const issues = data.issues || [];
  if (issues.some((i) => i.level === 'critical')) return 'critical';
  if (issues.length) return 'warning';
  return 'ok';
}

// What waits for somebody, by the page it waits on: the numbers in the menu.
// Each goes away once it is dealt with there.
export function waiting() {
  const d = system.data;
  const out = {};
  if (!d) return out;
  const add = (key, n, text, crit = false) => n > 0 && (out[key] = { n, text, crit });
  const count = (code) => (d.issues || []).filter((i) => i.code === code).length;
  const modules = d.module_updates || 0;
  const security = +(d.issues || []).find((i) => i.code === 'security_updates')?.value || 0;
  add('support', d.support, t('sup.unread', { n: d.support }));
  add('modules', modules, t('nav.wait.modules', { n: modules }));
  // The system's packages are one thing to do, however many they are.
  add(
    'update',
    (d.update ? 1 : 0) + modules + (security ? 1 : 0),
    [d.update && t('nav.wait.panel', { v: d.update }), modules && t('nav.wait.modules', { n: modules }), security && t('nav.wait.security', { n: security })].filter(Boolean).join(' · ')
  );
  add('watch', d.new_files, t('nav.wait.watch', { n: d.new_files }));
  add('sites', count('site_down'), t('nav.wait.sites', { n: count('site_down') }), true);
  add('services', count('service_failed'), t('nav.wait.services', { n: count('service_failed') }), true);
  return out;
}

// Where an issue is dealt with.
const issuePages = {
  service_failed: '/services',
  agent_down: '/services',
  security_updates: '/update',
  reboot_required: '/update',
  site_down: '/sites',
  certs_expiring: '/ssl',
  module_ends: '/modules',
  docker_down: '/docker',
  mail_paused: '/mail',
  mail_bounces: '/mail',
  mail_flood: '/mail',
  mail_relay: '/mail',
  module_off: '/modules',
};
export function issueText(i) {
  let value = i.value || '';
  if (i.code === 'site_down') value = whyDown(value);
  if (i.code === 'docker_down') value = t('docker.why.' + value);
  if (i.code === 'mail_paused') value ||= t('mail.paused_loop');
  if (i.code === 'module_ends') value = value.split('-').reverse().join('.');
  return t('issue.' + i.code, { target: i.target || '', value });
}
export function issueHref(i) {
  return issuePages[i.code] || '/';
}
