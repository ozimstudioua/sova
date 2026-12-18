<script>
  import { onDestroy } from 'svelte';
  import { CircleAlert, TriangleAlert, ArrowRight, Settings2, ChevronUp, ChevronDown, X, Plus, Columns2, RotateCcw, Cog } from '@lucide/svelte';
  import WSites from '../components/widgets/WSites.svelte';
  import WSSL from '../components/widgets/WSSL.svelte';
  import WBackupPlans from '../components/widgets/WBackupPlans.svelte';
  import WBackups from '../components/widgets/WBackups.svelte';
  import WUpdates from '../components/widgets/WUpdates.svelte';
  import WTasks from '../components/widgets/WTasks.svelte';
  import WActivity from '../components/widgets/WActivity.svelte';
  import Chart from '../components/Chart.svelte';
  import Meter from '../components/Meter.svelte';
  import { api } from '../lib/api.js';
  import { system, issueHref, issueText } from '../lib/health.svelte.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { bytes, rate, pct, duration } from '../lib/format.js';
  import { link } from '../lib/router.svelte.js';
  import { session } from '../lib/session.svelte.js';
  import { toast } from '../lib/toast.svelte.js';

  const ranges = ['1h', '24h', '7d', '30d'];
  const spans = { '1h': 3600, '24h': 86400, '7d': 7 * 86400, '30d': 30 * 86400 };
  let range = $state(localStorage.getItem('sova.range') || '1h');
  let series = $state(null);
  let seriesError = $state(null);
  let timer;

  async function loadSeries() {
    try {
      series = await api.get('/metrics?range=' + range);
      seriesError = null;
    } catch (e) {
      seriesError = e;
    }
  }

  $effect(() => {
    localStorage.setItem('sova.range', range);
    loadSeries();
    clearInterval(timer);
    timer = setInterval(() => !document.hidden && loadSeries(), range === '1h' ? 10000 : 60000);
  });
  onDestroy(() => clearInterval(timer));

  const info = $derived(system.data?.info);
  const now = $derived(system.data?.now);
  const issues = $derived(system.data?.issues || []);
  const svc = $derived(system.data?.services);
  const root = $derived(info?.disks?.find((d) => d.mount === '/') || info?.disks?.[0]);

  const cpuFmt = (v, axis) => (axis ? Math.round(v) + '%' : v.toFixed(1) + '%');
  const bytesFmt = (v, axis) => bytes(v, axis ? 0 : 1);
  const rateFmt = (v, axis) => (axis ? bytes(v, 0) : rate(v));
  let plan = $state(null);
  if (session.user?.role !== 'admin') api.get('/usage').then((x) => (plan = x.plan ? x : null)).catch(() => {});
  const planRows = ['sites', 'databases', 'ftp', 'mail_domains', 'mailboxes', 'dns_zones', 'cron'];

  const diskPct = (d) => (d.used + d.free > 0 ? (d.used / (d.used + d.free)) * 100 : 0);

  // ---- widgets: what the front page shows is each user's own choice ----
  const isAdmin = session.user?.role === 'admin';
  const catalog = [
    { id: 'host', wide: true },
    { id: 'vitals', wide: true },
    { id: 'history', wide: true },
    { id: 'plan', wide: true, user: true },
    { id: 'disks' },
    { id: 'services', admin: true },
    { id: 'sites' },
    { id: 'ssl' },
    { id: 'backup_plans', admin: true },
    { id: 'backups', admin: true },
    { id: 'updates', admin: true },
    { id: 'tasks' },
    { id: 'activity' },
  ].filter((w) => (!w.admin || isAdmin) && (!w.user || !isAdmin));
  const known = new Set(catalog.map((w) => w.id));
  const defaults = () =>
    (isAdmin ? ['host', 'vitals', 'history', 'disks', 'services'] : ['plan', 'sites', 'ssl', 'tasks', 'activity']).map((id) => ({
      id,
      wide: !!catalog.find((w) => w.id === id)?.wide,
    }));

  let layout = $state(null);
  let editing = $state(false);
  api
    .get('/profile/dashboard')
    .then((x) => (layout = (x.widgets || defaults()).filter((w) => known.has(w.id))))
    .catch(() => (layout = defaults()));

  const unused = $derived(catalog.filter((w) => !layout?.some((x) => x.id === w.id)));

  async function save() {
    try {
      await api.put('/profile/dashboard', { widgets: layout });
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }
  function move(i, d) {
    const j = i + d;
    if (j < 0 || j >= layout.length) return;
    [layout[i], layout[j]] = [layout[j], layout[i]];
    save();
  }
  function remove(i) {
    layout.splice(i, 1);
    save();
  }
  function add(w) {
    layout.push({ id: w.id, wide: !!w.wide });
    save();
  }
  function widen(i) {
    layout[i].wide = !layout[i].wide;
    save();
  }
  async function reset() {
    layout = defaults();
    try {
      await api.put('/profile/dashboard', { reset: true });
    } catch {}
  }
</script>

{#snippet wHost()}
  <section class="host">
    <div class="hostname">{info?.hostname || '…'}</div>
    <dl class="facts">
      <div><dt>{t('dash.os')}</dt><dd>{info?.os || '—'}</dd></div>
      <div><dt>{t('dash.kernel')}</dt><dd>{info?.kernel || '—'}</dd></div>
      <div><dt>{t('dash.uptime')}</dt><dd>{duration(info?.uptime)}</dd></div>
      <div><dt>{t('dash.ips')}</dt><dd class="ips">{info?.ips?.join(', ') || '—'}</dd></div>
    </dl>
  </section>
{/snippet}

{#snippet wPlan()}
  {#if plan}
    <section class="panel plan" aria-label={t('usage.title')}>
      <div class="panel-head"><h2>{t('usage.title')}: {plan.plan.name}</h2></div>
      <div class="panel-body plan-grid">
        {#if plan.plan.disk_mb}
          <div class="plan-item">
            <span class="muted small">{t('plans.lim.disk')}</span>
            <Meter value={plan.usage.disk_bytes} max={plan.plan.disk_mb * 1048576} label={t('plans.lim.disk')} />
            <span class="small num">{bytes(plan.usage.disk_bytes)} / {bytes(plan.plan.disk_mb * 1048576)}</span>
            {#if plan.usage.db_bytes}<span class="muted small">{t('usage.dbs', { n: bytes(plan.usage.db_bytes) })}</span>{/if}
          </div>
        {/if}
        {#if plan.plan.traffic_gb}
          <div class="plan-item">
            <span class="muted small">{t('sites.col.traffic')}</span>
            <Meter value={plan.usage.traffic} max={plan.plan.traffic_gb * 1073741824} label={t('sites.col.traffic')} />
            <span class="small num">{bytes(plan.usage.traffic)} / {bytes(plan.plan.traffic_gb * 1073741824)}</span>
          </div>
        {/if}
        {#each planRows as k}
          <div class="plan-item">
            <span class="muted small">{t('plans.lim.' + k)}</span>
            <span class="num">{plan.usage[k]} / {plan.plan[k] || '∞'}</span>
          </div>
        {/each}
      </div>
    </section>
  {:else if editing}
    <section class="panel panel-body muted">{t('w.plan')}</section>
  {/if}
{/snippet}

{#snippet wVitals()}
  <section class="panel vitals" aria-label={t('dash.history')}>
    <div class="vital">
      <div class="v-label">{t('dash.cpu')}</div>
      <div class="v-value num">{now ? pct(now.cpu) : '—'}</div>
      <Meter value={now?.cpu || 0} label={t('dash.cpu')} />
      <div class="v-sub muted small">{info ? t('dash.cores', { n: info.cores }) : ''}</div>
    </div>
    <div class="vital">
      <div class="v-label">{t('dash.memory')}</div>
      <div class="v-value num">{now ? bytes(now.mem_used) : '—'}</div>
      <Meter value={now?.mem_used || 0} max={now?.mem_total || 1} label={t('dash.memory')} />
      <div class="v-sub muted small">
        {now ? `${t('dash.of')} ${bytes(now.mem_total)}` : ''}{now?.swap_total ? `, ${t('dash.swap', { v: bytes(now.swap_used) })}` : ''}
      </div>
    </div>
    <div class="vital">
      <div class="v-label">{t('dash.load')}</div>
      <div class="v-value num">{now ? now.load1.toFixed(2) : '—'}</div>
      <Meter value={now?.load1 || 0} max={info?.cores || 1} warn={90} crit={150} label={t('dash.load')} />
      <div class="v-sub muted small num" title={info ? t('dash.load_hint', { n: info.cores }) : ''}>
        {now ? `${now.load5.toFixed(2)}  ${now.load15.toFixed(2)}` : ''}
      </div>
    </div>
    <div class="vital">
      <div class="v-label">{t('dash.disk_mount', { m: root?.mount || '/' })}</div>
      <div class="v-value num">{root ? pct(diskPct(root)) : '—'}</div>
      <Meter value={root ? diskPct(root) : 0} label={t('dash.disk_root')} />
      <div class="v-sub muted small">{root ? t('dash.free', { v: bytes(root.free) }) : ''}</div>
    </div>
  </section>
{/snippet}

{#snippet wHistory()}
  <section class="panel">
    <div class="panel-head">
      <h2>{t('dash.history')}</h2>
      <div class="segmented" role="group" aria-label={t('dash.range')}>
        {#each ranges as r}
          <button aria-pressed={range === r} onclick={() => (range = r)}>{t('range.' + r)}</button>
        {/each}
      </div>
    </div>
    <div class="panel-body">
      {#if seriesError}
        <p class="muted">{errorText(seriesError)}</p>
      {:else}
        <div class="charts">
          <Chart
            title={t('dash.chart_cpu')}
            data={series}
            spanSec={spans[range]}
            yMax={100}
            format={cpuFmt}
            series={[{ key: 'cpu', label: t('dash.cpu_series'), color: '--s1' }]}
          />
          <Chart
            title={t('dash.chart_mem')}
            data={series}
            spanSec={spans[range]}
            yMax={series?.mem_total || null}
            stacked
            format={bytesFmt}
            series={[
              { key: 'mem_used', label: t('dash.mem_used'), color: '--s1' },
              { key: 'mem_cache', label: t('dash.mem_cache'), color: '--s2' },
            ]}
          />
          <Chart
            title={t('dash.chart_net')}
            data={series}
            spanSec={spans[range]}
            format={rateFmt}
            series={[
              { key: 'net_rx', label: t('dash.net_rx'), color: '--s1' },
              { key: 'net_tx', label: t('dash.net_tx'), color: '--s2' },
            ]}
          />
          <Chart
            title={t('dash.chart_disk')}
            data={series}
            spanSec={spans[range]}
            format={rateFmt}
            series={[
              { key: 'disk_read', label: t('dash.disk_read'), color: '--s1' },
              { key: 'disk_write', label: t('dash.disk_write'), color: '--s2' },
            ]}
          />
        </div>
      {/if}
    </div>
  </section>
{/snippet}

{#snippet wDisks()}
    <section class="panel">
      <div class="panel-head"><h2>{t('dash.disks')}</h2></div>
      <ul class="disks">
        {#each info?.disks || [] as d}
          <li>
            <div class="disk-top">
              <strong>{d.mount}</strong>
              <span class="muted small">{d.fs}</span>
              <span class="num disk-num">{bytes(d.used)} {t('dash.of')} {bytes(d.used + d.free)}</span>
            </div>
            <Meter value={diskPct(d)} label={d.mount} />
            <div class="muted small">
              {t('dash.free', { v: bytes(d.free) })}{d.inodes_total ? `, ${t('dash.inodes', { v: pct((d.inodes_used / d.inodes_total) * 100) })}` : ''}
            </div>
          </li>
        {/each}
      </ul>
    </section>
{/snippet}

{#snippet wServices()}
      <section class="panel services">
        <div class="panel-head"><h2><Cog size={18} aria-hidden="true" /> {t('dash.services')}</h2></div>
        <div class="panel-body">
          {#if svc}
            <div class="svc-big num">{svc.active || 0}<span class="muted">/{svc.total || 0}</span></div>
            <p>{t('dash.services_running', { a: svc.active || 0, t: svc.total || 0 })}</p>
            {#if svc.failed}
              <p class="failed">{t('dash.services_failed', { n: svc.failed })}</p>
            {/if}
          {:else}
            <p class="muted">{t('loading')}</p>
          {/if}
          <a class="btn" href="/services" use:link>
            {t('dash.open_services')}
            <ArrowRight size={16} aria-hidden="true" />
          </a>
        </div>
      </section>
{/snippet}

<div class="page">
  {#if issues.length}
    {@const crit = issues.some((i) => i.level === 'critical')}
    <div class="callout {crit ? 'crit' : 'warn'}" role="alert">
      {#if crit}<CircleAlert size={18} aria-hidden="true" />{:else}<TriangleAlert size={18} aria-hidden="true" />{/if}
      <ul class="issues">
        {#each issues as i}
          {@const href = issueHref(i)}
          <li class={i.level}>
            {#if href !== '/'}<a {href} use:link>{issueText(i)}</a>{:else}{issueText(i)}{/if}
          </li>
        {/each}
      </ul>
    </div>
  {/if}

  {#if system.error && !system.data}
    <div class="callout crit" role="alert">
      <CircleAlert size={18} aria-hidden="true" />
      <span>{errorText(system.error)}</span>
    </div>
  {/if}

  <div class="dash-tools">
    {#if !editing}
      <div class="quick">
        <a href="/sites" use:link class="btn sm primary">{t('nav.sites')}</a>
        <a href="/files" use:link class="btn sm">{t('nav.files')}</a>
        <a href="/backups" use:link class="btn sm">{t('nav.backups')}</a>
        {#if isAdmin || session.user?.role === 'reseller'}<a href="/users" use:link class="btn sm">{t('nav.users')}</a>
        {:else if session.billing}<a href="/payment" use:link class="btn sm">{t('nav.payment')}</a>{/if}
      </div>
    {/if}
    {#if editing}
      <button class="btn sm ghost" onclick={reset}><RotateCcw size={15} aria-hidden="true" /> {t('w.reset')}</button>
    {/if}
    <button class="btn sm {editing ? 'primary' : 'ghost'}" onclick={() => (editing = !editing)} aria-pressed={editing}>
      <Settings2 size={15} aria-hidden="true" />
      {editing ? t('w.done') : t('w.customize')}
    </button>
  </div>

  {#if layout}
    <div class="widgets">
      {#each layout as w, i (w.id)}
        <div class="cell" class:wide={w.wide} class:editing>
          {#if editing}
            <div class="tools" role="group" aria-label={t('w.name.' + w.id)}>
              <span class="small tool-name">{t('w.name.' + w.id)}</span>
              <button class="btn sm ghost icon" onclick={() => move(i, -1)} disabled={i === 0} aria-label={t('w.up')} title={t('w.up')}><ChevronUp size={15} aria-hidden="true" /></button>
              <button class="btn sm ghost icon" onclick={() => move(i, 1)} disabled={i === layout.length - 1} aria-label={t('w.down')} title={t('w.down')}><ChevronDown size={15} aria-hidden="true" /></button>
              <button class="btn sm ghost icon" onclick={() => widen(i)} aria-pressed={w.wide} aria-label={t('w.wide')} title={t('w.wide')}><Columns2 size={15} aria-hidden="true" /></button>
              <button class="btn sm ghost icon" onclick={() => remove(i)} aria-label={t('w.remove')} title={t('w.remove')}><X size={15} aria-hidden="true" /></button>
            </div>
          {/if}
          {#if w.id === 'host'}{@render wHost()}
          {:else if w.id === 'plan'}{@render wPlan()}
          {:else if w.id === 'vitals'}{@render wVitals()}
          {:else if w.id === 'history'}{@render wHistory()}
          {:else if w.id === 'disks'}{@render wDisks()}
          {:else if w.id === 'services'}{@render wServices()}
          {:else if w.id === 'sites'}<WSites />
          {:else if w.id === 'ssl'}<WSSL />
          {:else if w.id === 'backup_plans'}<WBackupPlans />
          {:else if w.id === 'backups'}<WBackups />
          {:else if w.id === 'updates'}<WUpdates />
          {:else if w.id === 'tasks'}<WTasks />
          {:else if w.id === 'activity'}<WActivity />
          {/if}
        </div>
      {/each}
    </div>
    {#if editing}
      <section class="panel add">
        <div class="panel-head"><h2><Plus size={18} aria-hidden="true" /> {t('w.add')}</h2></div>
        <div class="panel-body">
          {#if unused.length}
            <div class="add-list">
              {#each unused as w}
                <button class="btn" onclick={() => add(w)}><Plus size={15} aria-hidden="true" /> {t('w.name.' + w.id)}</button>
              {/each}
            </div>
          {:else}
            <p class="muted">{t('w.all_added')}</p>
          {/if}
        </div>
      </section>
    {/if}
  {/if}
</div>

<style>
  .quick {display:flex;flex-wrap:wrap;gap:.45rem;margin-right:auto}
  .dash-tools {
    flex-wrap:wrap;
    display: flex;
    justify-content: flex-end;
    gap: 0.5rem;
    margin-bottom: -0.5rem;
  }
  .widgets {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 1.25rem;
    align-items: start;
  }
  .cell {
    min-width: 0;
    display: grid;
    gap: 0.4rem;
  }
  .cell.wide {
    grid-column: 1 / -1;
  }
  .cell.editing {
    outline: 1px dashed var(--line-strong);
    outline-offset: 4px;
    border-radius: var(--r-lg);
  }
  .tools {
    display: flex;
    align-items: center;
    gap: 0.2rem;
  }
  .tool-name {
    margin-right: auto;
    font-weight: 500;
    color: var(--ink-2);
  }
  .tools [aria-pressed='true'] {
    color: var(--brand);
  }
  .add-list {
    display: flex;
    flex-wrap: wrap;
    gap: 0.5rem;
  }
  .cell :global(.body) {
    display: grid;
    gap: 0.6rem;
    justify-items: start;
  }
  .cell :global(.body p) {
    margin: 0;
  }
  .cell :global(.big) {
    font-family: var(--font-display);
    font-size: 2.2rem;
    font-weight: 500;
    line-height: 1;
  }
  .cell :global(.big span) {
    font-size: 1.2rem;
  }
  .cell :global(.list) {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: 0.5rem;
    width: 100%;
  }
  .cell :global(.list li) {
    display: flex;
    align-items: center;
    gap: 0.6rem;
    min-width: 0;
    flex-wrap: wrap;
  }
  .cell :global(.list .grow) {
    flex: 1;
    min-width: 0;
    overflow-wrap: anywhere;
  }
  .cell :global(.crit) {
    color: var(--crit-text);
  }
  .cell :global(.warn) {
    color: var(--warn-text);
  }
  .cell :global(h2) {
    display: flex;
    align-items: center;
    gap: 0.5rem;
  }
  .plan-grid {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(9rem, 1fr));
    gap: 0.8rem 1.2rem;
  }
  .plan-item {
    display: grid;
    gap: 0.2rem;
    align-content: start;
  }
  .issues {
    margin: 0;
    padding: 0;
    list-style: none;
    display: grid;
    gap: 0.2rem;
  }
  .issues li.critical {
    font-weight: 600;
  }
  .host {
    display: grid;
    gap: 0.75rem;
  }
  .hostname {
    font-family: var(--font-display);
    font-weight: 600;
    font-size: clamp(1.6rem, 4.2vw, 2.6rem);
    line-height: 1.05;
    letter-spacing: -0.02em;
    overflow-wrap: anywhere;
  }
  .facts {
    margin: 0;
    display: flex;
    flex-wrap: wrap;
    gap: 0.4rem 2rem;
  }
  .facts div {
    display: grid;
    min-width: 0;
  }
  .facts dt {
    font-size: 0.75rem;
    color: var(--ink-3);
  }
  .facts dd {
    margin: 0;
    font-weight: 500;
    font-size: 0.875rem;
  }
  .ips {
    overflow-wrap: anywhere;
  }

  .vitals {
    display: grid;
    grid-template-columns: repeat(4, minmax(0, 1fr));
  }
  .vital {
    display: grid;
    gap: 0.45rem;
    padding: 1rem 1.1rem 1.1rem;
    align-content: start;
  }
  .vital + .vital {
    border-left: 1px solid var(--line);
  }
  .v-label {
    font-size: 0.8125rem;
    font-weight: 500;
    color: var(--ink-2);
  }
  .v-value {
    font-family: var(--font-display);
    font-size: 1.6rem;
    font-weight: 500;
    line-height: 1.1;
    letter-spacing: -0.02em;
  }
  .v-sub {
    min-height: 1.2em;
    /* Keeps the spaces between load averages, still wraps on a phone. */
    white-space: pre-wrap;
    overflow-wrap: anywhere;
  }

  .charts {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 1.75rem 2rem;
  }

  .disks {
    list-style: none;
    margin: 0;
    padding: 0;
  }
  .disks li {
    display: grid;
    gap: 0.4rem;
    padding: 0.85rem 1.1rem;
  }
  .disks li + li {
    border-top: 1px solid var(--line);
  }
  .disk-top {
    display: flex;
    align-items: baseline;
    gap: 0.6rem;
    min-width: 0;
  }
  .disk-top strong {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .disk-num {
    margin-left: auto;
    font-size: 0.875rem;
    white-space: nowrap;
  }
  .services .panel-body {
    display: grid;
    gap: 0.5rem;
    justify-items: start;
  }
  .svc-big {
    font-family: var(--font-display);
    font-size: 2.2rem;
    font-weight: 500;
    line-height: 1;
  }
  .svc-big span {
    font-size: 1.2rem;
  }
  .failed {
    color: var(--crit-text);
    font-weight: 500;
  }
  .services .btn {
    margin-top: 0.4rem;
  }

  @media (max-width: 1100px) {
    .charts {
      grid-template-columns: minmax(0, 1fr);
    }
  }
  @media (max-width: 860px) {
    .vitals {
      grid-template-columns: repeat(2, minmax(0, 1fr));
    }
    .vital:nth-child(3) {
      border-left: 0;
    }
    .vital:nth-child(n + 3) {
      border-top: 1px solid var(--line);
    }
    .widgets {
      grid-template-columns: minmax(0, 1fr);
    }
  }
  @media (max-width: 600px) {
    .panel-head {
      flex-wrap: wrap;
    }
    .segmented {
      width: 100%;
    }
    .segmented button {
      flex: 1;
      min-height: 36px;
    }
    .v-value {
      font-size: 1.35rem;
    }
  }
</style>
