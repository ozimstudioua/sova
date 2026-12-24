<script>
  import { untrack } from 'svelte';
  import { Send, ExternalLink, LoaderCircle } from '@lucide/svelte';
  import { confirmAction } from './Confirm.svelte';
  import { relays, relayOf } from '../lib/relays.js';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { toast } from '../lib/toast.svelte.js';

  // The panel's letters through SendPulse, SMTP2GO and the like, on a server
  // without the panel's mail server.
  let { data, onsaved } = $props();

  const saved = $derived(data.settings?.relay);
  const name = $derived(relays.find((r) => r.id === relayOf(saved?.host))?.name);
  // "SOVA <noreply@example.com>" → the address alone.
  const bare = (s) => (s || '').match(/<([^>]+)>/)?.[1] || s || '';

  let form = $state(null);
  let error = $state('');
  let busy = $state(false);
  let to = $state(untrack(() => data.email || ''));
  const svc = $derived(form ? relays.find((r) => r.id === form.service) : null);

  function pick() {
    const r = relays.find((x) => x.id === form.service);
    if (!r) return;
    form.host = r.host;
    form.port = r.port;
    if (r.user) form.user = r.user;
    else if (form.user === 'apikey') form.user = '';
  }
  function edit() {
    const r = saved || {};
    form = { service: relayOf(r.host), host: r.host || '', port: r.port || 2525, user: r.user || '', pass: r.password || '', from: bare(data.settings?.from || data.from) };
    if (!saved) pick();
    error = '';
  }
  async function save(e) {
    e.preventDefault();
    busy = true;
    error = '';
    try {
      const user = form.user.trim();
      await api.put('/mail/sending', { relay: { host: form.host.trim(), port: Number(form.port) || 587, user, password: user ? form.pass : '' }, from: form.from.trim() });
      form = null;
      toast(t('mail.out.saved'));
      await onsaved?.();
    } catch (err) {
      error = errorText(err);
    } finally {
      busy = false;
    }
  }
  async function off() {
    if (!(await confirmAction(t('mail.out.off_confirm'), t('mail.out.off'), true))) return;
    try {
      await api.put('/mail/sending', { relay: null });
      await onsaved?.();
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }
  async function test(e) {
    e.preventDefault();
    busy = true;
    error = '';
    try {
      await api.post('/mail/sending/test', { to: to.trim() });
      toast(t('mail.out.test_sent', { e: to.trim() }));
    } catch (err) {
      error = errorText(err);
    } finally {
      busy = false;
    }
  }
</script>

<section class="panel">
  <div class="panel-head">
    <h2>{t('mail.out.title')}</h2>
    {#if saved && !form}<button class="btn sm" onclick={edit}>{t('edit')}</button>{/if}
  </div>
  <div class="panel-body body">
    {#if form}
      <form class="form" onsubmit={save}>
        <label class="field">
          <span>{t('mail.relay_service')}</span>
          <select bind:value={form.service} onchange={pick}>
            {#each relays as r}<option value={r.id}>{r.name}</option>{/each}
            <option value="other">{t('mail.relay_other')}</option>
          </select>
        </label>
        <div class="steps">
          <p>{t('mail.relay.' + (svc?.id || 'other'))}</p>
          <p class="muted small">{t('mail.relay_common')}</p>
          {#if svc}<a href={svc.url} target="_blank" rel="noopener noreferrer">{t('mail.relay_docs', { n: svc.name })} <ExternalLink size={13} aria-hidden="true" /></a>{/if}
        </div>
        <div class="grid2">
          <label class="field"><span>{t('mail.relay_host')}</span><input bind:value={form.host} required spellcheck="false" autocapitalize="none" /></label>
          <label class="field"><span>{t('db.port')}</span><input type="number" min="1" max="65535" bind:value={form.port} /></label>
          <label class="field"><span>{t('db.user')}</span><input bind:value={form.user} spellcheck="false" autocapitalize="none" autocomplete="off" /></label>
          <label class="field"><span>{t('db.password')}</span><input type="password" bind:value={form.pass} autocomplete="new-password" /></label>
        </div>
        <label class="field">
          <span>{t('mail.out.from')}</span>
          <input type="email" bind:value={form.from} required spellcheck="false" autocapitalize="none" placeholder="noreply@example.com" />
          <span class="hint">{t('mail.out.from_hint')}</span>
        </label>
        {#if error}<p class="error" role="alert">{error}</p>{/if}
        <div class="row">
          <button class="btn primary" disabled={busy}>{#if busy}<LoaderCircle size={15} class="spin" aria-hidden="true" />{/if}{t('mail.out.save')}</button>
          <button type="button" class="btn" onclick={() => (form = null)}>{t('cancel')}</button>
        </div>
      </form>
    {:else if saved}
      <p>{t('mail.out.on', { s: (name ? name + ' · ' : '') + saved.host + ':' + saved.port, f: bare(data.from) })}</p>
      <p class="muted small">{t('mail.out.scope')}</p>
      <form class="row" onsubmit={test}>
        <input type="email" bind:value={to} required aria-label={t('mail.out.test_to')} placeholder={t('mail.out.test_to')} />
        <button class="btn" disabled={busy}>{#if busy}<LoaderCircle size={15} class="spin" aria-hidden="true" />{:else}<Send size={15} aria-hidden="true" />{/if}{t('mail.out.test')}</button>
        <button type="button" class="btn ghost danger-text" onclick={off}>{t('mail.out.off')}</button>
      </form>
      {#if error}<p class="error" role="alert">{error}</p>{/if}
    {:else}
      <p>{t('mail.out.text')}</p>
      <p class="muted small">{t('mail.out.scope')}</p>
      {#if data.port25 === false}<div class="callout warn">{t('mail.out.port25')}</div>{/if}
      <div><button class="btn primary" onclick={edit}><Send size={15} aria-hidden="true" />{t('mail.out.set_up')}</button></div>
    {/if}
  </div>
</section>

<style>
  .form {
    display: grid;
    gap: 1rem;
  }
  .body {
    display: grid;
    gap: 0.8rem;
  }
  .body p {
    margin: 0;
  }
  .steps {
    display: grid;
    gap: 0.5rem;
    padding: 0.8rem 1rem;
    border: 1px solid var(--line);
    border-radius: 10px;
  }
  .steps p {
    white-space: pre-line;
  }
  .grid2 {
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: 0.9rem;
  }
  .row {
    display: flex;
    flex-wrap: wrap;
    gap: 0.6rem;
    align-items: center;
  }
  .row input {
    flex: 0 1 18rem;
  }
  .error {
    color: var(--crit-text);
  }
  @media (max-width: 560px) {
    .grid2 {
      grid-template-columns: 1fr;
    }
  }
</style>
