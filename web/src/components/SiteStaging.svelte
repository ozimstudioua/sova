<script>
  import { FlaskConical, LoaderCircle, ArrowRight, ArrowLeft, Copy, ExternalLink, History, Trash2 } from '@lucide/svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import { navigate } from '../lib/router.svelte.js';
  import { confirmAction } from './Confirm.svelte';

  let { site, onhistory, onchange } = $props();

  let data = $state(null);
  let label = $state('test');
  let made = $state(null); // the copy's password, shown once
  let busy = $state(false);
  let error = $state('');
  let pushFiles = $state(true);
  let pushDB = $state(false);
  let refreshFiles = $state(true);
  let refreshDB = $state(true);

  async function load() {
    try {
      data = await api.get(`/sites/${site.id}/staging`);
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }
  load();

  $effect(() => {
    if (!data?.running) return;
    const timer = setInterval(async () => {
      await load();
      if (!data.running) onchange?.();
    }, 3000);
    return () => clearInterval(timer);
  });

  const scheme = (x) => (x?.https ? 'https' : 'http');

  async function create(e) {
    e.preventDefault();
    busy = true;
    error = '';
    try {
      made = await api.post(`/sites/${site.id}/staging`, { label });
      await load();
      onchange?.();
    } catch (err) {
      error = errorText(err);
    } finally {
      busy = false;
    }
  }

  async function sync(push) {
    const files = push ? pushFiles : refreshFiles;
    const db = push ? pushDB : refreshDB;
    if (!files && !db) return;
    const ok = await confirmAction(
      push ? t(db ? 'stg.push_confirm_db' : 'stg.push_confirm_files', { d: data.production.domain }) : t('stg.refresh_confirm', { d: data.copy.domain }),
      push ? t('stg.push') : t('stg.refresh'),
      push,
    );
    if (!ok) return;
    try {
      await api.post(`/sites/${site.id}/staging/sync`, { push, files, db });
      toast(t('stg.queued'));
      await load();
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }

  async function restore(name) {
    const ok = await confirmAction(t('stg.restore_confirm', { d: data.production.domain, n: when(name) }), t('stg.restore'), true);
    if (!ok) return;
    try {
      await api.post(`/sites/${site.id}/staging/restore`, { name });
      toast(t('stg.queued'));
      await load();
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }

  async function remove() {
    const ok = await confirmAction(t('stg.delete_confirm', { d: data.copy.domain }), t('stg.delete'), true);
    if (!ok) return;
    try {
      await api.del(`/sites/${site.id}/staging`);
      toast(t('stg.deleting'));
      if (data.is_copy) navigate('/sites/' + data.production.id);
      else await load();
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }

  // 20261211-143005 → 11.12.2026 14:30
  function when(n) {
    return `${n.slice(6, 8)}.${n.slice(4, 6)}.${n.slice(0, 4)} ${n.slice(9, 11)}:${n.slice(11, 13)}`;
  }
  function copy(v) {
    navigator.clipboard?.writeText(v).then(() => toast(t('copied')));
  }
</script>

{#if data}
  <section class="panel">
    <div class="panel-head">
      <h2><FlaskConical size={18} aria-hidden="true" /> {t('stg.title')}</h2>
    </div>
    <div class="panel-body body">
      {#if data.running}
        <p class="state"><LoaderCircle size={18} class="spin" aria-hidden="true" /> {t('stg.running')} <button class="linkbtn" onclick={onhistory}>{t('site.tab.history')}</button></p>
      {/if}

      {#if !data.copy}
        <p>{t('stg.intro')}</p>
        <ol class="steps muted">
          <li>{t('stg.step1')}</li>
          <li>{t('stg.step2')}</li>
          <li>{t('stg.step3')}</li>
        </ol>
        <form class="create" onsubmit={create}>
          <label class="field">
            <span>{t('stg.address')}</span>
            <span class="addr"><input bind:value={label} required maxlength="32" pattern="[a-z0-9\-]+" spellcheck="false" autocapitalize="none" /><span class="muted">.{site.domain}</span></span>
          </label>
          <button class="btn primary" disabled={busy || data.running}>
            {#if busy}<LoaderCircle size={16} class="spin" aria-hidden="true" />{/if}
            {t('stg.create')}
          </button>
        </form>
        {#if data.dbs.length}
          <p class="muted small">{t('stg.dbs', { list: data.dbs.map((d) => d.name).join(', ') })}</p>
        {:else}
          <p class="muted small">{t('stg.no_dbs')}</p>
        {/if}
        {#if error}<p class="error" role="alert">{error}</p>{/if}
      {:else}
        <div class="pair">
          <div class="card">
            <span class="muted small">{t('stg.production')}</span>
            <a href="{scheme(data.production)}://{data.production.domain}/" target="_blank" rel="noopener noreferrer">{data.production.domain} <ExternalLink size={13} aria-hidden="true" /></a>
            {#if data.is_copy}<button class="linkbtn small" onclick={() => navigate('/sites/' + data.production.id)}>{t('stg.open_site')}</button>{/if}
          </div>
          <div class="card">
            <span class="muted small">{t('stg.copy')}</span>
            <a href="{scheme(data.copy)}://{data.copy.domain}/" target="_blank" rel="noopener noreferrer">{data.copy.domain} <ExternalLink size={13} aria-hidden="true" /></a>
            {#if !data.is_copy}<button class="linkbtn small" onclick={() => navigate('/sites/' + data.copy.id)}>{t('stg.open_site')}</button>{/if}
            <span class="muted small">{data.copy.auth_user ? t('stg.closed', { u: data.copy.auth_user }) : t('stg.open')}</span>
          </div>
        </div>

        {#if made}
          <div class="callout">
            <p>{t('stg.made', { d: made.domain })}</p>
            <p class="cred">{t('auth.user')}: <code>{made.user}</code> · {t('auth.password')}: <code>{made.password}</code>
              <button class="btn ghost sm icon" onclick={() => copy(made.password)} aria-label={t('copy')} title={t('copy')}><Copy size={14} aria-hidden="true" /></button></p>
            <p class="small">{t('stg.made_hint')}</p>
          </div>
        {/if}

        <p class="muted small">{t('stg.work_hint', { d: data.copy.domain })}</p>

        <div class="action">
          <h3><ArrowRight size={16} aria-hidden="true" /> {t('stg.push_title', { d: data.production.domain })}</h3>
          <label class="check"><input type="checkbox" bind:checked={pushFiles} /> {t('stg.files')} <span class="muted small">{t('stg.push_files_hint')}</span></label>
          <label class="check"><input type="checkbox" bind:checked={pushDB} disabled={!data.dbs.length} /> {t('stg.db')} <span class="muted small">{t('stg.push_db_hint')}</span></label>
          <p class="muted small">{t('stg.push_safety')}</p>
          <button class="btn primary" onclick={() => sync(true)} disabled={!!data.running || (!pushFiles && !pushDB)}>{t('stg.push')}</button>
        </div>

        <div class="action">
          <h3><ArrowLeft size={16} aria-hidden="true" /> {t('stg.refresh_title')}</h3>
          <label class="check"><input type="checkbox" bind:checked={refreshFiles} /> {t('stg.files')}</label>
          <label class="check"><input type="checkbox" bind:checked={refreshDB} disabled={!data.dbs.length} /> {t('stg.db')}</label>
          <button class="btn" onclick={() => sync(false)} disabled={!!data.running || (!refreshFiles && !refreshDB)}>{t('stg.refresh')}</button>
        </div>

        <div class="action">
          <button class="btn ghost danger" onclick={remove} disabled={!!data.running}><Trash2 size={16} aria-hidden="true" /> {t('stg.delete')}</button>
        </div>
      {/if}

      {#if data.snapshots.length}
        <div class="action">
          <h3><History size={16} aria-hidden="true" /> {t('stg.snapshots')}</h3>
          <p class="muted small">{t('stg.snapshots_hint')}</p>
          <ul class="snaps">
            {#each data.snapshots as sn}
              <li>
                <span>{when(sn.name)} <span class="muted small">· {sn.size_mb} MB</span></span>
                <button class="btn sm" onclick={() => restore(sn.name)} disabled={!!data.running}>{t('stg.restore')}</button>
              </li>
            {/each}
          </ul>
        </div>
      {/if}
    </div>
  </section>
{/if}

<style>
  h2,
  h3 {
    display: flex;
    align-items: center;
    gap: 0.5rem;
  }
  h3 {
    font-size: 1rem;
    margin: 0;
  }
  .body {
    display: grid;
    gap: 1rem;
  }
  .steps {
    margin: 0;
    padding-left: 1.25rem;
    display: grid;
    gap: 0.25rem;
  }
  .create {
    display: flex;
    gap: 0.75rem;
    align-items: flex-end;
    flex-wrap: wrap;
  }
  .addr {
    display: flex;
    align-items: center;
    gap: 0.25rem;
  }
  .addr input {
    width: 9rem;
  }
  .pair {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(240px, 1fr));
    gap: 0.75rem;
  }
  .card {
    display: grid;
    gap: 0.25rem;
    padding: 0.85rem 1rem;
    border: 1px solid var(--line);
    border-radius: var(--r-md);
    justify-items: start;
  }
  .card a {
    display: inline-flex;
    align-items: center;
    gap: 0.3rem;
    font-weight: 500;
  }
  .action {
    display: grid;
    gap: 0.5rem;
    justify-items: start;
    padding-top: 1rem;
    border-top: 1px solid var(--line);
  }
  .check {
    display: flex;
    gap: 0.5rem;
    align-items: baseline;
    flex-wrap: wrap;
  }
  .check input {
    width: auto;
    min-height: 0;
  }
  .cred {
    display: flex;
    align-items: center;
    gap: 0.4rem;
    flex-wrap: wrap;
  }
  .snaps {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: 0.4rem;
    width: 100%;
    max-width: 480px;
  }
  .snaps li {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 1rem;
  }
  .state {
    display: flex;
    align-items: center;
    gap: 0.5rem;
  }
  .danger {
    color: var(--crit-text);
  }
</style>
