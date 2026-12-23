<script>
  import { LogOut, LogIn, ExternalLink, Check, ArrowRight, ArrowLeft, ShieldCheck, Mail, LayoutDashboard, CalendarDays, UserRound } from '@lucide/svelte';
  import Toasts from '../components/Toasts.svelte';
  import Confirm from '../components/Confirm.svelte';
  import Dialog from '../components/Dialog.svelte';
  import BrandMark from '../components/BrandMark.svelte';
  import ToTop from '../components/ToTop.svelte';
  import BillingAccount from '../components/BillingAccount.svelte';
  import { planModules } from '../lib/planModules.js';
  import ClientProfile from './ClientProfile.svelte';
  import { api } from '../lib/api.js';
  import { applyBrand, brand } from '../lib/brand.svelte.js';
  import { t, errorText, i18n, setLang } from '../lib/i18n.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import '../lib/theme.svelte.js';

  // The billing site: plans for anyone, an order form for newcomers, and
  // for a signed-in client their plan, invoices and how to pay.
  let portal = $state(null);
  let off = $state(false);
  let user = $state(undefined); // undefined: loading; null: signed out
  let me = $state(null);
  let meError = $state(null);

  async function loadPortal() {
    try {
      portal = await api.get('/billing/portal');
      applyBrand(portal.brand);
      document.title = portal.brand.name;
      const icon = document.querySelector('link[rel="icon"]');
      if (portal.pro && icon) icon.href = '/favicon.svg?v=' + encodeURIComponent(portal.brand.logo || portal.brand.name + portal.brand.color);
    } catch (e) {
      if (e.code === 'billing_off') off = true;
    }
  }
  async function loadMe() {
    try {
      me = await api.get('/billing/me');
      meError = null;
    } catch (e) {
      me = null;
      meError = e;
    }
  }
  async function loadSession() {
    try {
      const s = await api.get('/session');
      user = s.user || null;
      if (s.totp_required) step = 'totp';
      if (user && user.lang && user.lang !== i18n.lang) setLang(user.lang);
      if (user) await loadMe();
    } catch {
      user = null;
    }
  }
  loadPortal();
  loadSession();

  // The link of the registration letter: #confirm=<token>. The address
  // loses it at once, so that it is not kept in the history or sent on.
  const confirmAt = location.hash.match(/^#confirm=([0-9a-f]{48})$/)?.[1];
  if (confirmAt) {
    history.replaceState(null, '', location.pathname + location.search);
    confirmRegistration(confirmAt);
  }
  async function confirmRegistration(token) {
    toast(t('portal.confirming'));
    try {
      const res = await api.post('/billing/portal/confirm', { token });
      if (res.account) {
        toast(t(res.mailed ? 'portal.registered_mailed' : 'portal.registered'), 'ok', 8000);
        login = res.login || '';
        signing = true;
      } else {
        ordered = { mailed: false };
      }
    } catch (err) {
      toast(errorText(err), 'error', 10000);
    }
  }

  // ---- sign in ----
  const fromInvoice = location.hash === '#account' && new URLSearchParams(location.search).has('invoice');
  let signing = $state(false);
  let invoiceLogin = fromInvoice;
  $effect(() => {
    if (invoiceLogin && user !== undefined) {
      invoiceLogin = false;
      if (!user) signing = true;
    }
  });
  let step = $state('password');
  let login = $state('');
  let password = $state('');
  let code = $state('');
  let trust = $state(false);
  let loginError = $state('');
  let busy = $state(false);

  async function submitPassword(e) {
    e.preventDefault();
    busy = true;
    loginError = '';
    try {
      const res = await api.post('/auth/login', { login, password });
      password = '';
      if (res.totp_required) step = 'totp';
      else await signedIn(res.user);
    } catch (err) {
      loginError = errorText(err);
    } finally {
      busy = false;
    }
  }
  async function submitCode(e) {
    e.preventDefault();
    busy = true;
    loginError = '';
    try {
      const res = await api.post('/auth/totp', { code, trust });
      await signedIn(res.user);
    } catch (err) {
      code = '';
      loginError = errorText(err);
      if (err.code === 'unauthorized') step = 'password';
    } finally {
      busy = false;
    }
  }
  async function signedIn(u) {
    user = u;
    signing = false;
    step = 'password';
    await loadMe();
    location.hash = 'account';
  }
  async function logout() {
    await api.post('/auth/logout').catch(() => {});
    user = null;
    me = null;
    location.hash = 'top';
  }

  // ---- order ----
  // What was typed stays while the page is open: a window closed by mistake
  // opens filled in again.
  const blank = { name: '', email: '', phone: '', comment: '', login: '', password: '', promo: '' };
  let draft = $state({ ...blank });
  let chosen = $state(null); // the plan being ordered
  let orderError = $state('');
  let ordered = $state(null); // {mailed} after an order that waits for approval
  function openOrder(p) {
    chosen = p;
    orderError = '';
  }
  async function sendOrder(e) {
    e.preventDefault();
    busy = true;
    orderError = '';
    try {
      const { name, email, phone, comment } = draft;
      const res = await api.post('/billing/portal/order', { plan_id: chosen.id, name, email, phone, comment, ...(portal.pro ? { login: draft.login, password: draft.password, promo: draft.promo } : {}) });
      const sign = { login: draft.login.trim().toLowerCase(), password: draft.password };
      draft = { ...blank };
      chosen = null;
      if (res.confirm) {
        // The account is made when the link in the letter is opened.
        ordered = { confirm: true, email };
        window.scrollTo(0, 0);
      } else if (res.account) {
        // Registered at once: straight into their own page.
        toast(t(res.mailed ? 'portal.registered_mailed' : 'portal.registered'), 'ok', 8000);
        await signedIn((await api.post('/auth/login', sign)).user);
      } else {
        ordered = { mailed: res.mailed };
        toast(t('portal.ordered'));
      }
    } catch (err) {
      orderError = err.code === 'order_invalid' ? t('portal.err.' + (err.message || 'name')) : err.code === 'order_exists' ? t('portal.err.exists') : errorText(err);
    } finally {
      busy = false;
    }
  }
  const money = (v) => ((v || 0) / 100).toLocaleString(locale, { maximumFractionDigits: 2 });
  const locale = $derived(i18n.lang === 'uk' ? 'uk-UA' : 'en-GB');
  const day = (ts) => new Date(ts * 1000).toLocaleDateString(locale, { day: 'numeric', month: 'long', year: 'numeric' });

  // Cheapest first: that is how plans are compared.
  const plans = $derived([...(portal?.plans || [])].sort((a, b) => a.price - b.price));
  const pages = $derived((portal?.posts || []).filter((p) => p.kind === 'page'));
  const news = $derived((portal?.posts || []).filter((p) => p.kind === 'news'));
  const size = (mb) => (mb >= 1024 ? (mb / 1024).toLocaleString(locale, { maximumFractionDigits: 1 }) + ' ' + t('portal.gb') : mb + ' ' + t('portal.mb'));
  // 0 means unlimited. Mail domains and DNS zones are left to the panel.
  const features = (p) => [
    ['sites', p.sites || '∞'],
    ['disk', p.disk_mb > 0 ? size(p.disk_mb) : '∞'],
    ['databases', p.databases || '∞'],
    ['mailboxes', p.mailboxes || '∞'],
    ['ftp', p.ftp || '∞'],
    ['cron', p.cron || '∞'],
    ...(p.traffic_gb ? [['traffic', size(p.traffic_gb * 1024)]] : []),
    ...(p.ssh === 'shell' ? [['ssh', '']] : []),
    ...(p.docker_apps ? [['docker_apps', p.docker_apps]] : []),
    ...planModules(p).map((name) => ['', name]),
  ];
  const excerpt = (post) => (post.rich ? new DOMParser().parseFromString(post.body.replace(/<\/(p|li|div|h2|h3)>|<br>/g, '$& '), 'text/html').body.textContent : post.body).trim();

  // A page or a news item has its own address (#post-12), so it can be sent.
  const postAt = () => Number(location.hash.match(/^#post-(\d+)$/)?.[1]) || 0;
  const tabAt = () => location.hash.match(/^#account(?:\/(plans|profile))?$/)?.[1] ?? (location.hash === '#account' ? 'pay' : '');
  let postID = $state(postAt());
  let tab = $state(tabAt()); // '' outside the client's own pages
  const article = $derived((portal?.posts || []).find((p) => p.id === postID));
  function moved() {
    const was = postID;
    postID = postAt();
    const wasTab = tab;
    tab = tabAt();
    if ((postID !== was && postID) || (tab && !wasTab)) window.scrollTo(0, 0);
    else if (was && !postID && location.hash.length > 1) requestAnimationFrame(() => document.getElementById(location.hash.slice(1))?.scrollIntoView());
  }
  const mine = $derived(tab && user);
  const initial = $derived([...(brand.name || '?')][0]?.toUpperCase());
  const year = new Date().getFullYear();
</script>

<svelte:window onhashchange={moved} />

<div class="portal">
  <header class="top">
    <div class="in">
      {#if portal}
        <a class="brand" href="#top">
          {#if brand.logo}<img src={brand.logo} alt="" />{:else if portal.pro}<span class="mark" aria-hidden="true">{initial}</span>{:else}<BrandMark size={34} />{/if}
          <span>{brand.name}</span>
        </a>
      {/if}
      <nav aria-label={t('portal.menu')}>
        {#if plans.length}<a href="#plans">{t('portal.plans')}</a>{/if}
        {#each pages as page (page.id)}<a href="#post-{page.id}" aria-current={postID === page.id ? 'page' : undefined}>{page.title}</a>{/each}
        {#if news.length}<a href="#news">{t('portal.news')}</a>{/if}
      </nav>
      <div class="right">
        <div class="lang">
          {#each ['uk', 'en'] as l}
            <button class:on={i18n.lang === l} aria-pressed={i18n.lang === l} onclick={() => setLang(l)}>{l.toUpperCase()}</button>
          {/each}
        </div>
        {#if user}
          <a class="btn sm" class:primary={!mine} href="#account"><UserRound size={15} aria-hidden="true" />{t('portal.account')}</a>
          <button class="btn sm ghost" onclick={logout}><LogOut size={15} aria-hidden="true" />{t('portal.logout')}</button>
        {:else if user === null}
          <button class="btn sm" onclick={() => (signing = true)}><LogIn size={15} aria-hidden="true" />{t('portal.login')}</button>
        {/if}
      </div>
    </div>
  </header>

  <main id="top">
    {#if off}
      <section class="wrap alone"><h1>{t('portal.off')}</h1></section>
    {:else if !portal}
      <p class="wrap alone muted" role="status">{t('loading')}</p>
    {:else if article}
      <article class="wrap article">
        <a class="back" href="#{article.kind === 'news' ? 'news' : 'top'}"><ArrowLeft size={16} aria-hidden="true" />{t('portal.back')}</a>
        <h1>{article.title}</h1>
        {#if article.kind === 'news'}<time class="muted small">{day(article.created)}</time>{/if}
        <!-- Rich bodies are rebuilt by the server from plain formatting tags only. -->
        <div class="body" class:plain={!article.rich}>{#if article.rich}{@html article.body}{:else}{article.body}{/if}</div>
      </article>
    {:else if mine}
      <section class="wrap mine">
        <div class="hello">
          <div>
            <h1>{t('portal.my_title')}</h1>
            <p class="muted">{t('portal.hello', { l: user.first_name || user.login })}</p>
          </div>
          {#if portal.panel_url}<a class="btn primary" href={portal.panel_url}><ExternalLink size={16} aria-hidden="true" />{t('portal.manage')}</a>{/if}
        </div>
        <nav class="tabs" aria-label={t('portal.account')}>
          {#each [['pay', '#account'], ['plans', '#account/plans'], ['profile', '#account/profile']] as [key, href]}
            <a {href} aria-current={tab === key ? 'page' : undefined}>{t('portal.tab.' + key)}</a>
          {/each}
        </nav>
        {#if tab === 'profile'}
          <div class="account"><ClientProfile {user} onchange={(u) => (user = u)} /></div>
        {:else if meError}
          <div class="callout warn">{meError.code === 'billing_off' ? t('portal.no_billing') : errorText(meError)}</div>
        {:else if me}
          <div class="account"><BillingAccount data={me} reload={loadMe} portal only={tab} profileHref={portal.panel_url ? portal.panel_url + '/notices' : ''} /></div>
        {/if}
      </section>
    {:else}
      <section class="hero">
        <div class="wrap">
          {#if ordered?.confirm}<div class="callout ok" role="status"><Mail size={18} aria-hidden="true" /> {t('portal.confirm_sent', { email: ordered.email })}</div>
          {:else if ordered}<div class="callout ok" role="status"><Check size={18} aria-hidden="true" /> {t(portal.pro ? 'portal.pending' : 'portal.ordered_long')}{ordered.mailed ? ' ' + t('portal.mail_sent') : ''}</div>{/if}
          <h1>{portal.headline || t('portal.title')}</h1>
          <p class="lead">{portal.intro || t('portal.lead')}</p>
          {#if plans.length}
            <div class="cta">
              <a class="btn primary big" href="#plans">{t('portal.cta')}<ArrowRight size={17} aria-hidden="true" /></a>
              <span class="muted">{t('portal.from', { p: money(plans[0].price) + ' ' + portal.currency })}</span>
            </div>
          {/if}
          <ul class="perks">
            <li><ShieldCheck size={20} aria-hidden="true" />{t('portal.perk.ssl')}</li>
            <li><LayoutDashboard size={20} aria-hidden="true" />{t('portal.perk.panel')}</li>
            <li><Mail size={20} aria-hidden="true" />{t('portal.perk.mail')}</li>
            <li><CalendarDays size={20} aria-hidden="true" />{t('portal.perk.month')}</li>
          </ul>
        </div>
      </section>

      <section class="wrap block" id="plans">
        <h2>{t('portal.plans')}</h2>
        <div class="plans">
          {#each plans as p (p.id)}
            <article class="plan">
              <h3>{p.name}</h3>
              {#if p.description}<p class="desc">{p.description}</p>{/if}
              <p class="price"><strong>{money(p.price)}</strong> <span>{portal.currency} / {t('bill.month')}</span></p>
              {#if user}
                <a class="btn wide" href="#account/plans">{t('portal.change_plan')}</a>
              {:else if portal.orders}
                <button class="btn primary wide" onclick={() => openOrder(p)}>{t(portal.pro ? 'portal.register' : 'portal.order')}</button>
              {/if}
              <ul>
                {#each features(p) as [k, v]}
                  <li><Check size={15} aria-hidden="true" /><span>{k ? t('limit.' + k) : v}</span><b>{k ? v : ''}</b></li>
                {/each}
              </ul>
            </article>
          {:else}
            <p class="muted">{t('portal.no_plans')}</p>
          {/each}
        </div>
        {#if !portal.orders}<p class="muted">{t('portal.closed')}</p>{/if}
      </section>

      {#if portal.orders && plans.length}
        <section class="wrap block">
          <h2>{t('portal.how_title')}</h2>
          <ol class="steps">
            <li><h3>{t('portal.step1')}</h3><p>{t('portal.step1_text')}</p></li>
            <li><h3>{t(portal.pro ? 'portal.step2_pro' : 'portal.step2')}</h3><p>{t(portal.pro ? 'portal.approval' : 'portal.order_hint')}</p></li>
            <li><h3>{t('portal.step3')}</h3><p>{t('portal.step3_text')}</p></li>
          </ol>
        </section>
      {/if}

      {#if news.length}
        <section class="wrap block" id="news">
          <h2>{t('portal.news')}</h2>
          <div class="news">
            {#each news as post (post.id)}
              <a href="#post-{post.id}">
                <time>{day(post.created)}</time>
                <h3>{post.title}</h3>
                <p>{excerpt(post)}</p>
              </a>
            {/each}
          </div>
        </section>
      {/if}
    {/if}
  </main>

  {#if portal && !off}
    <footer class="bottom">
      <div class="in">
        <span>© {year} {brand.name}</span>
        {#if portal.contacts}<span class="contacts">{portal.contacts}</span>{/if}
        {#each pages as page (page.id)}<a href="#post-{page.id}">{page.title}</a>{/each}
        {#if user === null}<button class="link" onclick={() => (signing = true)}>{t('portal.have_account')} {t('portal.login')}</button>{/if}
      </div>
    </footer>
  {/if}
</div>

<Dialog open={signing} onclose={() => (signing = false)} title={step === 'password' ? t('login.title') : t('login.totp_title')}>
  {#if step === 'password'}
    <form id="portal-login" class="form" onsubmit={submitPassword}>
      <label class="field"><span>{t('login.login')}</span><input bind:value={login} autocomplete="username" autocapitalize="none" spellcheck="false" required /></label>
      <label class="field"><span>{t('login.password')}</span><input type="password" bind:value={password} autocomplete="current-password" required /></label>
      {#if loginError}<p class="error" role="alert">{loginError}</p>{/if}
    </form>
  {:else}
    <form id="portal-login" class="form" onsubmit={submitCode}>
      <p class="muted">{t('login.totp_hint')}</p>
      <label class="field"><span class="sr-only">{t('login.totp_title')}</span><input bind:value={code} inputmode="numeric" autocomplete="one-time-code" maxlength="7" required /></label>
      <label class="check"><input type="checkbox" bind:checked={trust} /><span>{t('login.trust')}<span class="muted small block">{t('login.trust_hint')}</span></span></label>
      {#if loginError}<p class="error" role="alert">{loginError}</p>{/if}
    </form>
  {/if}
  {#snippet actions()}
    <button class="btn" onclick={() => (signing = false)}>{t('cancel')}</button>
    <button class="btn primary" form="portal-login" disabled={busy}>{t('login.submit')}</button>
  {/snippet}
</Dialog>

<Dialog open={!!chosen} onclose={() => (chosen = null)} title={t('portal.order_title', { p: chosen?.name || '' })}>
  {#if chosen}
    <form id="portal-order" class="form" onsubmit={sendOrder}>
      <label class="field"><span>{t('portal.name')}</span><input bind:value={draft.name} maxlength="100" autocomplete="name" required /></label>
      <label class="field"><span>{t('portal.email')}</span><input type="email" bind:value={draft.email} maxlength="200" autocomplete="email" required /></label>
      {#if portal.pro}
        <label class="field"><span>{t('login.login')}</span><input required bind:value={draft.login} autocomplete="username" pattern={"[a-z][a-z0-9_\\-]{1,31}"} title={t('err.invalid_login')} /></label>
        <label class="field"><span>{t('login.password')}</span><input type="password" required minlength="10" bind:value={draft.password} autocomplete="new-password" /></label>
        <label class="field"><span>{t('portal.promo')}</span><input bind:value={draft.promo} maxlength="32" /></label>
      {/if}
      <label class="field"><span>{t('portal.phone')}</span><input type="tel" bind:value={draft.phone} maxlength="40" autocomplete="tel" /></label>
      <label class="field"><span>{t('portal.comment')}</span><textarea rows="3" bind:value={draft.comment} maxlength="2000" placeholder={t('portal.comment_ph')}></textarea></label>
      <p class="muted small">{t(portal.pro ? 'portal.approval' : 'portal.order_hint')}</p>
      {#if orderError}<p class="error" role="alert">{orderError}</p>{/if}
    </form>
  {/if}
  {#snippet actions()}
    <button class="btn" onclick={() => (chosen = null)}>{t('cancel')}</button>
    <button class="btn primary" form="portal-order" disabled={busy}>{t(portal?.pro ? 'portal.register' : 'portal.send')}</button>
  {/snippet}
</Dialog>

<ToTop />
<Toasts />
<Confirm />

<style>
  .portal {
    min-height: 100vh;
    display: flex;
    flex-direction: column;
    background: var(--bg);
  }
  main {
    flex: 1;
  }
  .wrap,
  .in {
    width: 100%;
    max-width: 1100px;
    margin: 0 auto;
    padding-inline: clamp(1rem, 4vw, 2rem);
  }
  .top {
    position: sticky;
    top: 0;
    z-index: 5;
    background: var(--surface);
    border-bottom: 1px solid var(--line);
  }
  .top .in {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem 1.5rem;
    padding-block: 0.75rem;
  }
  .brand {
    display: flex;
    align-items: center;
    gap: 0.6rem;
    color: inherit;
    text-decoration: none;
    font: 500 1.1rem var(--font-display);
    min-width: 0;
    overflow-wrap: anywhere;
  }
  .brand img {
    max-height: 34px;
    max-width: 120px;
  }
  .mark {
    display: grid;
    place-items: center;
    width: 34px;
    height: 34px;
    flex: none;
    border-radius: 10px;
    background: var(--brand);
    color: var(--brand-ink);
    font-size: 1.05rem;
  }
  nav {
    display: flex;
    gap: 1.25rem;
    overflow-x: auto;
    min-width: 0;
    white-space: nowrap;
  }
  nav a,
  .bottom a {
    color: var(--ink-2);
    text-decoration: none;
  }
  nav a:hover,
  nav a[aria-current],
  .bottom a:hover {
    color: var(--brand);
  }
  .right {
    display: flex;
    align-items: center;
    gap: 0.6rem;
    margin-left: auto;
  }
  .lang {
    display: inline-flex;
    gap: 2px;
  }
  .lang button {
    border: 0;
    background: none;
    color: var(--ink-3);
    font: inherit;
    font-size: 0.8rem;
    padding: 0.2rem 0.35rem;
    cursor: pointer;
    border-radius: 5px;
  }
  .lang button.on {
    color: var(--ink);
    background: var(--surface-2);
  }

  h1 {
    margin: 0;
    font: 500 clamp(1.7rem, 4.5vw, 2.9rem) / 1.15 var(--font-display);
    overflow-wrap: anywhere;
  }
  h2 {
    margin: 0;
    font: 500 clamp(1.25rem, 2.5vw, 1.6rem) var(--font-display);
    text-align: center;
  }

  .hero {
    padding: clamp(2.5rem, 7vw, 5rem) 0 clamp(2rem, 5vw, 3.5rem);
    background: linear-gradient(180deg, var(--brand-soft), var(--bg));
    text-align: center;
  }
  .hero .wrap {
    display: grid;
    justify-items: center;
    gap: 1.25rem;
  }
  .hero h1 {
    max-width: 20ch;
    text-wrap: balance;
  }
  .lead {
    margin: 0;
    max-width: 40rem;
    font-size: 1.1rem;
    color: var(--ink-2);
    white-space: pre-line;
    overflow-wrap: anywhere;
    text-wrap: balance;
  }
  .cta {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: center;
    gap: 0.75rem 1.25rem;
  }
  .big {
    min-height: 48px;
    padding-inline: 1.5rem;
    font-size: 1rem;
  }
  .perks {
    display: flex;
    flex-wrap: wrap;
    justify-content: center;
    gap: 0.75rem 2rem;
    margin: 1rem 0 0;
    padding: 0;
    list-style: none;
    color: var(--ink-2);
  }
  .perks li {
    display: flex;
    align-items: center;
    gap: 0.5rem;
  }
  .perks :global(svg) {
    color: var(--brand);
  }

  .block {
    display: grid;
    gap: 1.75rem;
    padding-block: clamp(2rem, 5vw, 3.5rem);
    scroll-margin-top: 4rem;
    text-align: center;
  }
  .plans {
    display: flex;
    flex-wrap: wrap;
    justify-content: center;
    align-items: stretch;
    gap: 1.25rem;
    text-align: left;
  }
  .plan {
    flex: 1 1 250px;
    max-width: 340px;
    display: flex;
    flex-direction: column;
    gap: 0.9rem;
    padding: 1.5rem;
    background: var(--surface);
    border: 1px solid var(--line);
    border-radius: var(--r-lg);
  }
  .plan:hover {
    border-color: var(--brand);
  }
  .plan h3 {
    margin: 0;
    font-size: 1.2rem;
    overflow-wrap: anywhere;
  }
  .desc {
    margin: -0.5rem 0 0;
    color: var(--ink-3);
    white-space: pre-line;
    overflow-wrap: anywhere;
  }
  .price {
    margin: 0;
    color: var(--ink-3);
  }
  .price strong {
    font: 500 2.3rem var(--font-display);
    color: var(--ink);
  }
  .wide {
    width: 100%;
    justify-content: center;
    min-height: 44px;
  }
  .plan ul {
    list-style: none;
    margin: 0;
    padding: 0.9rem 0 0;
    border-top: 1px solid var(--line);
    display: grid;
    gap: 0.45rem;
  }
  .plan li {
    display: flex;
    align-items: center;
    gap: 0.55rem;
  }
  .plan li :global(svg) {
    color: var(--brand);
    flex: none;
  }
  .plan li span::first-letter {
    text-transform: uppercase;
  }
  .plan li span {
    display: block;
    flex: 1;
  }
  .plan li b {
    font-weight: 600;
    white-space: nowrap;
  }

  .steps {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(220px, 1fr));
    gap: 1.5rem;
    counter-reset: step;
  }
  .steps li {
    counter-increment: step;
    display: grid;
    justify-items: center;
    align-content: start;
    gap: 0.5rem;
  }
  .steps li::before {
    content: counter(step);
    display: grid;
    place-items: center;
    width: 42px;
    height: 42px;
    border-radius: 50%;
    background: var(--brand-soft);
    color: var(--brand);
    font: 500 1.1rem var(--font-display);
  }
  .steps h3,
  .steps p {
    margin: 0;
  }
  .steps p {
    color: var(--ink-3);
    max-width: 30ch;
  }

  .news {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(260px, 1fr));
    gap: 1rem;
    text-align: left;
  }
  .news a {
    display: grid;
    align-content: start;
    gap: 0.4rem;
    padding: 1.2rem;
    background: var(--surface);
    border: 1px solid var(--line);
    border-radius: var(--r-lg);
    color: inherit;
    text-decoration: none;
    overflow-wrap: anywhere;
  }
  .news a:hover {
    border-color: var(--brand);
  }
  .news time {
    font-size: 0.8125rem;
    color: var(--ink-3);
  }
  .news h3,
  .news p {
    margin: 0;
  }
  .news p {
    color: var(--ink-2);
    display: -webkit-box;
    -webkit-box-orient: vertical;
    -webkit-line-clamp: 3;
    line-clamp: 3;
    overflow: hidden;
  }

  .article {
    max-width: 760px;
    padding-block: 2rem 4rem;
    display: grid;
    gap: 1rem;
  }
  .back {
    display: inline-flex;
    align-items: center;
    gap: 0.4rem;
    justify-self: start;
    text-decoration: none;
  }
  .article .body {
    line-height: 1.7;
    overflow-wrap: anywhere;
  }
  .article .plain {
    white-space: pre-wrap;
  }

  .mine,
  .alone {
    max-width: 900px;
    padding-block: 2rem 3rem;
    display: grid;
    gap: 1.2rem;
  }
  .alone {
    text-align: center;
  }
  .hello {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.8rem;
  }
  .hello h1 {
    font-size: clamp(1.4rem, 3vw, 1.9rem);
  }
  .hello p {
    margin: 0.2rem 0 0;
  }
  .account {
    display: grid;
    gap: 1rem;
  }

  .bottom {
    border-top: 1px solid var(--line);
    background: var(--surface);
    color: var(--ink-3);
    font-size: 0.875rem;
  }
  .bottom .in {
    display: flex;
    flex-wrap: wrap;
    gap: 0.6rem 1.5rem;
    padding-block: 1.5rem;
  }
  .link {
    border: 0;
    background: none;
    padding: 0;
    margin-left: auto;
    color: var(--brand);
    font: inherit;
    cursor: pointer;
  }
  .contacts {
    white-space: pre-line;
    overflow-wrap: anywhere;
  }
  .tabs {
    display: flex;
    gap: 0.25rem;
    overflow-x: auto;
    border-bottom: 1px solid var(--line);
  }
  .tabs a {
    padding: 0.6rem 0.9rem;
    color: var(--ink-2);
    text-decoration: none;
    white-space: nowrap;
    border-bottom: 2px solid transparent;
    margin-bottom: -1px;
  }
  .tabs a[aria-current] {
    color: var(--brand);
    border-color: var(--brand);
  }
  .form {
    display: grid;
    gap: 0.9rem;
  }
  .error {
    color: var(--crit-text);
    margin: 0;
  }
  .callout.ok {
    border-color: var(--good);
    text-align: left;
  }
  @media (max-width: 640px) {
    .who {
      display: none;
    }
    nav {
      order: 3;
      width: 100%;
    }
  }
</style>
