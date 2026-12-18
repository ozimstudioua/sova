<script>
  import { Ellipsis, LogOut, X, Sun, Moon, Monitor, VenetianMask, Search, Rocket, ArrowLeft } from '@lucide/svelte';
  import Dialog from './Dialog.svelte';
  import { setup, loadSetup, saveSetup, setupOpen, setupDone, backInTour } from '../lib/setup.svelte.js';
  import Palette, { palette } from './Palette.svelte';
  import BrandMark from './BrandMark.svelte';
  import ToTop from './ToTop.svelte';
  import Activity from './Activity.svelte';
  import { brand } from '../lib/brand.svelte.js';
  import OwlEyes from './OwlEyes.svelte';
  import { menu, allItems, itemName, itemHint, visible } from '../lib/nav.js';
  import { route, link, navigate } from '../lib/router.svelte.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import { session, forgetTour } from '../lib/session.svelte.js';
  import { theme, setTheme } from '../lib/theme.svelte.js';
  import { fullName } from '../lib/format.js';
  import { goal } from '../lib/searchIndex.js';
  import { jump } from '../lib/jump.js';
  import { api } from '../lib/api.js';

  let { title, children } = $props();
  let moreOpen = $state(false);

  const user = $derived(session.user);
  const isActive = (path) => (path === '/' ? route.path === '/' : route.path === path || route.path.startsWith(path + '/'));

  // Phone bottom bar: the four most used places plus "More".
  const tabs = $derived(
    ['/', '/sites', user?.role === 'admin' ? '/services' : '/activity', '/profile']
      .map((p) => allItems.find((i) => i.path === p))
      .filter((i) => i && visible(i, user))
  );

  async function backToMe() {
    try {
      const r = await api.post('/auth/impersonate/end');
      location.href = r.signed_out ? '/' : '/users';
    } catch (e) {
      if (e.status === 401) location.href = '/';
      else toast(errorText(e), 'error', 9000);
    }
  }

  async function logout() {
    try {
      await api.post('/auth/logout');
    } catch (e) {
      // Still signed in: saying otherwise would leave the session open.
      toast(errorText(e), 'error', 9000);
      return;
    }
    forgetTour();
    location.href = '/'; // a fresh page: nothing of this user stays in it
  }

  const themeIcons = { auto: Monitor, light: Sun, dark: Moon };
  const nextTheme = { auto: 'light', light: 'dark', dark: 'auto' };
  const ThemeIcon = $derived(themeIcons[theme.mode]);

  $effect(() => {
    route.path;
    route.search;
    moreOpen = false;
  });

  // A link to one setting: /firewall?go=ssh.title opens the page there.
  $effect(() => {
    const query = new URLSearchParams(route.search);
    const key = query.get('go');
    if (!key) return;
    const to = goal(t, key);
    query.delete('go');
    const rest = query.toString();
    navigate(route.path + (rest ? '?' + rest : ''), true);
    if (to) jump(to);
  });

  // ---- the first-run tour
  // Everyone has a tour of their own; not while an administrator acts as someone.
  const isAdmin = $derived(!!user && !user.impersonator && !user.guest);
  let invite = $state(false);
  let asked = false;
  $effect(() => {
    if (!isAdmin || asked) return;
    asked = true;
    loadSetup().then((d) => {
      // Offered once a session until it is done, put off or hidden for good.
      if (setupOpen(d) && !d.hidden && !sessionStorage.getItem('sova-setup-later') && route.path !== '/setup') invite = true;
    });
  });
  // Back on the tour's page: it reloads what changed meanwhile.
  $effect(() => {
    if (isAdmin && route.path === '/setup') backInTour();
  });
  const tourButton = $derived(isAdmin && setupOpen(setup.data) && !setup.data.hidden);
  const tourProgress = $derived(setup.data ? t('setup.progress', { n: setupDone(setup.data), all: setup.data.steps.length }) : '');
  function startTour() {
    invite = false;
    navigate('/setup');
  }
  function later() {
    invite = false;
    sessionStorage.setItem('sova-setup-later', '1');
  }
  async function never() {
    invite = false;
    try {
      await saveSetup({ hidden: true });
    } catch {}
  }

  async function copyIP(ip) {
    try {
      await navigator.clipboard.writeText(ip);
      toast(t('server.ip_copied', { ip }));
    } catch {
      /* the address is on screen */
    }
  }
</script>

{#snippet navList()}
  {#each menu() as g}
    {@const items = g.items.filter((i) => visible(i, user) && !i.hidden)}
    {#if items.length && g.key !== 'account'}
      <div class="group">
        <div class="group-title">{t('nav.group.' + (g.key === 'clients' && user?.role === 'user' ? 'personal' : g.key))}</div>
        {#each items as item}
          <a href={item.path} use:link class="item" class:soon={item.stage} aria-current={isActive(item.path) ? 'page' : undefined} title={itemHint(item)}>
            <item.icon size={18} strokeWidth={1.75} aria-hidden="true" />
            <span>{itemName(item)}</span>
            {#if item.stage}<span class="badge">{t('nav.soon')}</span>{/if}
          </a>
        {/each}
      </div>
    {/if}
  {/each}
{/snippet}

<div class="shell">
  <aside class="sidebar" aria-label={t('nav.main')}>
    <a href="/" use:link class="brand">
      <BrandMark size={30} />
      <span class="wordmark" class:long={brand.name.length > 12}>{brand.name}</span>
    </a>
    {#if tourButton}
      <a href="/setup" use:link class="tour-btn" aria-current={route.path === '/setup' ? 'page' : undefined}>
        <Rocket size={17} aria-hidden="true" />
        <span>{user?.role === 'admin' ? t('setup.button') : t('setup.button_user')}</span>
        <span class="tour-n">{setupDone(setup.data)}/{setup.data.steps.length}</span>
      </a>
    {/if}
    <nav>{@render navList()}</nav>
    <div class="side-foot">
      <a class="profile" href="/profile" use:link aria-current={isActive('/profile') ? 'page' : undefined}>
        <span class="avatar">{(fullName(user) || user?.login || '').slice(0,1).toUpperCase()}</span>
        <span class="who">
          <strong title={user?.login}>{fullName(user) || user?.login}</strong>
          <span class="muted small">{t('nav.profile')}</span>
        </span>
      </a>
      <button class="btn ghost icon" onclick={logout} aria-label={t('logout')} title={t('logout')}>
        <LogOut size={18} aria-hidden="true" />
      </button>
    </div>
  </aside>

  <div class="main">
    {#if user?.impersonator}
      <div class="as-user" role="status">
        <VenetianMask size={18} aria-hidden="true" />
        <span>{t('impersonating', { user: user.login, admin: user.impersonator })}</span>
        <button class="btn sm" onclick={backToMe}>{t('impersonate_end')}</button>
      </div>
    {/if}
    {#if isAdmin && setup.returnTo && route.path !== '/setup'}
      <div class="tour-back" role="status">
        <Rocket size={17} aria-hidden="true" />
        <span>{t('setup.return_bar', { s: t('setup.s.' + setup.returnTo) })}</span>
        <a class="btn sm primary" href="/setup" use:link><ArrowLeft size={15} aria-hidden="true" />{t('setup.return')}</a>
        <button class="btn ghost icon sm" onclick={backInTour} aria-label={t('close')}><X size={15} aria-hidden="true" /></button>
      </div>
    {/if}
    <header class="topbar">
      <a href="/" use:link class="brand mobile-only" aria-label={brand.name}>
        <BrandMark size={28} />
      </a>
      <h1>{title}</h1>
      <div class="top-actions">
        {#if tourButton}
          <a href="/setup" use:link class="btn ghost icon tour-mini mobile-only" aria-label="{t('setup.button')} {tourProgress}" title={tourProgress}>
            <Rocket size={18} aria-hidden="true" />
          </a>
        {/if}
        <button class="btn ghost search-btn" onclick={() => (palette.open = true)} aria-label={t('palette.title')} title="{t('palette.title')} (Ctrl+K)">
          <Search size={18} aria-hidden="true" /><span class="search-label">{t('palette.short')}</span><kbd class="search-kbd">Ctrl K</kbd>
        </button>
        <button
          class="btn ghost icon"
          onclick={() => setTheme(nextTheme[theme.mode])}
          aria-label="{t('theme.label')}: {t('theme.' + theme.mode)}"
          title="{t('theme.label')}: {t('theme.' + theme.mode)}"
        >
          <ThemeIcon size={18} aria-hidden="true" />
        </button>
        <OwlEyes />
      </div>
    </header>

    <main id="content">{@render children()}</main>
    <Palette />
    <footer class="version muted small">
      {brand.name} {session.version}
      {#if !brand.clean && (brand.name !== 'SOVA' || brand.logo)}· <a href={session.repo} target="_blank" rel="noopener noreferrer">{t('brand.powered')}</a>{/if}
      {#if session.update}· <a href="/update" use:link>{t('upd.badge', { v: session.update })}</a>{/if}
      {#each [session.ip, session.ip6].filter(Boolean) as ip, i}
        · <button class="ip" onclick={() => copyIP(ip)} title={t('copy')}>{i ? '' : t('server.ip') + ' '}<span class="mono">{ip}</span></button>
      {/each}
    </footer>
  </div>

  <ToTop />
  <Activity />

  <nav class="bottom-nav" aria-label={t('nav.main')}>
    {#each tabs as item}
      <a href={item.path} use:link aria-current={isActive(item.path) ? 'page' : undefined}>
        <item.icon size={22} strokeWidth={1.75} aria-hidden="true" />
        <span>{t('nav.' + item.key + '.short') === 'nav.' + item.key + '.short' ? t('nav.' + item.key) : t('nav.' + item.key + '.short')}</span>
      </a>
    {/each}
    <button onclick={() => (moreOpen = true)} aria-expanded={moreOpen}>
      <Ellipsis size={22} strokeWidth={1.75} aria-hidden="true" />
      <span>{t('nav.more')}</span>
    </button>
  </nav>

  {#if moreOpen}
    <div class="sheet-backdrop" onclick={() => (moreOpen = false)} aria-hidden="true"></div>
    <div class="sheet" role="dialog" aria-modal="true" aria-label={t('nav.main')}>
      <div class="sheet-head">
        <div class="who">
          <strong title={user?.login}>{fullName(user) || user?.login}</strong>
          <span class="muted small">{t('users.role.' + user?.role)}</span>
        </div>
        <button class="btn ghost icon" onclick={() => (moreOpen = false)} aria-label={t('close')}>
          <X size={20} aria-hidden="true" />
        </button>
      </div>
      <nav>{@render navList()}</nav>
      <button class="btn danger logout" onclick={logout}>
        <LogOut size={18} aria-hidden="true" />
        {t('logout')}
      </button>
    </div>
  {/if}
</div>

<Dialog open={invite} onclose={later} title={user?.role === 'admin' ? t('setup.invite_title') : t('setup.invite_title_user')}>
  <p>{user?.role === 'admin' ? t('setup.invite_text') : t('setup.invite_text_user')}</p>
  {#snippet actions()}
    <button class="btn ghost" onclick={never}>{t('setup.never')}</button>
    <button class="btn" onclick={later}>{t('setup.later')}</button>
    <button class="btn primary" onclick={startTour}><Rocket size={16} aria-hidden="true" />{t('setup.start')}</button>
  {/snippet}
</Dialog>

<style>
  .shell {
    min-height: 100dvh;
    max-width: var(--shell);
    margin: 0 auto;
    display: grid;
    grid-template-columns: var(--sidebar) minmax(0, 1fr);
    /* the sidebar column keeps its surface however long the page gets */
    background: linear-gradient(to right, var(--surface) calc(var(--sidebar) - 1px), var(--line) 0 var(--sidebar), transparent 0);
  }

  /* wider than the panel: a line on each side frames it */
  @media (min-width: 1600px) {
    .shell {
      outline: 1px solid var(--line);
    }
  }

  /* ---------- sidebar ---------- */
  .sidebar {
    position: sticky;
    top: 0;
    height: 100dvh;
    display: flex;
    flex-direction: column;
    border-right: 1px solid var(--line);
    background: var(--surface);
  }
  @media (max-width: 960px) {
    .shell {
      background: none;
    }
  }
  .brand {
    display: flex;
    align-items: center;
    gap: 0.6rem;
    color: var(--ink);
    text-decoration: none;
  }
  .sidebar .brand {
    padding: 1.1rem 1.25rem 1rem;
  }
  .wordmark {
    font-family: var(--font-display);
    font-weight: 700;
    font-size: 1.3rem;
    letter-spacing: 0.06em;
  }
  .wordmark.long {
    font-size: 1rem;
    line-height: 1.25;
    letter-spacing: 0.02em;
  }
  nav {
    flex: 1;
    overflow-y: auto;
    padding: 0.25rem 0.75rem .4rem;
  }
  .group + .group {
    margin-top: .55rem;
    padding-top: .5rem;
    border-top: 1px solid var(--line);
  }
  .profile {display:flex; align-items:center; gap:.65rem; min-width:0; text-decoration:none; color:var(--ink)}
  .profile:hover, .profile[aria-current] {color:var(--brand)}
  .avatar {display:grid;place-items:center;flex:none;width:34px;height:34px;border-radius:50%;background:var(--brand-soft);color:var(--brand);font-weight:700}
  .profile .who {min-width:0}
  .profile .small {font-size:.74rem}
  .group-title {
    padding: 0 0.6rem 0.3rem;
    font-size: 0.75rem;
    font-weight: 500;
    color: var(--ink-3);
  }
  .item {
    display: flex;
    align-items: center;
    gap: 0.7rem;
    min-height: 34px;
    font-size:.89rem;
    padding: 0 0.6rem;
    border-radius: var(--r-md);
    color: var(--ink-2);
    text-decoration: none;
    font-weight: 500;
    position: relative;
  }
  .item:hover {
    background: var(--surface-2);
    color: var(--ink);
  }
  .item[aria-current='page'] {
    background: var(--brand-soft);
    color: var(--brand);
  }
  .item[aria-current='page']::before {
    content: '';
    position: absolute;
    left: -0.75rem;
    top: 8px;
    bottom: 8px;
    width: 3px;
    border-radius: 0 3px 3px 0;
    background: var(--amber);
  }
  @media (min-width:961px) and (max-height:1090px) {
    .item {min-height:28px;font-size:.85rem}
    .group + .group {margin-top:.24rem;padding-top:.24rem}
    .group-title {padding-bottom:.1rem}
    .sidebar .brand {padding-block:.75rem}
  }
  .sheet .item {min-height:44px}
  .item.soon {
    color: var(--ink-3);
  }
  .badge {
    margin-left: auto;
    font-size: 0.6875rem;
    padding: 0 0.4rem;
    border-radius: 999px;
    border: 1px solid var(--line);
    color: var(--ink-3);
  }
  .side-foot {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: 0.75rem 0.75rem 0.75rem 1.25rem;
    border-top: 1px solid var(--line);
  }
  .who {
    display: grid;
    line-height: 1.3;
  }

  /* ---------- top bar ---------- */
  .main {
    min-width: 0;
    display: flex;
    flex-direction: column;
  }
  .as-user {
    display: flex;
    align-items: center;
    gap: 0.6rem;
    flex-wrap: wrap;
    padding: 0.55rem clamp(1rem, 3vw, 2rem);
    background: var(--warn-soft);
    color: var(--warn-text);
    border-bottom: 1px solid var(--warn);
    font-size: 0.9rem;
    font-weight: 500;
  }
  .as-user span {
    flex: 1;
    min-width: 12rem;
  }
  .tour-btn {
    display: flex;
    align-items: center;
    gap: 0.55rem;
    margin: 0 0.6rem 0.6rem;
    padding: 0.55rem 0.7rem;
    border-radius: 10px;
    text-decoration: none;
    color: var(--ink);
    font-weight: 600;
    background: color-mix(in srgb, var(--brand) 14%, transparent);
    border: 1px solid color-mix(in srgb, var(--brand) 45%, transparent);
    animation: tour-glow 2.4s ease-in-out infinite;
  }
  .tour-btn[aria-current='page'] {
    animation: none;
  }
  .tour-n {
    margin-left: auto;
    font-size: 0.8rem;
    font-variant-numeric: tabular-nums;
    color: var(--muted);
  }
  .tour-mini {
    color: var(--brand);
  }
  @keyframes tour-glow {
    0%,
    100% {
      box-shadow: 0 0 0 0 color-mix(in srgb, var(--brand) 0%, transparent);
    }
    50% {
      box-shadow: 0 0 0 4px color-mix(in srgb, var(--brand) 22%, transparent);
    }
  }
  @media (prefers-reduced-motion: reduce) {
    .tour-btn {
      animation: none;
    }
  }
  .tour-back {
    display: flex;
    align-items: center;
    gap: 0.6rem;
    flex-wrap: wrap;
    padding: 0.5rem 1rem;
    background: color-mix(in srgb, var(--brand) 10%, var(--surface));
    border-bottom: 1px solid var(--line);
  }
  .tour-back span {
    flex: 1;
    min-width: 10rem;
  }
  .topbar {
    position: sticky;
    top: 0;
    z-index: 20;
    display: flex;
    align-items: center;
    gap: 0.75rem;
    min-height: 60px;
    padding: 0.5rem clamp(1rem, 3vw, 2rem);
    background: color-mix(in srgb, var(--bg) 88%, transparent);
    backdrop-filter: blur(10px);
    border-bottom: 1px solid var(--line);
  }
  .topbar h1 {
    flex: 1;
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .top-actions {
    display: flex;
    align-items: center;
    gap: 0.4rem;
  }
  main {
    flex: 1;
  }
  .version .ip {
    border: 0;
    background: none;
    padding: 0;
    color: inherit;
    font: inherit;
    cursor: pointer;
    overflow-wrap: anywhere;
    text-align: left;
  }
  .version {
    padding: 0 clamp(1rem, 3vw, 2rem) 1.25rem;
  }
  .mobile-only,
  .bottom-nav {
    display: none;
  }

  /* ---------- phones and small tablets ---------- */
  @media (max-width: 960px) {
    .shell {
      grid-template-columns: minmax(0, 1fr);
    }
    .sidebar {
      display: none;
    }
    .mobile-only {
      display: flex;
    }
    .topbar h1 {
      font-size: 1.125rem;
    }
    .main {
      padding-bottom: calc(var(--bottom-nav) + env(safe-area-inset-bottom));
    }
    .bottom-nav {
      display: grid;
      grid-auto-flow: column;
      grid-auto-columns: 1fr;
      position: fixed;
      left: 0;
      right: 0;
      bottom: 0;
      z-index: 30;
      height: calc(var(--bottom-nav) + env(safe-area-inset-bottom));
      padding-bottom: env(safe-area-inset-bottom);
      background: var(--surface);
      border-top: 1px solid var(--line);
    }
    .bottom-nav a,
    .bottom-nav button {
      display: flex;
      flex-direction: column;
      align-items: center;
      justify-content: center;
      gap: 3px;
      border: 0;
      background: none;
      color: var(--ink-3);
      font: inherit;
      font-size: 0.6875rem;
      font-weight: 500;
      text-decoration: none;
      cursor: pointer;
      min-width: 0;
    }
    .bottom-nav span {
      max-width: 100%;
      overflow: hidden;
      text-overflow: ellipsis;
      white-space: nowrap;
      padding: 0 2px;
    }
    .bottom-nav a[aria-current='page'] {
      color: var(--brand);
    }
    .bottom-nav a[aria-current='page'] :global(svg) {
      stroke-width: 2.25;
    }
  }

  .sheet-backdrop {
    position: fixed;
    inset: 0;
    z-index: 40;
    background: rgb(17 20 31 / 0.5);
  }
  .sheet {
    position: fixed;
    left: 0;
    right: 0;
    bottom: 0;
    z-index: 41;
    max-height: 85dvh;
    display: flex;
    flex-direction: column;
    background: var(--surface);
    border-radius: var(--r-lg) var(--r-lg) 0 0;
    padding-bottom: calc(env(safe-area-inset-bottom) + 0.75rem);
    animation: sheet 0.2s ease-out;
  }
  .sheet-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: 0.9rem 1rem 0.5rem 1.35rem;
  }
  .sheet nav {
    padding-top: 0;
  }
  .sheet .item {
    min-height: 44px;
  }
  .sheet .item[aria-current='page']::before {
    display: none;
  }
  .logout {
    margin: 0 1rem;
    min-height: 44px;
  }
  @keyframes sheet {
    from {
      transform: translateY(24px);
      opacity: 0;
    }
  }
  .search-btn {
    gap: 0.5rem;
    color: var(--ink-3);
  }
  .search-kbd {
    font-size: 0.7rem;
    border: 1px solid var(--line-strong);
    border-radius: 5px;
    padding: 0.05rem 0.35rem;
  }
  @media (max-width: 720px) {
    .search-label,
    .search-kbd {
      display: none;
    }
  }
</style>
