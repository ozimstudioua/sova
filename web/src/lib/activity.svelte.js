// What the panel is busy with, for the window on every page (Activity.svelte):
// the server's tasks and the requests this page itself still waits for.
export const activity = $state({ items: [], ahead: 0, requests: [] });

const wake = new Set();
export const onAct = (fn) => (wake.add(fn), () => wake.delete(fn));

let last = 0;
// begin marks a request that changes something; call what it returns at the end.
export function begin(label = '') {
  const id = ++last;
  activity.requests.push({ id, label, at: Date.now() });
  return () => {
    activity.requests = activity.requests.filter((r) => r.id !== id);
    for (const fn of wake) fn(); // it may have put a task in the queue
  };
}

// Requests that are not work of the server: signing in, and what modules do on
// their own pages (the assistant shows its answer being written itself).
export const counts = (method, path) => method !== 'GET' && !path.startsWith('/auth/') && !/^\/modules\/[^/]+\/app\//.test(path);

const pages = { backup: '/backups', cbackup: '/backups', module: '/modules', docker: '/docker', addon: '/addons', mail: '/mail', dns: '/dns', db: '/databases', dbimport: '/databases', php: '/php', f2b: '/firewall', migrate: '/migrate', os: '/update', ftp: '/ftp', sysuser: '/users', trash: '/trash' };
export function taskHref(item) {
  if (item.kind === 'webp') return '/speed';
  if (item.kind === 'site.delete' || item.kind === 'staging.delete') return '/sites';
  const page = pages[item.kind.split('.')[0]];
  if (page) return page;
  return item.site_id ? `/sites/${item.site_id}?tab=history` : '/';
}
