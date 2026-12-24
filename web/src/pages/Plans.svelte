<script>
  import { siteModules } from '../lib/siteModules.js';
  import { session } from '../lib/session.svelte.js';
  import { Plus, Pencil, Trash2, Package, Unlink } from '@lucide/svelte';
  import Dialog from '../components/Dialog.svelte';
  import AccessSelect from '../components/AccessSelect.svelte';
  import AccessPending from '../components/AccessPending.svelte';
  import { confirmAction } from '../components/Confirm.svelte';
  import { api } from '../lib/api.js';
  import { locale } from '../lib/format.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { toast } from '../lib/toast.svelte.js';

  const docker = $derived(session.modules?.find((m) => m.name === 'docker' && m.clients));
  const ai = $derived(session.modules?.find((m) => m.name === 'ai'));
  const limits = ['sites', 'databases', 'ftp', 'mail_domains', 'mailboxes', 'dns_zones', 'cron'];
  // PHP caps per site, with the server's defaults shown when empty.
  const phpCaps = [
    ['php_memory_mb', 512, 16384],
    ['php_workers', 10, 500],
    ['php_time', 300, 86400],
    ['upload_mb', 256, 10240],
  ];

  let data = $state(null);
  let error = $state(null);
  async function load() {
    try {
      data = await api.get('/plans');
      error = null;
    } catch (e) {
      error = e;
    }
  }
  load();

  let ed = $state(null);
  let edError = $state('');
  function open(p) {
    ed = p
      ? { ...p, disk_gb: p.disk_mb ? +(p.disk_mb / 1024).toFixed(2) : '', disk_gb0: p.disk_mb ? +(p.disk_mb / 1024).toFixed(2) : '', price_m: p.price ? p.price / 100 : '' }
      : { id: 0, name: '', public: true, description: '', sites: 5, databases: 5, ftp: 5, mail_domains: 5, mailboxes: 50, dns_zones: 5, cron: 10, disk_gb: 10, ssh: 'sftp', analytics: false, speed: false, replay: false, dbdoctor: false, siteaudit: false, antispam: false, diskanalyzer: false, cloudflare: false, wordpress: false, ai: false };
    for (const k of limits) if (ed[k] === 0) ed[k] = '';
    for (const [k] of phpCaps) if (!ed[k]) ed[k] = '';
    for (const k of ['cpu_percent', 'memory_mb', 'docker_apps', 'docker_memory_mb', 'traffic_gb', 'db_connections', 'db_seconds']) if (!ed[k]) ed[k] = '';
    edError = '';
  }
  async function save(e) {
    e.preventDefault();
    // The exact megabytes unless the field was changed: rounding to
    // hundredths of a GB would turn a small quota into 0, no limit.
    const disk_mb = ed.id && ed.disk_gb === ed.disk_gb0 ? ed.disk_mb : Math.round((Number(ed.disk_gb) || 0) * 1024);
    const body = { name: ed.name.trim(), disk_mb, ssh: ed.ssh, analytics: !!ed.analytics, speed: !!ed.speed, replay: !!ed.replay, dbdoctor: !!ed.dbdoctor, siteaudit: !!ed.siteaudit, antispam: !!ed.antispam, diskanalyzer: !!ed.diskanalyzer, cloudflare: !!ed.cloudflare, wordpress: !!ed.wordpress, ai: !!ed.ai };
    for (const k of limits) body[k] = Number(ed[k]) || 0;
    for (const [k] of phpCaps) body[k] = Number(ed[k]) || 0;
    body.cpu_percent = Number(ed.cpu_percent) || 0;
    body.memory_mb = Number(ed.memory_mb) || 0;
    body.db_connections = Number(ed.db_connections) || 0;
    body.db_seconds = Number(ed.db_seconds) || 0;
    body.traffic_gb = Number(ed.traffic_gb) || 0;
    body.docker_apps = Number(ed.docker_apps) || 0;
    body.docker_memory_mb = Number(ed.docker_memory_mb) || 0;
    body.price = Math.round((Number(ed.price_m) || 0) * 100);
    body.public = !!ed.public;
    body.description = ed.description || '';
    try {
      if (ed.id) await api.put('/plans/' + ed.id, body);
      else await api.post('/plans', body);
      ed = null;
      toast(t('saved'));
      load();
    } catch (err) {
      edError = errorText(err);
    }
  }
  async function remove(p) {
    const text = p.users ? t('plans.delete_used', { n: p.name, c: p.users }) : t('plans.delete_confirm', { n: p.name });
    if (!(await confirmAction(text, t('delete'), true))) return;
    try {
      await api.del('/plans/' + p.id);
      load();
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }
  async function unlink(p) {
    if (!(await confirmAction(t('plans.unlink_confirm', { n: p.name }), t('plans.unlink'), true))) return;
    try {
      await api.post('/plans/' + p.id + '/unlink');
      load();
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }
  const lim = (v) => (v ? v : '∞');
  const disk = (mb) => (mb ? (mb >= 1024 ? +(mb / 1024).toFixed(1) + ' ' + t('unit.GB') : mb + ' ' + t('unit.MB')) : '∞');
</script>

<div class="page">
  <div class="page-head">
    <p>{t('plans.intro')}</p>
    <button class="btn primary" onclick={() => open(null)}><Plus size={17} aria-hidden="true" />{t('plans.create')}</button>
  </div>
  {#if error}<div class="callout crit" role="alert">{errorText(error)}</div>{/if}
  <AccessPending tick={data} />

  {#if data}
    {#if !data.plans.length}
      <div class="panel panel-body empty"><Package size={26} aria-hidden="true" /><p>{t('plans.empty')}</p></div>
    {:else}
      <div class="panel scroll">
        <table class="table">
          <thead>
            <tr>
              <th>{t('plans.col.plan')}</th>
              {#each limits as k}<th class="num">{t('plans.lim.' + k)}</th>{/each}
              <th class="num">{t('plans.lim.disk')}</th>
              <th class="num">{t('plans.lim.cpu')}</th>
              <th class="num">{t('plans.lim.ram')}</th>
              <th class="num">{t('plans.col.users')}</th>
              <th class="num">{t('plans.price')}</th>
              <th><span class="sr-only">{t('edit')}</span></th>
            </tr>
          </thead>
          <tbody>
            {#each data.plans as p (p.id)}
              <tr>
                <td><strong>{p.name}</strong>{#if p.cluster}<div class="muted small">{t('plans.cluster')}</div>{/if}{#if p.ssh !== 'sftp'}<div class="muted small">{t('access.tag.' + p.ssh)}</div>{/if}{#if p.analytics}<div class="muted small">SOVA Analytics</div>{/if}{#if p.speed}<div class="muted small">SOVA Speed</div>{/if}{#if p.dbdoctor}<div class="muted small">SOVA DB Doctor</div>{/if}{#if p.siteaudit}<div class="muted small">SOVA Site Audit</div>{/if}{#if p.antispam}<div class="muted small">SOVA Antispam</div>{/if}{#if p.replay}<div class="muted small">SOVA Replay</div>{/if}{#if p.cloudflare}<div class="muted small">SOVA Cloudflare</div>{/if}{#if p.diskanalyzer}<div class="muted small">SOVA Disk Analyzer</div>{/if}{#if p.wordpress}<div class="muted small">SOVA WordPress Pro</div>{/if}{#if p.ai}<div class="muted small">SOVA AI</div>{/if}{#if p.docker_apps}<div class="muted small">Docker: {p.docker_apps}</div>{/if}{#if p.db_connections || p.db_seconds}<div class="muted small">{t('plans.db')}: {[p.db_connections && t('plans.db_conns_n', { n: p.db_connections }), p.db_seconds && t('plans.db_seconds_n', { n: p.db_seconds })].filter(Boolean).join(', ')}</div>{/if}{#if p.traffic_gb}<div class="muted small">{t('limit.traffic')}: {disk(p.traffic_gb * 1024)}</div>{/if}</td>
                {#each limits as k}<td class="num" data-label={t('plans.lim.' + k)}>{lim(p[k])}</td>{/each}
                <td class="num" data-label={t('plans.lim.disk')}>{disk(p.disk_mb)}</td>
                <td class="num" data-label={t('plans.lim.cpu')}>{p.cpu_percent ? p.cpu_percent + '%' : '∞'}</td>
                <td class="num" data-label={t('plans.lim.ram')}>{disk(p.memory_mb)}</td>
                <td class="num" data-label={t('plans.col.users')}>{p.users}</td>
                <td class="num" data-label={t('plans.price')}>{p.price ? (p.price / 100).toLocaleString(locale()) + ' ' + data.currency : '—'}</td>
                <td class="actions">
                  {#if p.cluster}
                    <button class="btn sm ghost icon" onclick={() => unlink(p)} aria-label="{t('plans.unlink')}: {p.name}" title={t('plans.unlink')}><Unlink size={15} aria-hidden="true" /></button>
                  {:else}
                    <button class="btn sm ghost icon" onclick={() => open(p)} aria-label="{t('edit')}: {p.name}" title={t('edit')}><Pencil size={15} aria-hidden="true" /></button>
                    <button class="btn sm ghost icon" onclick={() => remove(p)} aria-label="{t('delete')}: {p.name}" title={t('delete')}><Trash2 size={15} aria-hidden="true" /></button>
                  {/if}
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
      {#if data.plans.some((p) => p.cluster)}<p class="muted small">{t('plans.cluster_note')}</p>{/if}
    {/if}

    <section class="panel panel-body quota">
      <h2>{t('plans.quota_title')}</h2>
      {#if data.quota.enabled}
        <p class="ok">{t('plans.quota_on', { m: data.quota.mount })}</p>
      {:else}
        <p class="muted">{t('plans.quota_off')}</p>
      {/if}
    </section>
  {:else if !error}
    <p class="muted">{t('loading')}</p>
  {/if}
</div>

<Dialog open={!!ed} onclose={() => (ed = null)} title={ed?.id ? t('plans.edit') : t('plans.create')}>
  {#if ed}
    <form id="plan-ed" class="form" onsubmit={save}>
      <div class="grid2">
        <label class="field"><span>{t('plans.name')}</span><input bind:value={ed.name} required maxlength="60" /></label>
        <label class="field">
          <span>{t('plans.price')}, {data.currency}</span>
          <input type="number" min="0" step="0.01" bind:value={ed.price_m} placeholder="0" />
        </label>
      </div>
      {#if session.billing}
        <label class="check">
          <input type="checkbox" bind:checked={ed.public} />
          <span><strong>{t('plans.public')}</strong><br /><span class="muted small">{t('plans.public_hint')}</span></span>
        </label>
        <label class="field">
          <span>{t('plans.description')}</span>
          <textarea rows="2" maxlength="1000" bind:value={ed.description} placeholder={t('plans.description_ph')}></textarea>
        </label>
      {/if}
      <div class="grid2">
        {#each limits as k}
          <label class="field">
            <span>{t('plans.lim.' + k)}</span>
            <input type="number" min="0" max="100000" bind:value={ed[k]} placeholder="∞" />
          </label>
        {/each}
        <label class="field">
          <span>{t('plans.lim.disk')}, {t('unit.GB')}</span>
          <input type="number" min="0" step="0.5" max={data?.disk_max_mb ? Math.floor(data.disk_max_mb / 1024 * 10) / 10 : undefined} bind:value={ed.disk_gb} placeholder="∞" />
          {#if data?.disk_max_mb}<span class="muted small">{t('plans.disk_max', { n: (data.disk_max_mb / 1024).toFixed(1) })}</span>{/if}
        </label>
        <label class="field">
          <span>{t('plans.lim.traffic')}, {t('unit.GB')}</span>
          <input type="number" min="0" max="1048576" bind:value={ed.traffic_gb} placeholder="∞" />
          <span class="muted small">{t('plans.traffic_hint')}</span>
        </label>
      </div>
      <p class="hint muted small">{t('plans.hint')}</p>
      <AccessSelect bind:value={ed.ssh} />
      {#each siteModules as m}
        {#if session.modules?.some((item) => item.name === m.name && item.clients)}
          <label class="check">
            <input type="checkbox" bind:checked={ed[m.name]} />
            <strong>{m.title}</strong>
          </label>
        {/if}
      {/each}
      {#if ai}
        <label class="check">
          <input type="checkbox" bind:checked={ed.ai} disabled={!ai.clients} />
          <span><strong>{t('plans.ai')}</strong><br /><span class="muted small">{t(ai.clients ? 'ai.hint' : 'ai.old', { v: ai.version })}</span></span>
        </label>
      {/if}
      <fieldset class="caps">
        <legend>{t('plans.php')}</legend>
        <div class="grid2">
          {#each phpCaps as [k, def, max]}
            <label class="field">
              <span>{t('plans.lim.' + k)}</span>
              <input type="number" min="0" {max} bind:value={ed[k]} placeholder={String(def)} />
            </label>
          {/each}
        </div>
        <p class="hint muted small">{t('plans.php_hint')}</p>
      </fieldset>
      <fieldset class="caps">
        <legend>{t('plans.res')}</legend>
        <div class="grid2">
          <label class="field">
            <span>{t('plans.lim.cpu_percent')}</span>
            <input type="number" min="0" max="102400" step="5" bind:value={ed.cpu_percent} placeholder="∞" />
          </label>
          <label class="field">
            <span>{t('plans.lim.memory_mb')}</span>
            <input type="number" min="0" step="64" bind:value={ed.memory_mb} placeholder="∞" />
          </label>
        </div>
        <p class="hint muted small">{t('plans.res_hint')}</p>
      </fieldset>
      <fieldset class="caps">
        <legend>{t('plans.db')}</legend>
        <div class="grid2">
          <label class="field">
            <span>{t('plans.lim.db_connections')}</span>
            <input type="number" min="0" max="10000" bind:value={ed.db_connections} placeholder="∞" />
          </label>
          <label class="field">
            <span>{t('plans.lim.db_seconds')}</span>
            <input type="number" min="0" max="86400" bind:value={ed.db_seconds} placeholder="∞" />
          </label>
        </div>
        <p class="hint muted small">{t('plans.db_hint')}</p>
        <p class="hint muted small">{t('plans.db_hint_time')}</p>
      </fieldset>
      {#if docker}
        <fieldset class="caps">
          <legend>{t('plans.docker')}</legend>
          <div class="grid2">
            <label class="field">
              <span>{t('plans.lim.docker_apps')}</span>
              <input type="number" min="0" max="100" bind:value={ed.docker_apps} placeholder="0" />
            </label>
            <label class="field">
              <span>{t('plans.lim.docker_memory_mb')}</span>
              <input type="number" min="0" step="64" bind:value={ed.docker_memory_mb} placeholder="∞" />
            </label>
          </div>
          <p class="hint muted small">{t('plans.docker_hint')}</p>
        </fieldset>
      {/if}
      {#if edError}<p class="error" role="alert">{edError}</p>{/if}
    </form>
  {/if}
  {#snippet actions()}
    <button class="btn" onclick={() => (ed = null)}>{t('cancel')}</button>
    <button class="btn primary" form="plan-ed">{t('save')}</button>
  {/snippet}
</Dialog>

<style>
  /* thirteen columns: tight, so that the buttons stay in view */
  @media (min-width: 721px) {
    .scroll :is(th, td) {
      padding-inline: 0.45rem;
    }
    .scroll :is(th, td):first-child {
      padding-left: 1.1rem;
    }
    .scroll td {
      white-space: nowrap;
    }
  }
  .scroll {
    overflow-x: auto;
  }
  .caps {
    border: 0;
    padding: 0;
    margin: 0;
  }
  .caps legend {
    font-weight: 600;
    margin-bottom: 0.6rem;
  }
  .form {
    display: grid;
    gap: 1rem;
  }
  .grid2 {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 0.8rem 1rem;
  }
  .empty {
    display: flex;
    gap: 0.8rem;
    align-items: center;
    color: var(--ink-3);
  }
  .empty p {
    margin: 0;
  }
  .quota {
    display: grid;
    gap: 0.4rem;
  }
  .quota p {
    margin: 0;
  }
  .ok {
    color: var(--good-text);
  }
  .error {
    color: var(--crit-text);
    font-size: 0.875rem;
  }
  .num {
    text-align: right;
  }
</style>
