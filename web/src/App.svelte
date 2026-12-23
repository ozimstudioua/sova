<script>
  import PayMethods from './components/PayMethods.svelte';
  import Shell from './components/Shell.svelte';
  import Toasts from './components/Toasts.svelte';
  import Confirm from './components/Confirm.svelte';
  import ScreenLock from './components/ScreenLock.svelte';
  import Invite from './pages/Invite.svelte';
  import Login from './pages/Login.svelte';
  import Dashboard from './pages/Dashboard.svelte';
  import Services from './pages/Services.svelte';
  import Users from './pages/Users.svelte';
  import Activity from './pages/Activity.svelte';
  import Watch from './pages/Watch.svelte';
  import Notices from './pages/Notices.svelte';
  import Map_ from './pages/Map.svelte';
  import Profile from './pages/Profile.svelte';
  import Soon from './pages/Soon.svelte';
  import Sites from './pages/Sites.svelte';
  import Php from './pages/Php.svelte';
  import Update from './pages/Update.svelte';
  import Mail from './pages/Mail.svelte';
  import Ssl from './pages/Ssl.svelte';
  import Dns from './pages/Dns.svelte';
  import Databases from './pages/Databases.svelte';
  import Files from './pages/Files.svelte';
  import Cron from './pages/Cron.svelte';
  import Backups from './pages/Backups.svelte';
  import Firewall from './pages/Firewall.svelte';
  import Migrate from './pages/Migrate.svelte';
  import Ftp from './pages/Ftp.svelte';
  import Plans from './pages/Plans.svelte';
  import Addons from './pages/Addons.svelte';
  import Modules from './pages/Modules.svelte';
  import ModuleHost from './components/ModuleHost.svelte';
  import { api } from './lib/api.js';
  import { session } from './lib/session.svelte.js';
  import { route, navigate } from './lib/router.svelte.js';
  import ShopReport from './pages/ShopReport.svelte';
  import { t, i18n, setLang } from './lib/i18n.svelte.js';
  import { allItems, menuItems, itemName, visible } from './lib/nav.js';
  import { startSystemPolling, stopSystemPolling } from './lib/health.svelte.js';
  import { applyMenu } from './lib/menu.svelte.js';
  import './lib/theme.svelte.js';
  import { lock } from './lib/lock.svelte.js';
  import { brand, applyBrand } from './lib/brand.svelte.js';
  import Branding from './pages/Branding.svelte';
  import Trash from './pages/Trash.svelte';
  import Billing from './pages/Billing.svelte';
  import Payment from './pages/Payment.svelte';
  import Setup from './pages/Setup.svelte';

  // An invitation to somebody's site comes before everything else.
  let invite = $state(new URLSearchParams(location.hash.slice(1)).get('invite') || '');
  function leaveInvite() {
    history.replaceState(null, '', '/');
    invite = '';
  }

  const pages = { analytics: ModuleHost, speed: ModuleHost, replay: ModuleHost, dashboard: Dashboard, services: Services, users: Users, activity: Activity, profile: Profile, sites: Sites, php: Php, ssl: Ssl, dns: Dns, databases: Databases, files: Files, cron: Cron, backups: Backups, firewall: Firewall, migrate: Migrate, update: Update, mail: Mail, ftp: Ftp, plans: Plans, addons: Addons, modules: Modules, watch: Watch, branding: Branding, billing: Billing, payment: Payment, setup: Setup, notices: Notices, trash: Trash, map: Map_ };

  api
    .get('/session')
    .then((s) => {
      session.version = s.version;
      session.ip = s.ip || '';
      session.ip6 = s.ip6 || '';
      session.repo = s.repo || '';
      applyBrand(s.brand);
      session.update = s.update || '';
      session.totpRequired = !!s.totp_required;
      session.billing = !!s.billing;
      session.pays = !!s.pays;
      session.modules = s.modules || [];
      session.guestCan = s.guest_can || {};
      if (s.user) applyMenu(s.menu);
      session.user = s.user || null;
    })
    .catch(() => (session.user = null));

  // The account's saved language wins over the browser's on sign-in.
  let langSynced = false;
  $effect(() => {
    if (session.user) {
      if (!langSynced && session.user.lang && session.user.lang !== i18n.lang) setLang(session.user.lang);
      // Signed in just now: whether the billing pages show comes with the session.
      if (!langSynced) api.get('/session').then((s) => ((session.billing = !!s.billing), (session.modules = s.modules || []), (session.guestCan = s.guest_can || {}), applyMenu(s.menu))).catch(() => {});
      langSynced = true;
      if (!session.user.guest) startSystemPolling(); // the server is not a guest's to see
    } else if (session.user === null) {
      langSynced = false;
      lock.on = false; // the sign-in page has nothing to guard
      stopSystemPolling();
    }
  });

  const item = $derived(
    menuItems().find((i) => (i.path === '/' ? route.path === '/' : route.path === i.path || route.path.startsWith(i.path + '/')))
  );

  $effect(() => {
    if (invite || route.path !== '/sites') return;
    const query = new URLSearchParams(route.search);
    const page = allItems.find(i => i.module && query.get(i.key) === '1' && visible(i, session.user));
    if (page) navigate(page.path, true);
  });

  // Unknown or forbidden paths fall back to the overview.
  $effect(() => {
    if (!invite && session.user && (!item || !visible(item, session.user))) navigate(session.user.guest ? '/sites' : '/', true);
  });

  const Page = $derived(item ? (item.stage ? Soon : item.module ? ModuleHost : pages[item.key]) : null);

  let stale = $state(false);
  $effect(() => {
    const on = () => (stale = true);
    window.addEventListener('sova-stale', on);
    return () => window.removeEventListener('sova-stale', on);
  });

  $effect(() => {
    document.title = item && session.user ? `${itemName(item)} · ${brand.name}` : brand.name;
  });
</script>

{#if invite}
  <Invite token={invite} onclose={leaveInvite} />
{:else if session.user === undefined}
  <div class="boot" aria-busy="true"></div>
{:else if session.user === null}
  <Login />
{:else if Page}
  <Shell title={itemName(item)} page={item.key}>
    {#key item.key}
      {#if item.key === 'users' && session.user.role === 'reseller'}
        <ModuleHost page="billingpro" />
      {:else if item.key === 'billingpro' && route.path === '/billingpro/report'}
        <ShopReport />
      {:else if item.key === 'billingpro' && route.path === '/billingpro/payments' && session.user.role === 'reseller'}
        <div class="page">
          <button class="btn ghost" onclick={() => navigate('/billingpro')}>← Billing Pro</button>
          <PayMethods reseller />
        </div>
      {:else if item.module}
        <ModuleHost page={item.key} />
      {:else}
        <Page {item} />
      {/if}
    {/key}
  </Shell>
  <ModuleHost />
{/if}

{#if stale}
  <div class="stale" role="status">
    <span>{t('app.updated')}</span>
    <button class="btn sm primary" onclick={() => location.reload()}>{t('app.reload')}</button>
  </div>
{/if}
<Toasts />
<Confirm />
{#if session.user && !invite}<ScreenLock />{/if}

<style>
  .stale {
    position: fixed;
    z-index: 60;
    left: 50%;
    bottom: 1rem;
    transform: translateX(-50%);
    display: flex;
    gap: 0.8rem;
    align-items: center;
    padding: 0.6rem 0.7rem 0.6rem 1rem;
    border-radius: 10px;
    background: var(--surface);
    color: var(--ink);
    border: 1px solid var(--line-strong);
    box-shadow: 0 10px 30px -10px rgba(0, 0, 0, 0.4);
    max-width: calc(100vw - 2rem);
  }
  .boot {
    min-height: 100dvh;
  }
</style>
