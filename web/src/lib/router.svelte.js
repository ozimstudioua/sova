export const route = $state({ path: location.pathname, search: location.search });

window.addEventListener('popstate', () => {
  route.path = location.pathname;
  route.search = location.search;
});

export function navigate(path, replace = false) {
  const u = new URL(path, location.origin);
  if (u.pathname === route.path && u.search === route.search) return;
  if (replace) history.replaceState({}, '', path);
  else history.pushState({}, '', path);
  const samePage = u.pathname === route.path;
  route.path = u.pathname;
  route.search = u.search;
  if (!samePage) window.scrollTo(0, 0);
}

// Use on <a href> so links still work with middle-click and keyboard.
export function link(node) {
  const onclick = (e) => {
    if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    const href = node.getAttribute('href');
    if (!href || !href.startsWith('/')) return;
    e.preventDefault();
    navigate(href);
  };
  node.addEventListener('click', onclick);
  return { destroy: () => node.removeEventListener('click', onclick) };
}
