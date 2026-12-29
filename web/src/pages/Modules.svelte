<script>
  import { onDestroy } from 'svelte';
  import { LoaderCircle, RefreshCw, Copy, ExternalLink, CircleAlert } from '@lucide/svelte';
  import { confirmAction } from '../components/Confirm.svelte';
  import ModuleTerms from '../components/ModuleTerms.svelte';
  import ModuleAuto from '../components/ModuleAuto.svelte';
  import { api } from '../lib/api.js';
  import { t, i18n, errorText } from '../lib/i18n.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import { session } from '../lib/session.svelte.js';
  import { refreshSystem } from '../lib/health.svelte.js';

  let data = $state(null);
  let error = $state(null);
  let checking = $state(false);
  let busy = $state({}); // name -> 'install' | 'remove'
  let failed = $state([]);

  async function load(fresh = false) {
    try {
      const was = Object.keys(busy).length;
      const [d, active, recent] = await Promise.all([fresh ? api.post('/modules/check') : api.get('/modules'), api.get('/tasks?active=1&limit=50'), api.get('/tasks?limit=20')]);
      data = d;
      const b = {};
      for (const x of active) if (x.kind.startsWith('module.')) b[x.target] = x.kind.slice(7);
      busy = b;
      // Only the last try of each module counts.
      const last = {};
      for (const x of recent) if (x.kind.startsWith('module.') && !(x.target in last)) last[x.target] = x;
      failed = Object.values(last).filter((x) => x.status === 'failed' && x.finished_at > Date.now() / 1000 - 1800);
      error = null;
      if (fresh || (was && !Object.keys(b).length)) refreshSystem(); // the number in the menu
      // What was put in or taken out shows in the panel at once.
      if (was && !Object.keys(b).length) session.modules = (await api.get('/session')).modules || [];
    } catch (e) {
      error = e;
    }
  }
  load();
  const timer = setInterval(() => {
    if (!document.hidden && Object.keys(busy).length) load();
  }, 2500);
  onDestroy(() => clearInterval(timer));

  async function check() {
    checking = true;
    await load(true);
    session.modules = (await api.get('/session').catch(() => session)).modules || [];
    checking = false;
  }

  const title = (m) => m.title?.[i18n.lang] || m.title?.uk || m.name;

  // The terms: to agree to before installing, or only to read again.
  let terms = $state();
  const updates = $derived((data?.modules || []).filter((m) => m.installed && m.licensed && m.update && !busy[m.name]));
  async function updateAll() {
    for (const m of [...updates].sort((a, b) => Number(b.agreed) - Number(a.agreed))) await act(m, false);
  }

  async function act(m, remove) {
    let agreed;
    if (!remove && !m.agreed && !(agreed = await terms.ask(m))) return;
    if (remove && !(await confirmAction(t(m.local ? 'modules.remove_local' : 'modules.remove_confirm', { n: title(m) }), t('modules.remove'), true))) return;
    try {
      if (remove) await api.del('/modules/' + m.name);
      else await api.post('/modules/' + m.name, agreed ? { terms: agreed } : undefined);
      busy = { ...busy, [m.name]: remove ? 'remove' : 'install' };
    } catch (e) {
      toast(errorText(e), 'error', 7000);
      if (e.code === 'module_terms') load(true); // they have just changed
    }
  }

  async function copyID() {
    try {
      await navigator.clipboard.writeText(data.panel);
      toast(t('copied'));
    } catch {
      /* the number can be selected by hand */
    }
  }

  const shop = (m) => `${data.shop}?panel=${encodeURIComponent(data.panel)}&lang=${i18n.lang}#${m ? m.name : ''}`;
  const free = (m) => m.price === 0 || m.price_once === 0;
  const unitPrice = (m) =>
    [m.price != null && t('modules.price_month', { p: m.price }), m.price_once != null && t('modules.price_once', { p: m.price_once })].filter(Boolean).join(' · ');
  const price = (m) => unitPrice(m) + (m.name === 'cluster' && unitPrice(m) ? ' ' + t('modules.per_node') : '');
  const day = (d) => d.split('-').reverse().join('.');
</script>

<div class="page">
  <div class="page-head head">
    <p>{t('modules.intro')}</p>
    <div class="acts">
      {#if updates.length}<button class="btn sm primary" onclick={updateAll}>{updates.length > 1 ? t('modules.update_all', { n: updates.length }) : t('modules.update_one', { m: title(updates[0]), v: updates[0].version })}</button>{/if}
      <button class="btn sm" onclick={check} disabled={checking || !data}><RefreshCw size={15} class={checking ? 'spin' : ''} aria-hidden="true" />{t('modules.check')}</button>
    </div>
  </div>
  {#if error}<div class="callout crit" role="alert">{errorText(error)}</div>{/if}
  {#each failed as f (f.id)}
    <div class="callout crit" role="alert">
      <CircleAlert size={18} aria-hidden="true" />
      <div><strong>{t('task.kind.' + f.kind)}: {f.target}</strong><pre>{f.error}</pre></div>
    </div>
  {/each}

  {#if data}
    {#if data.check_err}<div class="callout warn" role="status"><div class="offline">{t('modules.no_site')} <span class="muted small">{data.check_err}</span></div></div>{/if}
    {#if data.moved}
      <div class="callout warn" role="status"><div>{t('modules.moved')} <a href={shop()} target="_blank" rel="noopener">{t('modules.account')}</a></div></div>
    {/if}
    <section class="panel">
      {#if data.modules.length}
        <ul class="items">
          {#each data.modules as m (m.name)}
            <li>
              <div class="name">
                <strong>{title(m)}</strong>
                <span class="muted small">{m.local ? t('modules.local') : m.summary?.[i18n.lang] || m.summary?.uk || ''}</span>
                <span class="small">
                  {#if m.local}
                    <span class="on">{t('modules.installed')}</span>
                  {:else if m.preview}
                    <span class="free">{t('modules.preview')}</span>
                  {:else if free(m)}
                    <span class="free">{t('modules.free')}</span>
                  {:else if m.licensed && m.ends && m.paid == null}
                    <span class="price">{price(m)}</span>
                  {:else if m.licensed}
                    <span class="on">{m.paid === '' ? t('modules.forever') : m.paid ? t('modules.paid_until', { d: day(m.paid) }) : t('modules.paid')}</span>
                  {:else}
                    {#if m.installed}<span class="off">{t('modules.over')}</span>{/if}
                    <span class="price">{price(m)}</span>
                  {/if}
                  {#if m.installed}<span class="muted"> · {t('modules.version', { v: m.installed })}</span>{/if}
                  {#if m.terms}<span class="muted"> · </span><button class="link" onclick={() => terms.read(m)}>{t('modules.terms')}</button>{/if}
                </span>
                {#if m.ends && m.installed}<span class="small warned">{t(m.paid == null ? 'modules.ends_free' : 'modules.ends_paid', { d: day(m.ends) })}</span>{/if}
              </div>
              <div class="act">
                {#if busy[m.name]}
                  <span class="muted small busy"><LoaderCircle size={15} class="spin" aria-hidden="true" />{busy[m.name] === 'remove' ? t('modules.removing') : t('modules.installing')}</span>
                {:else}
                  {#if !m.licensed && free(m)}
                    <span class="muted small">{t('modules.retry_free')}</span>
                  {:else if !m.licensed && price(m)}
                    <a class="btn sm primary" href={shop(m)} target="_blank" rel="noopener"><ExternalLink size={14} aria-hidden="true" />{m.installed ? t('modules.renew') : t('modules.buy')}</a>
                  {:else if m.licensed && !m.installed}
                    {#if m.version}<button class="btn sm primary" onclick={() => act(m, false)}>{t('modules.install')}</button>
                    {:else}<span class="muted small">{t('modules.not_ready')}</span>{/if}
                  {:else if m.licensed && m.update}
                    <button class="btn sm primary" onclick={() => act(m, false)}>{t('modules.update', { v: m.version })}</button>
                  {/if}
                  {#if m.licensed && m.ends && price(m)}<a class="btn sm" href={shop(m)} target="_blank" rel="noopener"><ExternalLink size={14} aria-hidden="true" />{t(m.paid == null ? 'modules.buy' : 'modules.renew')}</a>{/if}
                  {#if m.installed}<button class="btn sm" onclick={() => act(m, true)}>{t('modules.remove')}</button>{/if}
                {/if}
              </div>
            </li>
          {/each}
        </ul>
      {:else}
        <p class="muted none">{t('modules.none')}</p>
      {/if}
    </section>
    {#if data.modules.some((m) => m.installed)}<section class="panel panel-body"><ModuleAuto bind:on={data.auto} /></section>{/if}
    <p class="muted small">
      {t('modules.panel')} <code>{data.panel}</code>
      <button class="btn ghost icon sm" onclick={copyID} aria-label={t('copy')}><Copy size={14} aria-hidden="true" /></button>
      {#if data.modules.some((m) => !free(m) && price(m))}<br />{t('modules.after')}{/if}
    </p>
  {:else if !error}
    <p class="muted">{t('loading')}</p>
  {/if}
</div>

<ModuleTerms bind:this={terms} />

<style>
  .offline { min-width: 0; overflow-wrap: anywhere; }
  .free { background: var(--brand-soft); color: var(--brand); padding: 2px 9px; border-radius: 99px; font-weight: 600; }
  .link {
    border: 0;
    padding: 0;
    background: none;
    color: var(--link, inherit);
    font: inherit;
    text-decoration: underline;
    cursor: pointer;
  }
  .acts {
    display: flex;
    flex-wrap: wrap;
    justify-content: flex-end;
    gap: 0.5rem;
  }
  .head {
    display: flex;
    justify-content: space-between;
    align-items: flex-start;
    gap: 1rem;
  }
  .items {
    list-style: none;
    margin: 0;
    padding: 0;
  }
  .items li {
    display: flex;
    justify-content: space-between;
    gap: 1rem;
    align-items: center;
    flex-wrap: wrap;
    padding: 0.9rem 1.1rem;
    border-top: 1px solid var(--line);
  }
  .items li:first-child {
    border-top: 0;
  }
  .name {
    display: grid;
    gap: 0.15rem;
    flex: 1 1 18rem;
  }
  .act {
    display: flex;
    gap: 0.5rem;
    align-items: center;
  }
  .on {
    color: var(--good-text);
  }
  .off {
    color: var(--warn-text);
    margin-right: 0.4rem;
  }
  .warned {
    color: var(--warn-text);
  }
  .price {
    font-weight: 600;
  }
  .none {
    padding: 1.1rem;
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
  .page :global(.spin) {
    animation: spin 1s linear infinite;
  }
  @keyframes spin {
    to {
      transform: rotate(360deg);
    }
  }
</style>
