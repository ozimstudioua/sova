<script>
  import { onDestroy } from 'svelte';
  import { ShieldCheck, ShieldOff, LoaderCircle, CircleAlert, Copy, RefreshCw, Upload, Trash2 } from '@lucide/svelte';
  import Dialog from './Dialog.svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import { dateTime } from '../lib/format.js';

  let { site, onchange } = $props();

  let data = $state(null);
  let error = $state(null);
  async function load() {
    try {
      data = await api.get(`/sites/${site.id}/ssl`);
      error = null;
    } catch (e) {
      error = e;
    }
  }
  load();

  const cert = $derived(data?.certificate);
  const installed = $derived(cert && cert.not_after > 0 && cert.status !== 'removing');
  const busy = $derived(cert && (cert.status === 'pending' || cert.status === 'removing'));
  const daysLeft = $derived(installed ? Math.floor((cert.not_after * 1000 - Date.now()) / 86400000) : 0);

  const timer = setInterval(() => {
    if (!document.hidden && busy) load().then(() => !busy && onchange?.());
  }, 2000);
  onDestroy(() => clearInterval(timer));

  // ---- Let's Encrypt ----
  let leOpen = $state(false);
  let leNames = $state({});
  let wildcard = $state(false);
  let challenge = $state('http');
  let leError = $state('');
  let sending = $state(false);

  function openLE() {
    leNames = Object.fromEntries(data.names.map((n) => [n, true]));
    wildcard = false;
    challenge = 'http';
    leError = '';
    leOpen = true;
  }
  $effect(() => {
    if (wildcard) challenge = 'dns';
  });
  const chosen = $derived.by(() => {
    if (!data) return [];
    const list = data.names.filter((n) => leNames[n]);
    if (wildcard) {
      // *.domain covers www and any subdomain alias of the main name.
      const base = site.domain;
      return [base, '*.' + base, ...list.filter((n) => n !== base && !n.endsWith('.' + base))];
    }
    return list;
  });

  async function requestLE(e) {
    e.preventDefault();
    sending = true;
    leError = '';
    try {
      await api.post(`/sites/${site.id}/ssl/letsencrypt`, { names: chosen, challenge });
      leOpen = false;
      await load();
    } catch (err) {
      leError = errorText(err);
    } finally {
      sending = false;
    }
  }

  async function dnsContinue() {
    try {
      await api.post(`/sites/${site.id}/ssl/dns-continue`);
      await load();
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }

  // ---- own certificate ----
  let upOpen = $state(false);
  let up = $state({ cert: '', key: '' });
  let upError = $state('');
  async function upload(e) {
    e.preventDefault();
    sending = true;
    upError = '';
    try {
      await api.post(`/sites/${site.id}/ssl/custom`, up);
      upOpen = false;
      up = { cert: '', key: '' };
      toast(t('ssl.uploaded'));
      await load();
      onchange?.();
    } catch (err) {
      upError = errorText(err);
    } finally {
      sending = false;
    }
  }
  async function readFile(e, field) {
    const f = e.currentTarget.files?.[0];
    if (f && f.size < 256 * 1024) up[field] = await f.text();
  }

  // ---- options ----
  async function setOption(patch) {
    try {
      await api.patch(`/sites/${site.id}/ssl`, patch);
      toast(t('site.saved'));
      await load();
      onchange?.();
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }

  async function cancelRequest() {
    try {
      await api.del(`/sites/${site.id}/ssl?request=1`);
      await load();
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }

  let delOpen = $state(false);
  async function remove() {
    try {
      await api.del(`/sites/${site.id}/ssl`);
      delOpen = false;
      await load();
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }

  async function copy(text) {
    try {
      await navigator.clipboard.writeText(text);
      toast(t('copied'));
    } catch {
      /* clipboard needs a secure context */
    }
  }
</script>

{#if error}
  <div class="callout crit" role="alert">{errorText(error)}</div>
{:else if data}
  {#if cert?.status === 'pending'}
    <div class="callout" role="status">
      <LoaderCircle size={18} class="spin" aria-hidden="true" />
      <span>{t('ssl.pending')}</span>
    </div>
  {:else if cert?.status === 'removing'}
    <div class="callout" role="status">
      <LoaderCircle size={18} class="spin" aria-hidden="true" />
      <span>{t('ssl.removing')}</span>
    </div>
  {:else if cert?.status === 'error'}
    <div class="callout crit" role="alert">
      <CircleAlert size={18} aria-hidden="true" />
      <div class="stack">
        <strong>{installed ? t('ssl.renew_failed') : t('ssl.failed')}</strong>
        <span>{cert.error}</span>
      </div>
    </div>
  {/if}

  {#if cert?.status === 'awaiting_dns'}
    <section class="panel">
      <div class="panel-head"><h2>{t('ssl.dns_title')}</h2></div>
      <div class="panel-body stack">
        <p>{t('ssl.dns_text')}</p>
        <div class="records">
          {#each cert.dns_records as r}
            <div class="record">
              <div>
                <span class="label">{t('ssl.dns_name')}</span>
                <code>{r.name}</code>
                <button class="btn ghost sm icon" onclick={() => copy(r.name)} aria-label="{t('copy')}: {r.name}"><Copy size={14} aria-hidden="true" /></button>
              </div>
              <div>
                <span class="label">TXT</span>
                <code>{r.value}</code>
                <button class="btn ghost sm icon" onclick={() => copy(r.value)} aria-label="{t('copy')}: {r.value}"><Copy size={14} aria-hidden="true" /></button>
              </div>
            </div>
          {/each}
        </div>
        {#if cert.error}<p class="error" role="alert">{cert.error}</p>{/if}
        <div class="row">
          <button class="btn primary" onclick={dnsContinue}><RefreshCw size={16} aria-hidden="true" />{t('ssl.dns_continue')}</button>
          <button class="btn" onclick={cancelRequest}>{t('ssl.cancel_request')}</button>
          <span class="muted small">{t('ssl.dns_wait')}</span>
        </div>
      </div>
    </section>
  {/if}

  <section class="panel">
    <div class="state">
      <span class="badge" class:on={installed}>
        {#if installed}<ShieldCheck size={26} aria-hidden="true" />{:else}<ShieldOff size={26} aria-hidden="true" />{/if}
      </span>
      <div class="stack grow">
        {#if installed}
          <strong class="big">{t('ssl.on')}</strong>
          <span class="muted">
            {cert.kind === 'letsencrypt' ? "Let's Encrypt" : cert.issuer || t('ssl.custom')}, {t('ssl.valid_until', { date: dateTime(cert.not_after) })}
            <span class:warn={daysLeft < 14}>({t('ssl.days_left', { n: daysLeft })})</span>
          </span>
          <span class="small names">{cert.cert_names.join(', ')}</span>
        {:else}
          <strong class="big">{t('ssl.off')}</strong>
          <span class="muted">{t('ssl.off_text')}</span>
        {/if}
      </div>
    </div>
    <div class="actions-row">
      <button class="btn primary" onclick={openLE} disabled={busy || cert?.status === 'awaiting_dns'}>
        <ShieldCheck size={16} aria-hidden="true" />{installed ? t('ssl.reissue') : t('ssl.get_le')}
      </button>
      <button class="btn" onclick={() => ((upError = ''), (upOpen = true))} disabled={busy}>
        <Upload size={16} aria-hidden="true" />{t('ssl.upload')}
      </button>
      {#if cert}
        <button class="btn danger" onclick={() => (delOpen = true)} disabled={busy}>
          <Trash2 size={16} aria-hidden="true" />{installed ? t('ssl.remove') : t('ssl.cancel_request')}
        </button>
      {/if}
    </div>
  </section>

  {#if installed}
    <section class="panel panel-body stack">
      <label class="check">
        <input type="checkbox" checked={data.force_https} disabled={busy} onchange={(e) => setOption({ force_https: e.currentTarget.checked })} />
        <span>{t('ssl.force')}<span class="muted small block">{t('ssl.force_hint')}</span></span>
      </label>
      <label class="check">
        <input type="checkbox" checked={data.hsts} disabled={busy} onchange={(e) => setOption({ hsts: e.currentTarget.checked })} />
        <span>{t('ssl.hsts')}<span class="muted small block">{t('ssl.hsts_hint')}</span></span>
      </label>
      {#if cert.kind === 'letsencrypt'}
        <label class="check">
          <input type="checkbox" checked={cert.auto_renew} onchange={(e) => setOption({ auto_renew: e.currentTarget.checked })} />
          <span>
            {t('ssl.auto_renew')}
            <span class="muted small block">{cert.challenge === 'dns' && !data.dns_local ? t('ssl.auto_renew_dns') : t('ssl.auto_renew_hint')}</span>
          </span>
        </label>
      {/if}
    </section>
  {/if}
{:else}
  <p class="muted">{t('loading')}</p>
{/if}

<Dialog bind:open={leOpen} title={t('ssl.get_le')}>
  <form id="le-form" class="form" onsubmit={requestLE}>
    <fieldset>
      <legend>{t('ssl.names')}</legend>
      {#each data?.names || [] as n}
        <label class="check">
          <input type="checkbox" bind:checked={leNames[n]} disabled={wildcard && (n === site.domain || n.endsWith('.' + site.domain))} />
          <span class="mono">{n}</span>
        </label>
      {/each}
      <label class="check">
        <input type="checkbox" bind:checked={wildcard} />
        <span>{t('ssl.wildcard', { d: site.domain })}<span class="muted small block">{t('ssl.wildcard_hint')}</span></span>
      </label>
    </fieldset>
    <fieldset>
      <legend>{t('ssl.challenge')}</legend>
      <label class="check">
        <input type="radio" name="ch" value="http" bind:group={challenge} disabled={wildcard} />
        <span>{t('ssl.challenge_http')}<span class="muted small block">{t('ssl.challenge_http_hint')}</span></span>
      </label>
      <label class="check">
        <input type="radio" name="ch" value="dns" bind:group={challenge} />
        <span>{t('ssl.challenge_dns')}<span class="muted small block">{data?.dns_local ? t('ssl.challenge_dns_local') : t('ssl.challenge_dns_hint')}</span></span>
      </label>
    </fieldset>
    {#if leError}<p class="error" role="alert">{leError}</p>{/if}
  </form>
  {#snippet actions()}
    <button class="btn" onclick={() => (leOpen = false)}>{t('cancel')}</button>
    <button class="btn primary" form="le-form" disabled={sending || chosen.length === 0}>{t('ssl.request')}</button>
  {/snippet}
</Dialog>

<Dialog bind:open={upOpen} title={t('ssl.upload')}>
  <form id="up-form" class="form" onsubmit={upload}>
    <label class="field">
      <span>{t('ssl.cert_pem')}</span>
      <textarea rows="6" bind:value={up.cert} spellcheck="false" placeholder="-----BEGIN CERTIFICATE-----" required></textarea>
      <input type="file" accept=".pem,.crt,.cer,.txt" onchange={(e) => readFile(e, 'cert')} aria-label={t('ssl.cert_pem')} />
      <span class="hint">{t('ssl.cert_pem_hint')}</span>
    </label>
    <label class="field">
      <span>{t('ssl.key_pem')}</span>
      <textarea rows="6" bind:value={up.key} spellcheck="false" placeholder="-----BEGIN PRIVATE KEY-----" required></textarea>
      <input type="file" accept=".pem,.key,.txt" onchange={(e) => readFile(e, 'key')} aria-label={t('ssl.key_pem')} />
      <span class="hint">{t('ssl.key_pem_hint')}</span>
    </label>
    {#if upError}<p class="error" role="alert">{upError}</p>{/if}
  </form>
  {#snippet actions()}
    <button class="btn" onclick={() => (upOpen = false)}>{t('cancel')}</button>
    <button class="btn primary" form="up-form" disabled={sending}>{t('ssl.install')}</button>
  {/snippet}
</Dialog>

<Dialog bind:open={delOpen} title={installed ? t('ssl.remove') : t('ssl.cancel_request')}>
  <p>{installed ? t('ssl.remove_confirm') : t('ssl.cancel_confirm')}</p>
  {#snippet actions()}
    <button class="btn" onclick={() => (delOpen = false)}>{t('cancel')}</button>
    <button class="btn danger" onclick={installed ? remove : () => cancelRequest().then(() => (delOpen = false))}>{installed ? t('ssl.remove') : t('ssl.cancel_request')}</button>
  {/snippet}
</Dialog>

<style>
  .stack {
    display: grid;
    gap: 0.35rem;
    min-width: 0;
  }
  .grow {
    flex: 1;
  }
  .state {
    display: flex;
    gap: 1rem;
    align-items: center;
    padding: 1.1rem;
  }
  .badge {
    flex: none;
    display: grid;
    place-items: center;
    width: 52px;
    height: 52px;
    border-radius: 50%;
    background: var(--surface-2);
    color: var(--ink-3);
  }
  .badge.on {
    background: color-mix(in srgb, var(--good) 14%, transparent);
    color: var(--good-text);
  }
  .big {
    font-size: 1.1rem;
  }
  .names {
    color: var(--ink-2);
    overflow-wrap: anywhere;
  }
  .warn {
    color: var(--warn-text);
    font-weight: 500;
  }
  .actions-row {
    display: flex;
    flex-wrap: wrap;
    gap: 0.5rem;
    padding: 0 1.1rem 1.1rem;
  }
  .row {
    display: flex;
    gap: 0.75rem;
    align-items: center;
    flex-wrap: wrap;
  }
  .records {
    display: grid;
    gap: 0.6rem;
  }
  .record {
    display: grid;
    gap: 0.3rem;
    padding: 0.7rem 0.8rem;
    border: 1px solid var(--line);
    border-radius: var(--r-md);
    background: var(--surface-2);
  }
  .record div {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    min-width: 0;
  }
  .label {
    flex: none;
    width: 3.5rem;
    color: var(--ink-3);
    font-size: 0.8125rem;
  }
  code,
  .mono {
    font-family: ui-monospace, 'SF Mono', Menlo, Consolas, monospace;
    font-size: 0.8125rem;
    overflow-wrap: anywhere;
  }
  .form {
    display: grid;
    gap: 1rem;
  }
  fieldset {
    border: 0;
    padding: 0;
    margin: 0;
    display: grid;
    gap: 0.55rem;
  }
  legend {
    padding: 0;
    margin-bottom: 0.4rem;
    font-size: 0.875rem;
    font-weight: 500;
    color: var(--ink-2);
  }
  .check {
    display: flex;
    gap: 0.6rem;
    align-items: flex-start;
    cursor: pointer;
  }
  .check input {
    width: 18px;
    height: 18px;
    min-height: 18px;
    margin-top: 2px;
    flex: none;
    accent-color: var(--brand);
  }
  .block {
    display: block;
  }
  .error {
    color: var(--crit-text);
    font-size: 0.875rem;
  }
  input[type='file'] {
    min-height: 0;
    border: 0;
    padding: 0;
    font-size: 0.8125rem;
  }
  .callout :global(.spin) {
    animation: spin 1s linear infinite;
    color: var(--brand);
    flex: none;
  }
  @keyframes spin {
    to {
      transform: rotate(360deg);
    }
  }
</style>
