<script>
  import { onDestroy } from 'svelte';
  import { Download, LoaderCircle, PackagePlus, Puzzle, Trash2 } from '@lucide/svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import { dateTime } from '../lib/format.js';

  let stack = $state(null);
  let active = $state([]);
  let recent = $state([]);
  let error = $state(null);

  async function load() {
    try {
      const [s, a, r] = await Promise.all([api.get('/stack'), api.get('/tasks?active=1&limit=20'), api.get('/tasks?limit=30')]);
      stack = s;
      active = a.filter((x) => x.kind.startsWith('php.'));
      recent = r.filter((x) => x.kind.startsWith('php.') && x.status === 'failed').slice(0, 3);
      error = null;
    } catch (e) {
      error = e;
    }
  }
  load();
  const timer = setInterval(() => !document.hidden && active.length && load(), 3000);
  onDestroy(() => clearInterval(timer));

  const installing = (v) => active.some((x) => x.kind === 'php.install' && x.target === 'PHP ' + v);
  const repoBusy = $derived(active.some((x) => x.kind === 'php.repo_enable'));

  async function install(v) {
    try {
      await api.post(`/php/${v}/install`);
      toast(t('php.queued', { v }));
      load();
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }
  // ---- extensions ----
  let extFor = $state('');
  let exts = $state(null);
  let extFilter = $state('');
  let extError = $state('');
  async function loadExt(v) {
    try {
      exts = await api.get(`/php/${v}/extensions`);
      extError = '';
    } catch (e) {
      extError = errorText(e);
    }
  }
  function openExt(v) {
    if (extFor === v) {
      extFor = '';
      return;
    }
    extFor = v;
    exts = null;
    extFilter = '';
    loadExt(v);
  }
  const extBusy = (n) => active.some((x) => x.kind === 'php.ext' && x.target === `php${extFor}-${n}`);
  let wasBusy = false;
  $effect(() => {
    const b = active.some((x) => x.kind === 'php.ext');
    if (wasBusy && !b && extFor) loadExt(extFor);
    wasBusy = b;
  });
  async function setExt(n, remove) {
    try {
      if (remove) await api.del(`/php/${extFor}/extensions/${n}`);
      else await api.post(`/php/${extFor}/extensions/${n}`);
      load();
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }
  const shownExt = $derived((exts || []).filter((x) => !extFilter || x.name.includes(extFilter.toLowerCase())));

  async function enableRepo() {
    try {
      await api.post('/php/repo');
      toast(t('php.repo_queued'));
      load();
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }
</script>

<div class="page narrow">
  <div class="page-head"><p>{t('php.intro')}</p></div>
  {#if error}<div class="callout crit" role="alert">{errorText(error)}</div>{/if}

  {#each recent as task}
    <div class="callout crit" role="alert">
      <div><strong>{t('task.kind.' + task.kind)}: {task.target}</strong><pre>{task.error}</pre></div>
    </div>
  {/each}

  {#if stack}
    <section class="panel">
      <ul class="versions">
        {#each stack.php as p (p.version)}
          <li>
            <span class="ver">PHP {p.version}</span>
            {#if p.default}<span class="tag">{t('php.default')}</span>{/if}
            <span class="spacer"></span>
            {#if p.installed}
              <span class="ok">{t('php.installed')}</span>
              <button class="btn sm ghost" onclick={() => openExt(p.version)} aria-expanded={extFor === p.version}><Puzzle size={15} aria-hidden="true" />{t('php.ext')}</button>
            {:else if installing(p.version)}
              <span class="muted busy"><LoaderCircle size={16} class="spin" aria-hidden="true" />{t('php.installing')}</span>
            {:else}
              <button class="btn sm" onclick={() => install(p.version)}><Download size={15} aria-hidden="true" />{t('php.install')}</button>
            {/if}
          </li>
          {#if extFor === p.version}
            <li class="extbox">
              <input class="search" type="search" bind:value={extFilter} placeholder={t('php.ext_filter')} aria-label={t('php.ext_filter')} />
              {#if extError}<p class="error">{extError}</p>{/if}
              {#if !exts}
                <p class="muted">{t('loading')}</p>
              {:else}
                <ul class="exts">
                  {#each shownExt as x (x.name)}
                    <li class:on={x.installed}>
                      <code>{x.name}</code>
                      {#if extBusy(x.name)}
                        <LoaderCircle size={15} class="spin" aria-label={t('php.installing')} />
                      {:else if x.installed}
                        {#if x.required}<span class="muted small">{t('php.ext_required')}</span>{:else}
                          <button class="btn sm ghost icon" onclick={() => setExt(x.name, true)} aria-label="{t('delete')}: {x.name}" title={t('delete')}><Trash2 size={14} aria-hidden="true" /></button>
                        {/if}
                      {:else}
                        <button class="btn sm ghost icon" onclick={() => setExt(x.name, false)} aria-label="{t('php.install')}: {x.name}" title={t('php.install')}><Download size={14} aria-hidden="true" /></button>
                      {/if}
                    </li>
                  {/each}
                </ul>
              {/if}
            </li>
          {/if}
        {/each}
      </ul>
    </section>

    {#if !stack.extra_repo}
      <section class="panel panel-body repo">
        <h2>{t('php.repo_title')}</h2>
        <p class="muted">{t('php.repo_text')}</p>
        {#if repoBusy}
          <span class="muted busy"><LoaderCircle size={16} class="spin" aria-hidden="true" />{t('php.repo_queued')}</span>
        {:else}
          <button class="btn" onclick={enableRepo}><PackagePlus size={16} aria-hidden="true" />{t('php.repo_enable')}</button>
        {/if}
      </section>
    {/if}

    {#if active.length}
      <section class="panel panel-body">
        <h2>{t('php.active_tasks')}</h2>
        {#each active as task}
          <p class="small">{t('task.kind.' + task.kind)} {task.target}: {t('task.status.' + task.status)}, {dateTime(task.created_at)}</p>
        {/each}
      </section>
    {/if}
  {:else if !error}
    <p class="muted">{t('loading')}</p>
  {/if}
</div>

<style>
  .narrow {
    max-width: 760px;
  }
  .versions {
    list-style: none;
    margin: 0;
    padding: 0;
  }
  .versions li {
    display: flex;
    flex-wrap: wrap;
    row-gap: 0.3rem;
    align-items: center;
    gap: 0.75rem;
    min-height: 56px;
    padding: 0.5rem 1.1rem;
  }
  .versions li.extbox {
    display: grid;
    gap: 0.6rem;
    align-items: stretch;
    background: var(--surface-2);
  }
  .search {
    max-width: 260px;
  }
  .exts {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(190px, 1fr));
    gap: 0.3rem;
  }
  .exts li {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.4rem;
    min-height: 34px;
    padding: 0.15rem 0.3rem 0.15rem 0.6rem;
    border: 1px solid var(--line);
    border-radius: 8px;
    background: var(--surface);
  }
  .exts li.on {
    border-color: color-mix(in srgb, var(--good-text) 40%, var(--line));
  }
  .exts li.on code {
    color: var(--good-text);
  }
  .exts code {
    font-size: 0.8125rem;
  }
  .error {
    color: var(--crit-text);
  }
  .versions li + li {
    border-top: 1px solid var(--line);
  }
  .ver {
    white-space: nowrap;
    font-family: var(--font-display);
    font-weight: 500;
    font-size: 1.05rem;
  }
  .tag {
    font-size: 0.75rem;
    padding: 0 0.45rem;
    border-radius: 999px;
    background: var(--brand-soft);
    color: var(--brand);
    font-weight: 500;
  }
  .spacer {
    flex: 1;
  }
  .ok {
    color: var(--good-text);
    font-weight: 500;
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
  .repo {
    display: grid;
    gap: 0.6rem;
    justify-items: start;
  }
  pre {
    margin: 0.3rem 0 0;
    white-space: pre-wrap;
    overflow-wrap: anywhere;
    font-size: 0.8125rem;
  }
</style>
