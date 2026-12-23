export const siteModules = [
  { name: 'cloudflare', title: 'SOVA Cloudflare' },
  { name: 'analytics', title: 'SOVA Analytics' },
  { name: 'speed', title: 'SOVA Speed' },
  { name: 'dbdoctor', title: 'SOVA DB Doctor' },
  { name: 'siteaudit', title: 'SOVA Site Audit' },
  { name: 'antispam', title: 'SOVA Antispam' },
  { name: 'replay', title: 'SOVA Replay' },
  { name: 'diskanalyzer', title: 'SOVA Disk Analyzer' },
  { name: 'wordpress', title: 'SOVA WordPress Pro' },
];

// The server owner's own module, put in by root from the console.
export const isLocal = (name) => name.startsWith('x-');

// The initial releases open a dialog from Sites. Keep it until upgraded.
export function modulePage(m) {
  if (m.name === 'dbdoctor' || m.name === 'siteaudit' || m.name === 'shield' || m.name === 'antispam') return true;
  if (m.name === 'cluster' || m.name === 'billingpro' || isLocal(m.name)) return true;
  if (m.name === 'cloudflare' || m.name === 'docker' || m.name === 'diskanalyzer' || m.name === 'replay') return true;
  return ['analytics', 'speed'].includes(m.name) && !!m.version && m.version !== '0.1.0';
}
