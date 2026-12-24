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
