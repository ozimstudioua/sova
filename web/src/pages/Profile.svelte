<script>
  import { prefs } from '../lib/menu.svelte.js';
  import QRCode from 'qrcode';
  import { ShieldCheck, ShieldOff, Monitor, Smartphone } from '@lucide/svelte';
  import Dialog from '../components/Dialog.svelte';
  import UserFields from '../components/UserFields.svelte';
  import ApiTokens from '../components/ApiTokens.svelte';
  import { api } from '../lib/api.js';
  import { t, errorText, i18n, setLang } from '../lib/i18n.svelte.js';
  import { theme, setTheme } from '../lib/theme.svelte.js';
  import { lock, setLock, touch } from '../lib/lock.svelte.js';
  import { relative } from '../lib/format.js';
  import { session } from '../lib/session.svelte.js';
  import { link } from '../lib/router.svelte.js';
  import { toast } from '../lib/toast.svelte.js';

  const user = $derived(session.user);

  // ---- who I am ----
  const infoOf = (u) => ({ first_name: u?.first_name || '', last_name: u?.last_name || '', phone: u?.phone || '', email: u?.email || '' });
  let info = $state(infoOf(session.user));
  let infoError = $state('');
  let infoBusy = $state(false);
  async function saveInfo(e) {
    e.preventDefault();
    infoBusy = true;
    infoError = '';
    try {
      const res = await api.patch('/profile', info);
      session.user = { ...session.user, ...res.user };
      info = infoOf(res.user);
      toast(t('saved'));
    } catch (err) {
      infoError = errorText(err);
    } finally {
      infoBusy = false;
    }
  }

  // ---- language ----
  async function changeLang(l) {
    setLang(l);
    try {
      const res = await api.patch('/profile', { lang: l });
      session.user = res.user;
    } catch {
      /* the local choice still applies */
    }
  }

  // ---- password ----
  let pw = $state({ current: '', new: '' });
  let pwError = $state('');
  let pwBusy = $state(false);
  async function changePassword(e) {
    e.preventDefault();
    pwBusy = true;
    pwError = '';
    try {
      await api.post('/profile/password', pw);
      pw = { current: '', new: '' };
      toast(t('profile.password_changed'));
      loadSessions();
      loadDevices();
    } catch (err) {
      pwError = errorText(err);
    } finally {
      pwBusy = false;
    }
  }

  // ---- 2FA ----
  let setup = $state({ open: false, secret: '', qr: '', code: '', error: '' });
  let disable = $state({ open: false, password: '', error: '' });

  async function startTOTP() {
    try {
      const res = await api.post('/profile/totp/setup');
      const qr = await QRCode.toDataURL(res.uri, { margin: 1, width: 220, color: { dark: '#1b2333', light: '#ffffff' } });
      setup = { open: true, secret: res.secret, qr, code: '', error: '' };
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }
  async function enableTOTP(e) {
    e.preventDefault();
    try {
      await api.post('/profile/totp/enable', { code: setup.code });
      setup.open = false;
      session.user = { ...session.user, totp_enabled: true };
      toast(t('profile.2fa_enabled'));
    } catch (err) {
      setup.error = errorText(err);
      setup.code = '';
    }
  }
  async function disableTOTP(e) {
    e.preventDefault();
    try {
      await api.post('/profile/totp/disable', { password: disable.password });
      disable = { open: false, password: '', error: '' };
      session.user = { ...session.user, totp_enabled: false };
      loadDevices();
      toast(t('profile.2fa_disabled'));
    } catch (err) {
      disable.error = errorText(err);
    }
  }

  // ---- sessions ----
  let sessions = $state([]);
  async function loadSessions() {
    try {
      sessions = await api.get('/profile/sessions');
    } catch {
      sessions = [];
    }
  }
  loadSessions();
  async function revoke(s) {
    try {
      await api.del('/profile/sessions/' + s.id);
      toast(t('profile.session_revoked'));
      loadSessions();
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }

  // ---- devices that skip the code ----
  let devices = $state([]);
  async function loadDevices() {
    try {
      devices = await api.get('/profile/devices');
    } catch {
      devices = [];
    }
  }
  loadDevices();
  async function untrust(d) {
    try {
      await api.del('/profile/devices/' + d.id);
      toast(t('profile.device_removed'));
      loadDevices();
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }
  function device(ua) {
    if (!ua) return '—';
    const browser = /Firefox\//.test(ua) ? 'Firefox' : /Edg\//.test(ua) ? 'Edge' : /Chrome\//.test(ua) ? 'Chrome' : /Safari\//.test(ua) ? 'Safari' : /curl/.test(ua) ? 'curl' : '';
    const os = /Android/.test(ua) ? 'Android' : /iPhone|iPad/.test(ua) ? 'iOS' : /Windows/.test(ua) ? 'Windows' : /Mac OS/.test(ua) ? 'macOS' : /Linux/.test(ua) ? 'Linux' : '';
    return [browser, os].filter(Boolean).join(', ') || ua.slice(0, 40);
  }
  const isMobile = (ua) => /Android|iPhone|iPad|Mobile/.test(ua || '');
</script>

<div class="page narrow">
  <section class="panel">
    <div class="panel-head"><h2>{t('profile.account')}</h2></div>
    <div class="panel-body grid2">
      <div>
        <div class="muted small">{t('users.col.login')}</div>
        <strong>{user?.login}</strong>
      </div>
      <div>
        <div class="muted small">{t('users.col.role')}</div>
        <strong>{t('users.role.' + user?.role)}</strong>
      </div>
    </div>
    <form class="panel-body form info" onsubmit={saveInfo}>
      <UserFields bind:form={info} own />
      {#if infoError}<p class="error" role="alert">{infoError}</p>{/if}
      <div><button class="btn primary" disabled={infoBusy}>{t('save')}</button></div>
    </form>
  </section>

  <section class="panel">
    <div class="panel-head"><h2>{t('profile.appearance')}</h2></div>
    <div class="panel-body rows">
      <div class="row">
        <span>{t('lang.label')}</span>
        <div class="segmented" role="group" aria-label={t('lang.label')}>
          <button aria-pressed={i18n.lang === 'uk'} onclick={() => changeLang('uk')}>Українська</button>
          <button aria-pressed={i18n.lang === 'en'} onclick={() => changeLang('en')}>English</button>
        </div>
      </div>
      <div class="row">
        <span>{t('theme.label')}</span>
        <div class="segmented" role="group" aria-label={t('theme.label')}>
          {#each ['auto', 'light', 'dark'] as m}
            <button aria-pressed={theme.mode === m} onclick={() => setTheme(m)}>{t('theme.' + m)}</button>
          {/each}
        </div>
      </div>
      {#if touch}
        <div class="row">
          <div class="lock-text">
            <strong>{t('lock.setting')}</strong>
            <div class="muted small">{t('lock.hint')}</div>
          </div>
          <div class="segmented" role="group" aria-label={t('lock.setting')}>
            <button aria-pressed={lock.enabled} onclick={() => setLock(true)}>{t('lock.on')}</button>
            <button aria-pressed={!lock.enabled} onclick={() => setLock(false)}>{t('lock.off')}</button>
          </div>
        </div>
      {/if}
      {#if !user?.guest}
        <div class="row">
          <span>{t('menu.title')}</span>
          <button class="btn sm" onclick={() => (prefs.editing = true)}>{t('menu.edit')}</button>
        </div>
      {/if}
    </div>
  </section>

  <section class="panel">
    <div class="panel-head"><h2>{t('profile.2fa')}</h2></div>
    <div class="panel-body tfa">
      {#if user?.totp_enabled}
        <ShieldCheck size={28} class="tfa-on" aria-hidden="true" />
        <p>{t('profile.2fa_on')}</p>
        <button class="btn danger" onclick={() => (disable = { open: true, password: '', error: '' })}>{t('profile.2fa_disable')}</button>
      {:else}
        <ShieldOff size={28} class="tfa-off" aria-hidden="true" />
        <p>{t('profile.2fa_off')}</p>
        <button class="btn primary" onclick={startTOTP}>{t('profile.2fa_enable')}</button>
      {/if}
    </div>
  </section>

  <section class="panel">
    <div class="panel-head"><h2>{t('nav.notices')}</h2></div>
    <div class="panel-body rows">
      <div class="row"><span>{t('map.notices')}</span><a class="btn" href="/notices" use:link>{t('ntc.all')}</a></div>
    </div>
  </section>
  {#if session.user?.role === 'admin' && !session.user?.impersonator}<ApiTokens />{/if}

  <section class="panel">
    <div class="panel-head"><h2>{t('profile.password')}</h2></div>
    <form class="panel-body form" onsubmit={changePassword}>
      <input type="text" autocomplete="username" value={user?.login} hidden readonly />
      <label class="field">
        <span>{t('profile.current')}</span>
        <input type="password" bind:value={pw.current} autocomplete="current-password" required />
      </label>
      <label class="field">
        <span>{t('profile.new')}</span>
        <input type="password" bind:value={pw.new} autocomplete="new-password" minlength="10" required />
        <span class="hint">{t('profile.new_hint')}</span>
      </label>
      {#if pwError}<p class="error" role="alert">{pwError}</p>{/if}
      <div><button class="btn primary" disabled={pwBusy}>{t('profile.change_password')}</button></div>
    </form>
  </section>

  <section class="panel">
    <div class="panel-head"><h2>{t('profile.sessions')}</h2></div>
    <ul class="sessions">
      {#each sessions as s (s.id)}
        <li>
          {#if isMobile(s.user_agent)}<Smartphone size={20} aria-hidden="true" />{:else}<Monitor size={20} aria-hidden="true" />{/if}
          <div class="s-main">
            <strong>{device(s.user_agent)}</strong>
            <div class="muted small">{s.ip}, {t('profile.session_seen', { v: relative(s.last_seen_at) })}</div>
          </div>
          {#if s.current}
            <span class="current">{t('profile.session_current')}</span>
          {:else}
            <button class="btn sm" onclick={() => revoke(s)}>{t('profile.session_revoke')}</button>
          {/if}
        </li>
      {/each}
    </ul>
  </section>

  {#if user?.totp_enabled && devices.length}
    <section class="panel">
      <div class="panel-head"><h2>{t('profile.devices')}</h2></div>
      <p class="panel-body muted small">{t('profile.devices_hint')}</p>
      <ul class="sessions">
        {#each devices as d (d.id)}
          <li>
            {#if isMobile(d.user_agent)}<Smartphone size={20} aria-hidden="true" />{:else}<Monitor size={20} aria-hidden="true" />{/if}
            <div class="s-main">
              <strong>{device(d.user_agent)}</strong>
              <div class="muted small">{d.ip}, {t('profile.device_until', { v: new Date(d.expires_at * 1000).toLocaleDateString(i18n.lang === 'uk' ? 'uk-UA' : 'en-GB') })}</div>
            </div>
            <button class="btn sm" onclick={() => untrust(d)}>{t('profile.device_remove')}</button>
          </li>
        {/each}
      </ul>
    </section>
  {/if}
</div>

<Dialog bind:open={setup.open} title={t('profile.2fa_enable')}>
  <p class="muted">{t('profile.2fa_scan')}</p>
  {#if setup.qr}<img class="qr" src={setup.qr} alt="QR" width="220" height="220" />{/if}
  <details>
    <summary class="small">{t('profile.2fa_secret')}</summary>
    <code class="key">{setup.secret}</code>
  </details>
  <form id="totp-form" onsubmit={enableTOTP} class="form">
    <label class="field">
      <span>{t('profile.2fa_code')}</span>
      <input bind:value={setup.code} inputmode="numeric" autocomplete="one-time-code" maxlength="7" required />
    </label>
    {#if setup.error}<p class="error" role="alert">{setup.error}</p>{/if}
  </form>
  {#snippet actions()}
    <button class="btn" onclick={() => (setup.open = false)}>{t('cancel')}</button>
    <button class="btn primary" form="totp-form">{t('profile.2fa_enable')}</button>
  {/snippet}
</Dialog>

<Dialog bind:open={disable.open} title={t('profile.2fa_disable')}>
  <form id="totp-off" onsubmit={disableTOTP} class="form">
    <p class="muted">{t('profile.2fa_disable_hint')}</p>
    <label class="field">
      <span>{t('login.password')}</span>
      <input type="password" bind:value={disable.password} autocomplete="current-password" required />
    </label>
    {#if disable.error}<p class="error" role="alert">{disable.error}</p>{/if}
  </form>
  {#snippet actions()}
    <button class="btn" onclick={() => (disable.open = false)}>{t('cancel')}</button>
    <button class="btn danger" form="totp-off">{t('profile.2fa_disable')}</button>
  {/snippet}
</Dialog>

<style>
  .narrow {
    max-width: 760px;
  }
  .info {
    padding-top: 0;
  }
  .grid2 {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 1rem;
  }
  .rows {
    display: grid;
    gap: 0.9rem;
  }
  .row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 1rem;
    flex-wrap: wrap;
  }
  .row > span,
  .lock-text strong {
    font-weight: 500;
  }
  .lock-text {
    flex: 1 1 14rem;
  }
  .tfa {
    display: grid;
    grid-template-columns: auto minmax(0, 1fr) auto;
    align-items: center;
    gap: 1rem;
  }
  .tfa :global(.tfa-on) {
    color: var(--good-text);
  }
  .tfa :global(.tfa-off) {
    color: var(--warn-text);
  }
  .form {
    display: grid;
    gap: 0.9rem;
  }
  .error {
    color: var(--crit-text);
    font-size: 0.875rem;
  }
  .qr {
    justify-self: center;
    border-radius: var(--r-md);
    border: 1px solid var(--line);
  }
  .key {
    display: block;
    margin-top: 0.4rem;
    padding: 0.5rem 0.65rem;
    background: var(--surface-2);
    border-radius: var(--r-sm);
    word-break: break-all;
    font-size: 0.9rem;
    letter-spacing: 0.06em;
  }
  summary {
    cursor: pointer;
    color: var(--brand);
  }
  .sessions {
    list-style: none;
    margin: 0;
    padding: 0;
  }
  .sessions li {
    display: flex;
    align-items: center;
    gap: 0.85rem;
    padding: 0.8rem 1.1rem;
    color: var(--ink-2);
  }
  .sessions li + li {
    border-top: 1px solid var(--line);
  }
  .s-main {
    flex: 1;
    min-width: 0;
    color: var(--ink);
  }
  .current {
    font-size: 0.8125rem;
    font-weight: 500;
    color: var(--good-text);
  }
  @media (max-width: 600px) {
    .tfa {
      grid-template-columns: auto minmax(0, 1fr);
    }
    .tfa .btn {
      grid-column: 1 / -1;
    }
  }
</style>
