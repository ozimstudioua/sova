export const siteModules = [
  { name: 'analytics', title: 'SOVA Analytics' },
  { name: 'speed', title: 'SOVA Speed' },
  { name: 'wordpress', title: 'SOVA WordPress Pro' },
];

// The initial releases open a dialog from Sites. Keep it until upgraded.
export function modulePage(m) {
  return ['analytics', 'speed'].includes(m.name) && !!m.version && m.version !== '0.1.0';
}
