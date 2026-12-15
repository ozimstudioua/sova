<script>
  // Checks for viruses with ClamAV: what was found, and what to do with it.
  import { onDestroy } from 'svelte';
  import { Bug, ShieldCheck, LoaderCircle, FolderOpen, Trash2, EyeOff, Eye } from '@lucide/svelte';
  import { confirmAction } from './Confirm.svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { relative } from '../lib/format.js';
  import { session } from '../lib/session.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import { link } from '../lib/router.svelte.js';

  const isAdmin = $derived(session.user?.role === 'admin');
  let data = $state(null);
  let error = $state(null);
  let showIgnored = $state(false);
  async function load() {
    try {
      data = await api.get('/virus');
      error = null;
    } catch (e) {
      error = e;
    }
  }
  load();
  const busy = $derived(data?.owners.some((o) => o.state));
  const timer = setInterval(() => !document.hidden && busy && load(), 3000);
  onDestroy(() => clearInterval(timer));

  const open = $derived(data?.hits.filter((h) => !h.ignored) || []);
  const ignored = $derived(data?.hits.filter((h) => h.ignored) || []);
  const checked = $derived(data?.owners.some((o) => o.finished_at && !o.error));

  async function act(f) {
    try {
      await f();
    } catch (e) {
      toast(errorText(e), 'error');
    }
    load();
  }
  const scan = (owner) => act(() => api.post('/virus/scan', { owner }));
  const stop = (owner) => act(() => api.post('/virus/cancel', { owner }));
  const mark = (h, state) => act(() => api.put(`/virus/hits/${h.id}`, { state }));
  const schedule = (v) => act(async () => (await api.put('/virus/settings', { schedule: v }), toast(t('saved'))));
  async function remove(h) {
    if (!(await confirmAction(t('virus.delete_confirm', { p: h.path }), t('delete'), true))) return;
    act(async () => {
      try {
        await api.post(`/files/${encodeURIComponent(h.owner)}/op`, { op: 'delete', paths: [h.path] });
      } catch (e) {
        if (e.status !== 404) throw e; // gone already
      }
      await api.put(`/virus/hits/${h.id}`, { state: 'gone' });
      toast(t('files.deleted'));
    });
  }
  const dir = (p) => (p.includes('/') ? p.slice(0, p.lastIndexOf('/')) : '.');
  const reasons = { 'not enough free memory': 'virus.no_memory', 'the check was stopped': 'virus.stopped', 'ClamAV is not installed': 'err.virus_no_clamav', 'the virus database is not downloaded yet': 'err.virus_no_base' };
  const why = (e) => (reasons[e] ? t(reasons[e]) : e);
</script>

{#snippet row(h)}
  <li>
    <span class="what">
      <code>{h.owner}: {h.path}</code>
      <span class="muted small">{h.signature} · {relative(h.found_at)}</span>
    </span>
    <span class="acts">
      <a class="btn sm ghost icon" href="/files?owner={encodeURIComponent(h.owner)}&path={encodeURIComponent(dir(h.path))}" use:link title={t('watch.open_dir')} aria-label="{t('watch.open_dir')}: {h.path}"><FolderOpen size={15} aria-hidden="true" /></a>
      {#if h.ignored}
        <button class="btn sm ghost icon" onclick={() => mark(h, 'open')} title={t('virus.unignore')} aria-label="{t('virus.unignore')}: {h.path}"><Eye size={15} aria-hidden="true" /></button>
      {:else}
        <button class="btn sm ghost icon" onclick={() => mark(h, 'ignored')} title={t('virus.ignore')} aria-label="{t('virus.ignore')}: {h.path}"><EyeOff size={15} aria-hidden="true" /></button>
      {/if}
      <button class="btn sm ghost icon danger-text" onclick={() => remove(h)} title={t('delete')} aria-label="{t('delete')}: {h.path}"><Trash2 size={15} aria-hidden="true" /></button>
    </span>
  </li>
{/snippet}

{#if error}
  <div class="callout crit" role="alert">{errorText(error)}</div>
{:else if data && (data.installed || isAdmin)}
  <section class="panel">
    <div class="panel-head head">
      <h2>{t('virus.title')}</h2>
      {#if data.installed && data.owners.length > 1}
        {#if busy}<button class="btn sm" onclick={() => stop('')}>{t('virus.stop_all')}</button>{:else}<button class="btn sm" onclick={() => scan('')}>{t('virus.scan_all')}</button>{/if}
      {/if}
    </div>
    <div class="panel-body body">
      {#if !data.installed}
        <p class="muted">{t('virus.install')} <a href="/addons" use:link>{t('nav.addons')}</a></p>
      {:else}
        {#if open.length}
          <p class="bad"><Bug size={18} aria-hidden="true" /> {t('virus.count', { n: open.length })}</p>
          <ul class="hits">{#each open as h (h.id)}{@render row(h)}{/each}</ul>
        {:else if checked}
          <p class="good"><ShieldCheck size={18} aria-hidden="true" /> {t('virus.clean')}</p>
        {/if}
        <ul class="owners">
          {#each data.owners as o (o.name)}
            <li>
              <span class="what">
                <strong>{o.name}</strong>
                <span class="muted small">
                  {#if o.state === 'queued'}{t('virus.queued')}
                  {:else if o.state}<LoaderCircle size={13} class="spin" aria-hidden="true" /> {t('virus.running', { n: o.progress })}
                  {:else if o.error}<span class="err">{why(o.error)}</span> · {relative(o.finished_at)}
                  {:else if o.finished_at}{t('virus.done', { n: o.files })} · {relative(o.finished_at)}
                  {:else}{t('virus.never')}{/if}
                </span>
              </span>
              {#if o.state}<button class="btn sm ghost" onclick={() => stop(o.name)} aria-label="{t('virus.stop')}: {o.name}">{t('virus.stop')}</button>
              {:else}<button class="btn sm" onclick={() => scan(o.name)} aria-label="{t('virus.scan')}: {o.name}">{t('virus.scan')}</button>{/if}
            </li>
          {:else}<li class="muted">{t('virus.no_owners')}</li>{/each}
        </ul>
        {#if isAdmin}
          <label class="field sched">
            <span>{t('virus.schedule')}</span>
            <select value={data.schedule} onchange={(e) => schedule(e.target.value)}>
              <option value="">{t('virus.by_hand')}</option>
              <option value="daily">{t('virus.daily')}</option>
              <option value="weekly">{t('virus.weekly')}</option>
            </select>
          </label>
        {/if}
        {#if ignored.length}
          <div><button class="btn sm ghost" onclick={() => (showIgnored = !showIgnored)} aria-expanded={showIgnored}>{t('virus.ignored', { n: ignored.length })}</button></div>
          {#if showIgnored}<ul class="hits">{#each ignored as h (h.id)}{@render row(h)}{/each}</ul>{/if}
        {/if}
        <p class="muted small">{t('virus.hint')} {#if data.base_at}{t('virus.base', { t: relative(data.base_at) })}{:else}{t('err.virus_no_base')}{/if}</p>
      {/if}
    </div>
  </section>
{/if}

<style>
  .head {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 0.6rem;
  }
  .body {
    display: grid;
    gap: 0.9rem;
  }
  p {
    margin: 0;
  }
  .good,
  .bad {
    display: flex;
    align-items: center;
    gap: 0.45rem;
    font-weight: 600;
  }
  .good {
    color: var(--good-text);
  }
  .bad,
  .err {
    color: var(--crit-text);
  }
  ul {
    list-style: none;
    margin: 0;
    padding: 0;
  }
  li {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 0.7rem;
    padding: 0.5rem 0;
    border-top: 1px solid var(--line);
  }
  li:first-child {
    border-top: 0;
  }
  .what {
    display: grid;
    gap: 0.1rem;
    min-width: 0;
  }
  code {
    overflow-wrap: anywhere;
  }
  .acts {
    display: flex;
    flex-shrink: 0;
  }
  .sched {
    max-width: 20rem;
  }
  .owners :global(.spin) {
    animation: spin 1s linear infinite;
    vertical-align: -2px;
  }
  @keyframes spin {
    to {
      transform: rotate(360deg);
    }
  }
</style>
