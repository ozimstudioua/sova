<script>
  // On the server that is copied: keys for backup servers, and what they ask
  // to put back.
  import { Plus, Pencil, KeyRound, Trash2, Copy, RotateCcw, LoaderCircle, X } from '@lucide/svelte';
  import Dialog from './Dialog.svelte';
  import { confirmAction } from './Confirm.svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import { bytes, dateTime, relative } from '../lib/format.js';

  let { part, keys = [], asks = [], reload } = $props();

  let ed = $state(null);
  const common = ['/etc', '/root', '/home', '/opt', '/srv', '/var/www', '/var/spool/cron', '/var/lib/docker/volumes'];
  const lines = (v) => v.split('\n').map((x) => x.trim()).filter(Boolean);
  const openKey = (k) => (ed = { id: k?.id || 0, name: k?.name || '', paths: (k?.paths || []).join('\n'), excludes: (k?.excludes || []).join('\n'), key: '', error: '' });
  async function create(e) {
    e.preventDefault();
    ed.error = '';
    const body = { name: ed.name.trim(), paths: lines(ed.paths), excludes: lines(ed.excludes) };
    try {
      if (ed.id) {
        await api.put('/backups/keys/' + ed.id, body);
        ed = null;
        toast(t('saved'));
      } else ed.key = (await api.post('/backups/keys', body)).key;
      reload();
    } catch (err) {
      ed.error = errorText(err);
    }
  }
  function copy() {
    navigator.clipboard?.writeText(ed.key);
    toast(t('copied'));
  }
  async function act(ask, f) {
    if (ask && !(await confirmAction(ask.text, ask.yes, ask.danger))) return;
    try {
      await f();
    } catch (e) {
      toast(errorText(e), 'error');
    }
    reload();
  }
  const revoke = (k) => act({ text: t('bk.key.revoke_confirm', { n: k.name }), yes: t('bk.key.revoke'), danger: true }, () => api.del('/backups/keys/' + k.id));
  const approve = (a) =>
    act({ text: t(`bk.ask.confirm_${a.kind}`, { n: a.name, d: dateTime(a.made_at) }) + (a.partial && a.kind === 'site' ? ' ' + t('bk.ask.partial') : ''), yes: t('bk.restore'), danger: a.kind !== 'dir' }, async () => {
      await api.post(`/backups/asks/${a.id}/approve`);
      toast(t('bk.ask.allowed'), 'info', 6000);
    });
  const decline = (a) => act(null, () => api.post(`/backups/asks/${a.id}/decline`));
  const what = (a) => (a.kind === 'site' ? t('bk.files') : a.kind === 'mail' ? t('nav.mail') : a.kind === 'dir' ? t('bk.src.folder') : a.engine === 'mysql' ? 'MySQL' : 'PostgreSQL');
</script>

{#if part === 'asks'}
  {#if asks.length}
    <section class="panel">
      <div class="panel-head"><h2>{t('bk.ask.title')}</h2></div>
      <p class="panel-body muted small intro">{t('bk.ask.about')}</p>
      <ul class="rows">
        {#each asks as a (a.id)}
          <li>
            <div class="info">
              <strong>{a.name}</strong> <span class="muted small">{what(a)}</span>
              <span class="muted small block">{t('bk.ask.from', { k: a.from, d: dateTime(a.made_at), s: bytes(a.size) })}</span>
              {#if a.placed}<span class="small block">{t(a.kind === 'dir' ? 'bk.ask.placed' : 'bk.ask.kept')} <code>{a.placed}</code></span>{/if}
              {#if a.error}<span class="bad small block">{a.error}</span>{/if}
            </div>
            {#if a.status === 'waiting'}
              <button class="btn sm primary" onclick={() => approve(a)}><RotateCcw size={14} aria-hidden="true" />{t('bk.restore')}</button>
              <button class="btn sm" onclick={() => decline(a)}><X size={14} aria-hidden="true" />{t('bk.ask.decline')}</button>
            {:else}
              <span class="small st {a.status}">{#if a.status === 'running' || a.status === 'approved'}<LoaderCircle size={14} class="spin" aria-hidden="true" />{/if}{t('bk.offer.st.' + a.status)}</span>
            {/if}
          </li>
        {/each}
      </ul>
    </section>
  {/if}
{:else}
  <section class="panel">
    <div class="panel-head">
      <h2>{t('bk.key.title')}</h2>
      <button class="btn sm" onclick={() => openKey(null)}><Plus size={15} aria-hidden="true" />{t('bk.key.create')}</button>
    </div>
    {#if !keys.length}
      <p class="panel-body muted">{t('bk.key.empty')}</p>
    {:else}
      <ul class="rows">
        {#each keys as k (k.id)}
          <li>
            <KeyRound size={20} aria-hidden="true" />
            <div class="info">
              <strong>{k.name}</strong>
              <span class="muted small block">{k.last_used_at ? t('bk.key.used', { d: relative(k.last_used_at), ip: k.last_ip }) : t('bk.key.unused')}{k.last_copy_at ? ' · ' + t('bk.key.copied', { d: dateTime(k.last_copy_at) }) : ''}</span>
              <span class="muted small block">{t('bk.key.gives')}{k.paths.length ? ', ' + k.paths.join(', ') : ''}{k.excludes.length ? ' · ' + t('bk.key.without', { d: k.excludes.join(', ') }) : ''}</span>
            </div>
            <button class="btn sm ghost icon" onclick={() => openKey(k)} aria-label="{t('edit')}: {k.name}" title={t('edit')}><Pencil size={15} aria-hidden="true" /></button>
            <button class="btn sm ghost icon" onclick={() => revoke(k)} aria-label="{t('bk.key.revoke')}: {k.name}" title={t('bk.key.revoke')}><Trash2 size={15} aria-hidden="true" /></button>
          </li>
        {/each}
      </ul>
    {/if}
  </section>
{/if}

<Dialog open={!!ed} onclose={() => (ed = null)} title={t(ed?.id ? 'bk.key.edit' : 'bk.key.create')}>
  {#if ed?.key}
    <div class="form">
      <p>{t('bk.key.ready')}</p>
      <div class="krow"><code>{ed.key}</code><button type="button" class="btn ghost icon" onclick={copy} aria-label={t('copy')} title={t('copy')}><Copy size={16} aria-hidden="true" /></button></div>
      <p class="muted small">{t('bk.key.once')}</p>
    </div>
  {:else if ed}
    <form id="bkey-form" class="form" onsubmit={create}>
      <p class="muted small">{t('bk.key.about')}</p>
      <label class="field"><span>{t('bk.key.name')}</span><input bind:value={ed.name} required maxlength="80" placeholder={t('bk.key.name_ph')} /></label>
      <label class="field">
        <span>{t('bk.key.paths')}</span>
        <textarea rows="4" bind:value={ed.paths} spellcheck="false" autocapitalize="none" placeholder={'/etc\n/var/www/site/data'}></textarea>
        <span class="hint">{t('bk.key.paths_hint')}</span>
      </label>
      <div class="chips">{#each common as d}<button type="button" class="btn sm" onclick={() => (ed.paths = [...lines(ed.paths), d].join('\n'))} disabled={lines(ed.paths).includes(d)}><Plus size={13} aria-hidden="true" />{d}</button>{/each}</div>
      <label class="field">
        <span>{t('bk.key.excludes')}</span>
        <textarea rows="3" bind:value={ed.excludes} spellcheck="false" autocapitalize="none" placeholder={'/root/.ssh\n*.log'}></textarea>
        <span class="hint">{t('bk.key.excludes_hint')}</span>
      </label>
      {#if ed.error}<p class="bad small" role="alert">{ed.error}</p>{/if}
    </form>
  {/if}
  {#snippet actions()}
    {#if ed?.key}
      <button class="btn primary" onclick={() => (ed = null)}>{t('close')}</button>
    {:else}
      <button class="btn" onclick={() => (ed = null)}>{t('cancel')}</button>
      <button class="btn primary" form="bkey-form">{t(ed?.id ? 'save' : 'bk.key.create')}</button>
    {/if}
  {/snippet}
</Dialog>

<style>
  .intro {
    padding-bottom: 0;
  }
  .rows {
    list-style: none;
    margin: 0;
    padding: 0;
  }
  .rows li {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.75rem;
    padding: 0.75rem 1.1rem;
  }
  .rows li + li {
    border-top: 1px solid var(--line);
  }
  .info {
    flex: 1 1 14rem;
    min-width: 0;
    overflow-wrap: anywhere;
  }
  .block {
    display: block;
  }
  .st {
    display: inline-flex;
    align-items: center;
    gap: 0.35rem;
  }
  .st.done {
    color: var(--good-text);
  }
  .bad,
  .st.failed {
    color: var(--crit-text);
  }
  .form {
    display: grid;
    gap: 1rem;
  }
  .chips {
    display: flex;
    flex-wrap: wrap;
    gap: 0.35rem;
    margin-top: -0.4rem;
  }
  .krow {
    display: flex;
    gap: 0.5rem;
    align-items: flex-start;
  }
  .krow code {
    flex: 1;
    min-width: 0;
    font-family: ui-monospace, 'SF Mono', Menlo, Consolas, monospace;
    font-size: 0.75rem;
    overflow-wrap: anywhere;
    padding: 0.6rem;
    background: var(--surface-2);
    border-radius: 8px;
  }
</style>
