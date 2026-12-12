<script>
  import { onDestroy } from 'svelte';
  import { LoaderCircle, CircleAlert } from '@lucide/svelte';
  import { confirmAction } from '../components/Confirm.svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { toast } from '../lib/toast.svelte.js';

  const groups = ['dev', 'node', 'cache', 'media', 'security', 'tools'];
  let list = $state(null);
  let error = $state(null);
  let busy = $state({}); // key -> 'install' | 'remove'
  let failed = $state([]);

  async function load() {
    try {
      const [l, active, recent] = await Promise.all([api.get('/addons'), api.get('/tasks?active=1&limit=50'), api.get('/tasks?limit=20')]);
      list = l;
      const b = {};
      for (const x of active) if (x.kind.startsWith('addon.')) b[x.target] = x.kind.slice(6);
      busy = b;
      failed = recent.filter((x) => x.kind.startsWith('addon.') && x.status === 'failed' && x.finished_at > Date.now() / 1000 - 1800);
      error = null;
    } catch (e) {
      error = e;
    }
  }
  load();
  const timer = setInterval(() => {
    if (!document.hidden && Object.keys(busy).length) load();
  }, 3000);
  onDestroy(() => clearInterval(timer));

  async function act(a, remove) {
    if (remove && !(await confirmAction(t('addons.remove_confirm', { n: t('addon.' + a.key) }), t('addons.remove'), true))) return;
    try {
      if (remove) await api.del('/addons/' + a.key);
      else await api.post('/addons/' + a.key);
      busy = { ...busy, [a.key]: remove ? 'remove' : 'install' };
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }
</script>

<div class="page">
  <div class="page-head"><p>{t('addons.intro')}</p></div>
  {#if error}<div class="callout crit" role="alert">{errorText(error)}</div>{/if}
  {#each failed as f (f.id)}
    <div class="callout crit" role="alert">
      <CircleAlert size={18} aria-hidden="true" />
      <div><strong>{t('task.kind.' + f.kind)}: {t('addon.' + f.target)}</strong><pre>{f.error}</pre></div>
    </div>
  {/each}

  {#if list}
    {#each groups as g}
      {@const items = list.filter((a) => a.group === g)}
      <section class="panel">
        <div class="panel-head"><h2>{t('addons.group.' + g)}</h2></div>
        <ul class="items">
          {#each items as a (a.key)}
            <li>
              <div class="name">
                <strong>{t('addon.' + a.key)}</strong>
                <span class="muted small">{t('addon.' + a.key + '.hint')}</span>
              </div>
              <div class="state small">
                {#if busy[a.key]}
                  <span class="muted busy"><LoaderCircle size={15} class="spin" aria-hidden="true" />{busy[a.key] === 'remove' ? t('addons.removing') : t('addons.installing')}</span>
                {:else if a.installed}
                  <span class="on">{t('addons.installed')}{a.version ? ' · ' + a.version : ''}</span>
                {:else if !a.available}
                  <span class="muted">{t('addons.unavailable')}</span>
                {:else}
                  <span class="muted">{t('addons.not_installed')}</span>
                {/if}
              </div>
              <div class="act">
                {#if a.installed}
                  <button class="btn sm" onclick={() => act(a, true)} disabled={!!busy[a.key] || !!a.locked} title={a.locked ? t('addons.locked.' + a.locked) : ''}>{t('addons.remove')}</button>
                {:else}
                  <button class="btn sm primary" onclick={() => act(a, false)} disabled={!!busy[a.key] || !a.available}>{t('addons.install')}</button>
                {/if}
              </div>
            </li>
          {/each}
        </ul>
      </section>
    {/each}
  {:else if !error}
    <p class="muted">{t('loading')}</p>
  {/if}
</div>

<style>
  .items {
    list-style: none;
    margin: 0;
    padding: 0;
  }
  .items li {
    display: grid;
    grid-template-columns: minmax(0, 1fr) 14rem 7rem;
    gap: 1rem;
    align-items: center;
    padding: 0.7rem 1.1rem;
    border-top: 1px solid var(--line);
  }
  .items li:first-child {
    border-top: 0;
  }
  .name {
    display: grid;
    gap: 0.1rem;
  }
  .act {
    text-align: right;
  }
  .on {
    color: var(--good-text);
  }
  .busy {
    display: inline-flex;
    gap: 0.35rem;
    align-items: center;
  }
  pre {
    white-space: pre-wrap;
    margin: 0.3rem 0 0;
    font-size: 0.8rem;
  }
  @media (max-width: 640px) {
    .items li {
      grid-template-columns: minmax(0, 1fr) auto;
    }
    .state {
      grid-column: 1;
    }
    .act {
      grid-row: 1 / span 2;
      grid-column: 2;
    }
  }
</style>
