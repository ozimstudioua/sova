<script>
  import { LogOut, LogIn, ExternalLink, ShoppingCart } from '@lucide/svelte';
  import Toasts from '../components/Toasts.svelte';
  import Confirm from '../components/Confirm.svelte';
  import Dialog from '../components/Dialog.svelte';
  import BrandMark from '../components/BrandMark.svelte';
  import PlanCard from '../components/PlanCard.svelte';
  import ToTop from '../components/ToTop.svelte';
  import BillingAccount from '../components/BillingAccount.svelte';
  import { api } from '../lib/api.js';
  import { applyBrand, brand } from '../lib/brand.svelte.js';
  import { t, errorText, i18n, setLang } from '../lib/i18n.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import '../lib/theme.svelte.js';

  // The billing site: plans for anyone, an order form for newcomers, and
  // for a signed-in client their plan, invoices and how to pay.
  let portal = $state(null);
  let article = $state(null);
  let off = $state(false);
  let user = $state(undefined); // undefined: loading; null: signed out
  let me = $state(null);
  let meError = $state(null);

  async function loadPortal() {
    try {
      portal = await api.get('/billing/portal');
      applyBrand(portal.brand);
      document.title = portal.brand.name;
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

  // ---- sign in ----
  let signing = $state(false);
  let step = $state('password');
  let login = $state('');
  let password = $state('');
  let code = $state('');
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
      const res = await api.post('/auth/totp', { code });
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
  }
  async function logout() {
    await api.post('/auth/logout').catch(() => {});
    user = null;
    me = null;
  }

  // ---- order ----
  let order = $state(null);
  let orderError = $state('');
  let ordered = $state(false);
  function openOrder(p) {
    order = { plan_id: p.id, plan: p.name, name: '', email: '', phone: '', comment: '', login: '', password: '', promo: '' };
    orderError = '';
  }
  async function sendOrder(e) {
    e.preventDefault();
    busy = true;
    orderError = '';
    try {
      await api.post('/billing/portal/order', { plan_id: order.plan_id, name: order.name, email: order.email, phone: order.phone, comment: order.comment, ...(portal.pro ? {login: order.login, password: order.password, promo: order.promo} : {}) });
      order = null;
      ordered = true;
      toast(t('portal.ordered'));
    } catch (err) {
      orderError = err.code === 'order_invalid' ? t('portal.err.' + (err.message || 'name')) : err.code === 'order_exists' ? t('portal.err.exists') : errorText(err);
    } finally {
      busy = false;
    }
  }
  const money = (v) => ((v || 0) / 100).toLocaleString('uk-UA', { maximumFractionDigits: 2 });
</script>

<div class="portal">
  <header>
    <div class="brand">
      <BrandMark size={34} />
      <span>{brand.name}</span>
    </div>
    <div class="right">
      <div class="lang">
        {#each ['uk', 'en'] as l}
          <button class:on={i18n.lang === l} aria-pressed={i18n.lang === l} onclick={() => setLang(l)}>{l.toUpperCase()}</button>
        {/each}
      </div>
      {#if user}
        <span class="who muted small">{user.login}</span>
        {#if portal?.panel_url}<a class="btn sm" href={portal.panel_url}><ExternalLink size={15} aria-hidden="true" />{t('portal.manage')}</a>{/if}
        <button class="btn sm ghost" onclick={logout}><LogOut size={15} aria-hidden="true" />{t('portal.logout')}</button>
      {:else if user === null}
        <button class="btn sm" onclick={() => (signing = true)}><LogIn size={15} aria-hidden="true" />{t('portal.login')}</button>
      {/if}
    </div>
  </header>

  <main>
    {#if portal?.posts?.some(p => p.kind === 'page')}
      <nav class="pages">
        {#each portal.posts.filter(p => p.kind === 'page') as page}
          <button class="link" onclick={() => article = page}>{page.title}</button>
        {/each}
      </nav>
    {/if}
    {#if off}
      <section class="hero">
        <h1>{t('portal.off')}</h1>
      </section>
    {:else if user && (me || meError)}
      <section class="hero mine">
        <h1>{t('portal.my_title')}</h1>
        {#if portal?.panel_url}<a class="btn primary" href={portal.panel_url}><ExternalLink size={16} aria-hidden="true" />{t('portal.manage')}</a>{/if}
      </section>
      {#if meError}
        <div class="callout warn">{meError.code === 'billing_off' ? t('portal.no_billing') : errorText(meError)}</div>
      {:else}
        <div class="account"><BillingAccount data={me} reload={loadMe} portal profileHref={portal?.panel_url ? portal.panel_url + '/notices' : ''} /></div>
      {/if}
    {:else if portal}
      <section class="hero">
        <h1>{t('portal.title')}</h1>
        <p class="muted">{portal.intro || t('portal.lead')}</p>
      </section>
      {#if ordered}<div class="callout ok">{t(portal.pro ? 'portal.pending' : 'portal.ordered_long')}</div>{/if}
      <div class="plans">
        {#each portal.plans as p (p.id)}
          <PlanCard plan={p} currency={portal.currency}>
            {#if portal.orders}
              <button class="btn primary wide" onclick={() => openOrder(p)}><ShoppingCart size={15} aria-hidden="true" />{t(portal.pro ? 'portal.register' : 'portal.order')}</button>
            {/if}
          </PlanCard>
        {:else}
          <p class="muted">{t('portal.no_plans')}</p>
        {/each}
      </div>
      <p class="muted small foot">{portal.orders ? t(portal.pro ? 'portal.approval' : 'portal.how') : t('portal.closed')} {t('portal.have_account')} <button class="link" onclick={() => (signing = true)}>{t('portal.login')}</button>.</p>
    {:else}
      <p class="muted">{t('loading')}</p>
    {/if}
    {#if portal?.posts?.some(p => p.kind === 'news')}
      <section class="news">
        <h2>{t('portal.news')}</h2>
        {#each portal.posts.filter(p => p.kind === 'news') as post}
          <button onclick={() => article = post}><time>{new Date(post.created * 1000).toLocaleDateString(i18n.lang)}</time>{post.title}</button>
        {/each}
      </section>
    {/if}
  </main>
</div>

<Dialog open={!!article} onclose={() => article = null} title={article?.title || ''}>
  <div class="article">{#if article?.rich}{@html article.body}{:else}{article?.body || ''}{/if}</div>
</Dialog>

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
      {#if loginError}<p class="error" role="alert">{loginError}</p>{/if}
    </form>
  {/if}
  {#snippet actions()}
    <button class="btn" onclick={() => (signing = false)}>{t('cancel')}</button>
    <button class="btn primary" form="portal-login" disabled={busy}>{t('login.submit')}</button>
  {/snippet}
</Dialog>

<Dialog open={!!order} onclose={() => (order = null)} title={t('portal.order_title', { p: order?.plan || '' })}>
  {#if order}
    <form id="portal-order" class="form" onsubmit={sendOrder}>
      <label class="field"><span>{t('portal.name')}</span><input bind:value={order.name} maxlength="100" autocomplete="name" required /></label>
      <label class="field"><span>{t('portal.email')}</span><input type="email" bind:value={order.email} maxlength="200" autocomplete="email" required /></label>
      {#if portal.pro}
        <label class="field"><span>{t('login.login')}</span><input required bind:value={order.login} autocomplete="username" pattern={"[a-z][a-z0-9_\\-]{1,31}"} title={t('err.invalid_login')} /></label>
        <label class="field"><span>{t('login.password')}</span><input type="password" required minlength="10" bind:value={order.password} autocomplete="new-password" /></label>
        <label class="field"><span>{t('portal.promo')}</span><input bind:value={order.promo} maxlength="32" /></label>
      {/if}
      <label class="field"><span>{t('portal.phone')}</span><input type="tel" bind:value={order.phone} maxlength="40" autocomplete="tel" /></label>
      <label class="field"><span>{t('portal.comment')}</span><textarea rows="3" bind:value={order.comment} maxlength="2000" placeholder={t('portal.comment_ph')}></textarea></label>
      <p class="muted small">{t(portal.pro ? 'portal.approval' : 'portal.order_hint')}</p>
      {#if orderError}<p class="error" role="alert">{orderError}</p>{/if}
    </form>
  {/if}
  {#snippet actions()}
    <button class="btn" onclick={() => (order = null)}>{t('cancel')}</button>
    <button class="btn primary" form="portal-order" disabled={busy}>{t(portal?.pro ? 'portal.register' : 'portal.send')}</button>
  {/snippet}
</Dialog>

<ToTop />
<Toasts />
<Confirm />

<style>
  .pages { display:flex; flex-wrap:wrap; gap:1rem; margin:1rem 0; }
  .news { margin-block: 2rem; }
  .news button { display:flex; text-align:left; gap:1rem; width:100%; border:0; border-top:1px solid var(--line); background:none; padding:1rem 0; font:inherit; color:var(--brand); cursor:pointer; overflow-wrap:anywhere; }
  .news time { color:var(--ink-2); }
  .article, .hero p { white-space:pre-wrap; overflow-wrap:anywhere; line-height:1.65; }

  .portal {
    min-height: 100vh;
    background: var(--bg);
  }
  header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 1rem;
    padding: 0.9rem clamp(1rem, 4vw, 2.5rem);
    border-bottom: 1px solid var(--line);
    background: var(--surface);
  }
  .brand {
    display: flex;
    align-items: center;
    gap: 0.6rem;
    font-family: var(--font-display);
    font-size: 1.15rem;
  }
  .right {
    display: flex;
    align-items: center;
    gap: 0.6rem;
    flex-wrap: wrap;
    justify-content: flex-end;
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
  main {
    max-width: 1100px;
    margin: 0 auto;
    padding: clamp(1.2rem, 4vw, 2.5rem) clamp(1rem, 4vw, 2.5rem) 3rem;
    display: grid;
    gap: 1.2rem;
  }
  .hero h1 {
    margin: 0 0 0.3rem;
    font-family: var(--font-display);
    font-weight: 500;
    font-size: clamp(1.5rem, 3vw, 2.1rem);
  }
  .hero.mine {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.8rem;
  }
  .hero p {
    margin: 0;
    max-width: 44rem;
  }
  .plans {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(230px, 1fr));
    gap: 1rem;
  }
  .account {
    display: grid;
    gap: 1rem;
  }
  .wide {
    width: 100%;
    justify-content: center;
  }
  .foot {
    margin: 0;
  }
  .link {
    border: 0;
    background: none;
    padding: 0;
    color: var(--brand);
    font: inherit;
    cursor: pointer;
    text-decoration: underline;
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
  }
  @media (max-width: 560px) {
    .who {
      display: none;
    }
  }
</style>
