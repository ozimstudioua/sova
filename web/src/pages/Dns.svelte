<script>
  import { onDestroy } from 'svelte';
  import { Plus, Server, LoaderCircle } from '@lucide/svelte';
  import Dialog from '../components/Dialog.svelte';
  import Zone from './Zone.svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { route, link, navigate } from '../lib/router.svelte.js';
  import { session } from '../lib/session.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import { toAsciiHost } from '../lib/idn.js';

  const zoneId = $derived(Number((route.path.match(/^\/dns\/(\d+)/) || [])[1]) || null);
  const isAdmin = $derived(session.user?.role === 'admin');

  let data = $state(null);
  let error = $state(null);
  let installing = $state(false);

  async function load() {
    try {
      data = await api.get('/dns');
      const active = await api.get('/tasks?active=1&limit=20');
      installing = active.some((x) => x.kind === 'dns.install');
      error = null;
    } catch (e) {
      error = e;
    }
  }
  $effect(() => {
    if (!zoneId) load();
  });
  const timer = setInterval(() => {
    if (!document.hidden && !zoneId && (installing || data?.zones.some((z) => z.status === 'pending' || z.status === 'deleting'))) load();
  }, 3000);
  onDestroy(() => clearInterval(timer));

  async function install() {
    try {
      await api.post('/dns/install');
      installing = true;
      toast(t('dns.installing'));
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }

  // ---- create zone ----
  let open = $state(false);
  let name = $state('');
  let mode = $state('template');
  let formError = $state('');
  let busy = $state(false);
  async function create(e) {
    e.preventDefault();
    busy = true;
    formError = '';
    try {
      const res = await api.post('/dns/zones', { name: toAsciiHost(name), template: mode === 'template' });
      if (mode === 'import') sessionStorage.setItem('sova.zoneImport', String(res.id));
      open = false;
      navigate('/dns/' + res.id);
    } catch (err) {
      formError = errorText(err);
    } finally {
      busy = false;
    }
  }

  // ---- settings ----
  let set = $state(null);
  let setError = $state('');
  function editSettings() {
    const s = data.settings;
    set = { ip4: s.ip4, ip6: s.ip6, nameservers: s.nameservers.join('\n'), secondaries: s.secondaries.join('\n') };
    setError = '';
  }
  async function saveSettings(e) {
    e.preventDefault();
    setError = '';
    const lines = (v) => v.split(/[\s,]+/).filter(Boolean);
    try {
      await api.put('/dns/settings', {
        ip4: set.ip4,
        ip6: set.ip6,
        nameservers: lines(set.nameservers).map(toAsciiHost),
        secondaries: lines(set.secondaries),
      });
      toast(t('saved'));
      set = null;
      load();
    } catch (err) {
      setError = errorText(err);
    }
  }
</script>

{#if zoneId}
  {#key zoneId}
    <Zone id={zoneId} />
  {/key}
{:else}
  <div class="page">
    <div class="page-head">
      <p>{t('dns.intro')}</p>
      {#if data?.status.installed}
        <button class="btn primary" onclick={() => ((name = ''), (mode = 'template'), (formError = ''), (open = true))}>
          <Plus size={17} aria-hidden="true" />{t('dns.create')}
        </button>
      {/if}
    </div>
    {#if error}<div class="callout crit" role="alert">{errorText(error)}</div>{/if}

    {#if data && !data.status.installed}
      <section class="panel panel-body enable">
        <Server size={28} aria-hidden="true" />
        <div class="stack">
          <h2>{t('dns.off_title')}</h2>
          <p class="muted">{t('dns.off_text')}</p>
          {#if installing}
            <span class="muted busy"><LoaderCircle size={16} class="spin" aria-hidden="true" />{t('dns.installing')}</span>
          {:else if isAdmin}
            <div><button class="btn primary" onclick={install}>{t('dns.enable')}</button></div>
          {:else}
            <p class="small muted">{t('dns.ask_admin')}</p>
          {/if}
        </div>
      </section>
    {:else if data}
      {#if data.status.installed && !data.status.active}
        <div class="callout crit" role="alert">{t('dns.down')}</div>
      {/if}
      {#if data.zones.length === 0}
        <div class="panel panel-body muted">{t('dns.empty')}</div>
      {:else}
        <div class="panel">
          <table class="table">
            <thead>
              <tr>
                <th>{t('dns.col.zone')}</th>
                <th>{t('sites.col.status')}</th>
                <th>{t('dns.col.records')}</th>
              </tr>
            </thead>
            <tbody>
              {#each data.zones as z (z.id)}
                <tr>
                  <td><a class="name" href="/dns/{z.id}" use:link>{z.name}</a></td>
                  <td data-label={t('sites.col.status')}><span class="st {z.status}">{t('dns.status.' + z.status)}</span></td>
                  <td data-label={t('dns.col.records')} class="num">{z.records}</td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      {/if}

      {#if isAdmin && data.settings}
        <section class="panel">
          <div class="panel-head">
            <h2>{t('dns.settings')}</h2>
            {#if !set}<button class="btn sm" onclick={editSettings}>{t('edit')}</button>{/if}
          </div>
          {#if set}
            <form class="panel-body form" onsubmit={saveSettings}>
              <div class="grid2">
                <label class="field"><span>{t('dns.ip4')}</span><input bind:value={set.ip4} inputmode="decimal" spellcheck="false" /></label>
                <label class="field"><span>{t('dns.ip6')}</span><input bind:value={set.ip6} spellcheck="false" /></label>
              </div>
              <span class="hint muted small">{t('dns.ip_hint')}</span>
              <label class="field">
                <span>{t('dns.nameservers')}</span>
                <textarea rows="2" bind:value={set.nameservers} spellcheck="false" autocapitalize="none"></textarea>
                <span class="hint">{t('dns.nameservers_hint')}</span>
              </label>
              <label class="field">
                <span>{t('dns.secondaries')}</span>
                <textarea rows="2" bind:value={set.secondaries} spellcheck="false"></textarea>
                <span class="hint">{t('dns.secondaries_hint')}</span>
              </label>
              {#if setError}<p class="error" role="alert">{setError}</p>{/if}
              <div class="row">
                <button class="btn primary">{t('save')}</button>
                <button type="button" class="btn" onclick={() => (set = null)}>{t('cancel')}</button>
              </div>
            </form>
          {:else}
            <dl class="kv">
              <div><dt>{t('dns.ip4')}</dt><dd>{data.settings.ip4 || '—'}</dd></div>
              <div><dt>{t('dns.ip6')}</dt><dd>{data.settings.ip6 || '—'}</dd></div>
              <div><dt>{t('dns.nameservers')}</dt><dd>{data.settings.nameservers.join(', ') || t('dns.ns_in_zone')}</dd></div>
              <div><dt>{t('dns.secondaries')}</dt><dd>{data.settings.secondaries.join(', ') || '—'}</dd></div>
            </dl>
          {/if}
        </section>
      {/if}
    {:else if !error}
      <p class="muted">{t('loading')}</p>
    {/if}
  </div>
{/if}

<Dialog bind:open title={t('dns.create')}>
  <form id="zone-create" class="form" onsubmit={create}>
    <label class="field">
      <span>{t('site.domain')}</span>
      <input bind:value={name} required placeholder="example.com" autocapitalize="none" spellcheck="false" inputmode="url" />
    </label>
    <label class="field">
      <span>{t('dns.mode')}</span>
      <select bind:value={mode}>
        {#each ['template', 'import', 'empty'] as m}<option value={m}>{t('dns.mode.' + m)}</option>{/each}
      </select>
    </label>
    {#if formError}<p class="error" role="alert">{formError}</p>{/if}
  </form>
  {#snippet actions()}
    <button class="btn" onclick={() => (open = false)}>{t('cancel')}</button>
    <button class="btn primary" form="zone-create" disabled={busy || !name.trim()}>{t('dns.create')}</button>
  {/snippet}
</Dialog>

<style>
  .enable {
    display: flex;
    gap: 1rem;
    align-items: flex-start;
    color: var(--brand);
  }
  .enable .stack {
    color: var(--ink);
  }
  .stack {
    display: grid;
    gap: 0.5rem;
  }
  .busy {
    display: inline-flex;
    gap: 0.4rem;
    align-items: center;
  }
  .busy :global(.spin) {
    animation: spin 1s linear infinite;
  }
  @keyframes spin {
    to {
      transform: rotate(360deg);
    }
  }
  .name {
    font-weight: 600;
    color: var(--ink);
    text-decoration: none;
    overflow-wrap: anywhere;
  }
  .name:hover {
    color: var(--brand);
    text-decoration: underline;
  }
  .st {
    font-weight: 500;
  }
  .st.active {
    color: var(--good-text);
  }
  .st.error {
    color: var(--crit-text);
  }
  .st.pending,
  .st.deleting {
    color: var(--warn-text);
  }
  .form {
    display: grid;
    gap: 1rem;
  }
  .grid2 {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 1rem;
  }
  .row {
    display: flex;
    gap: 0.5rem;
  }
  .kv {
    margin: 0;
    padding: 0.4rem 0;
  }
  .kv div {
    display: grid;
    grid-template-columns: 14rem minmax(0, 1fr);
    gap: 0.75rem;
    padding: 0.4rem 1.1rem;
  }
  .kv dt {
    color: var(--ink-3);
    font-size: 0.875rem;
  }
  .kv dd {
    margin: 0;
    overflow-wrap: anywhere;
  }
  .check {
    display: flex;
    gap: 0.6rem;
    align-items: flex-start;
  }
  .check input {
    width: 18px;
    height: 18px;
    min-height: 18px;
    margin-top: 2px;
    accent-color: var(--brand);
  }
  .block {
    display: block;
  }
  .error {
    color: var(--crit-text);
    font-size: 0.875rem;
  }
  @media (max-width: 720px) {
    .grid2,
    .kv div {
      grid-template-columns: minmax(0, 1fr);
    }
    .kv div {
      gap: 0.1rem;
    }
  }
</style>
