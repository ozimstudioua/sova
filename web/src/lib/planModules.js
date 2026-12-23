import { t } from './i18n.svelte.js';

// The modules a plan gives, by the names shown to people.
export const planModules = (p) =>
  [
    ['wordpress', 'WordPress'],
    ['analytics', t('limit.mod_analytics')],
    ['speed', t('limit.mod_speed')],
    ['dbdoctor', 'DB Doctor'],
    ['siteaudit', 'Site Audit'],
    ['antispam', 'Antispam'],
    ['replay', t('limit.mod_replay')],
    ['diskanalyzer', t('limit.mod_disk')],
    ['cloudflare', 'Cloudflare'],
    ['ai', 'SOVA AI'],
  ]
    .filter(([k]) => p?.[k])
    .map(([, name]) => name);
