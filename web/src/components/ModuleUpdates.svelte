<script>
  import { onDestroy } from 'svelte';
  import { LoaderCircle, Download } from '@lucide/svelte';
  import ModuleTerms from './ModuleTerms.svelte';
  import ModuleAuto from './ModuleAuto.svelte';
  import { api } from '../lib/api.js';
  import { t, i18n, errorText } from '../lib/i18n.svelte.js';
  import { session } from '../lib/session.svelte.js';
  import { toast } from '../lib/toast.svelte.js';

  // New versions of the installed modules, on the Updates page. Without any
  // there is no block.
  let data = $state(null);
  let busy = $state({}); // name -> true
  let failed = $state({}); // name -> error
  let terms = $state();

  const list = $derived((data?.modules || []).filter((m) => m.installed && m.licensed && m.update));
  const idle = $derived(list.filter((m) => !busy[m.name]));
  const title = (m) => m.title?.[i18n.lang] || m.title?.uk || m.name;

  export async function load(fresh = false) {
    // A server without modules does not ask the modules' site.
    if (!session.modules?.length) return;
    try {
      const was = Object.keys(busy);
      const [d, active, recent] = await Promise.all([fresh ? api.post('/modules/check') : api.get('/modules'), api.get('/tasks?active=1&limit=50'), was.length ? api.get('/tasks?limit=20') : []]);
      const b = {};
      for (const x of active) if (x.kind === 'module.install') b[x.target] = true;
      const done = was.filter((n) => !b[n]);
      for (const n of done) {
        const last = recent.find((x) => x.kind === 'module.install' && x.target === n);
        if (last?.status === 'failed') failed[n] = last.error;
        else toast(t('modules.updated', { n: title(d.modules.find((m) => m.name === n) || { name: n }) }));
      }
      data = d;
      busy = b;
      if (done.length) session.modules = (await api.get('/session')).modules || [];
    } catch {
      /* the Modules page tells what is wrong with the site */
    }
  }
  load();
  const timer = setInterval(() => {
    if (!document.hidden && Object.keys(busy).length) load();
  }, 2500);
  onDestroy(() => clearInterval(timer));

  async function update(m) {
    let agreed;
    if (!m.agreed && !(agreed = await terms.ask(m))) return;
    delete failed[m.name];
    try {
      await api.post('/modules/' + m.name, agreed ? { terms: agreed } : undefined);
      busy[m.name] = true;
    } catch (e) {
      toast(errorText(e), 'error', 7000);
      if (e.code === 'module_terms') load(true);
    }
  }
  // Those that ask for nothing first, then the ones whose terms have changed.
  async function updateAll() {
    const all = [...idle].sort((a, b) => Number(b.agreed) - Number(a.agreed));
    for (const m of all) await update(m);
  }
</script>

{#if list.length}
  <section class="panel">
    <div class="panel-head">
      <h2>{t('modules.upd_title')}</h2>
      {#if idle.length > 1}<button class="btn sm primary" onclick={updateAll}><Download size={15} aria-hidden="true" />{t('modules.update_all', { n: idle.length })}</button>{/if}
    </div>
    <ul>
      {#each list as m (m.name)}
        <li>
          <div>
            <strong>{title(m)}</strong>
            <span class="muted small">{m.installed} → {m.version}</span>
            {#if failed[m.name]}<pre class="small" role="alert">{failed[m.name]}</pre>{/if}
          </div>
          {#if busy[m.name]}
            <span class="muted small busy" role="status"><LoaderCircle size={15} class="spin" aria-hidden="true" />{t('modules.updating')}</span>
          {:else}
            <button class="btn sm" onclick={() => update(m)}>{t('modules.update', { v: m.version })}</button>
          {/if}
        </li>
      {/each}
    </ul>
    <div class="panel-body auto"><ModuleAuto bind:on={data.auto} /></div>
  </section>
{/if}
<ModuleTerms bind:this={terms} />

<style>
  ul {
    list-style: none;
    margin: 0;
    padding: 0;
  }
  li {
    display: flex;
    flex-wrap: wrap;
    justify-content: space-between;
    align-items: center;
    gap: 0.6rem 1rem;
    padding: 0.8rem 1.2rem;
    border-bottom: 1px solid var(--line);
  }
  li strong {
    margin-right: 0.5rem;
  }
  pre {
    margin: 0.4rem 0 0;
    white-space: pre-wrap;
    color: var(--crit-text);
  }
  .busy {
    display: inline-flex;
    align-items: center;
    gap: 0.4rem;
  }
</style>
