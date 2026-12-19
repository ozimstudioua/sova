<script>
  import { retrySSL } from '../lib/ssl.js';
  import { modulePage } from '../lib/siteModules.js';
  import { onDestroy } from 'svelte';
  import { Plus, ExternalLink, Trash2, Lock, LockKeyhole, ChartNoAxesColumn, Gauge, PanelsTopLeft, Search, User } from '@lucide/svelte';
  import SortTh from '../components/SortTh.svelte';
  import { matches, comparer, ownerGroups, remembered, remember } from '../lib/listing.js';
  import Dialog from '../components/Dialog.svelte';
  import Creds from '../components/Creds.svelte';
  import ModePicker from '../components/ModePicker.svelte';
  import SiteStatus from '../components/SiteStatus.svelte';
  import SiteDetail from './SiteDetail.svelte';
  import Owners from './Owners.svelte';
  import SiteDns from './SiteDns.svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { route, link, navigate } from '../lib/router.svelte.js';
  import { bytes } from '../lib/format.js';
  import { session } from '../lib/session.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import { toAsciiHost, ownerFromDomain } from '../lib/idn.js';

  const detailId = $derived(Number((route.path.match(/^\/sites\/(\d+)/) || [])[1]) || null);
  const isAdmin = $derived(session.user?.role === 'admin');

  function openTool(name) {
    const m = session.modules.find(m => m.name === name);
    navigate(m && modulePage(m) ? '/' + name : '/sites?' + name + '=1');
  }

  let tab = $state('sites');
  let sites = $state(null);
  let error = $state(null);
  let stack = $state(null);
  let owners = $state([]);
  let panelUsers = $state([]);

  async function load() {
    try {
      sites = await api.get('/sites?shared=1');
      error = null;
    } catch (e) {
      error = e;
    }
  }
  const timer = setInterval(() => {
    if (!document.hidden && !detailId && sites?.some((s) => s.status === 'pending' || s.status === 'deleting' || s.ssl_status === 'pending')) load();
  }, 2500);
  // The monitor checks every minute: show what it found.
  const healthTimer = setInterval(() => !document.hidden && !detailId && load(), 60000);
  onDestroy(() => {
    clearInterval(timer);
    clearInterval(healthTimer);
  });

  $effect(() => {
    if (!detailId) load();
  });

  // ---- search, sorting, the owners' tree ----
  let q = $state('');
  let sort = $state(remembered('sites.sort', { key: 'domain', dir: 1 }));
  let byOwner = $state(remembered('sites.tree', false));
  $effect(() => remember('sites.sort', sort));
  $effect(() => remember('sites.tree', byOwner));
  const modeText = (s) => t('site.mode.' + s.mode) + (s.mode === 'php_fpm' || s.mode === 'apache' ? ' ' + s.php_version : '');
  const sortKeys = {
    domain: (s) => s.domain,
    status: (s) => (s.enabled === false ? 'z' : '') + s.status,
    mode: modeText,
    owner: (s) => s.owner,
    traffic: (s) => s.traffic_month || 0,
  };
  const shown = $derived((sites || []).filter((s) => matches(q, s.domain, s.aliases, s.owner, modeText(s))).sort(comparer(sortKeys[sort.key] || sortKeys.domain, sort.dir)));
  const ownerCount = $derived(new Set((sites || []).map((s) => s.owner)).size);
  const groups = $derived(byOwner ? ownerGroups(shown) : null);
  // Who manages an owner's sites in the panel, for the tree (administrators).
  let ownerInfo = $state({});
  $effect(() => {
    if (byOwner && isAdmin && !Object.keys(ownerInfo).length)
      api
        .get('/sysusers')
        .then((list) => (ownerInfo = Object.fromEntries(list.map((o) => [o.name, o.panel_login || '']))))
        .catch(() => {});
  });

  async function retryCert(s) {
    s.ssl_status = 'pending';
    try {
      await retrySSL(s.id);
    } catch (e) {
      toast(errorText(e), 'error');
    }
    load();
  }

  // ---- create ----
  let open = $state(false);
  let busy = $state(false);
  let formError = $state('');
  let made = $state(null); // the new owner's way in to the files
  const blank = () => ({ domain: '', www: 'redirect', aliases: '', mode: 'php_fpm', php_version: '', proxy_port: 3000, redirect_url: '', owner: '', owner_user_id: 0, dns: true });
  let f = $state(blank());
  let ownerTouched = $state(false);
  let dnsOn = $state(false);

  async function openCreate() {
    formError = '';
    ownerTouched = false;
    f = blank();
    open = true;
    try {
      stack = await api.get('/stack');
      api.get('/dns').then((d) => (dnsOn = d.status.installed)).catch(() => (dnsOn = false));
      f.php_version = stack.default_php || stack.php.find((p) => p.installed)?.version || '';
      if (isAdmin) {
        [owners, panelUsers] = await Promise.all([api.get('/sysusers'), api.get('/users')]);
      }
    } catch (e) {
      formError = errorText(e);
    }
  }

  const host = $derived(toAsciiHost(f.domain));
  const suggestedOwner = $derived(host ? ownerFromDomain(host) : '');
  const ownerName = $derived(ownerTouched ? f.owner : suggestedOwner);
  const ownerExists = $derived(owners.some((o) => o.name === ownerName));
  const installedPHP = $derived(stack?.php?.filter((p) => p.installed) || []);

  async function create(e) {
    e.preventDefault();
    busy = true;
    formError = '';
    const body = {
      domain: host,
      www: host.startsWith('www.') ? 'none' : f.www,
      aliases: f.aliases.split(/[\s,]+/).map(toAsciiHost).filter(Boolean),
      mode: f.mode,
    };
    if (f.mode === 'php_fpm' || f.mode === 'apache') body.php_version = f.php_version;
    if (f.mode === 'proxy') body.proxy_port = Number(f.proxy_port);
    if (f.mode === 'redirect') body.redirect_url = f.redirect_url.trim();
    if (dnsOn) body.dns = f.dns;
    if (isAdmin) {
      body.owner = ownerName;
      if (!ownerExists && f.owner_user_id) body.owner_user_id = Number(f.owner_user_id);
    }
    try {
      const res = await api.post('/sites', body);
      open = false;
      toast(t('site.created', { d: host }));
      if (res.access) made = res.access;
      navigate('/sites/' + res.id);
    } catch (err) {
      formError = errorText(err);
    } finally {
      busy = false;
    }
  }

  // The site monitor's switch (admins).
  let monitor = $state(null);
  // Whether the monitor's notices would reach this user at all.
  let reach = $state(null);
  api.get('/profile/channels').then((r) => (reach = r)).catch(() => {});
  // svelte-ignore state_referenced_locally (the role does not change while a page is open)
  if (isAdmin) api.get('/monitor').then((r) => (monitor = r.on)).catch(() => {});
  async function setMonitor(e) {
    const on = e.currentTarget.checked;
    try {
      monitor = (await api.put('/monitor', { on })).on;
    } catch (err) {
      e.currentTarget.checked = !on;
      toast(errorText(err), 'error');
    }
  }
</script>

{#if detailId}
  {#key detailId}
    <SiteDetail id={detailId} />
  {/key}
{:else}
  <div class="page">
    <div class="page-head">
      <p>{t(session.user?.guest ? 'share.intro' : 'sites.intro')}</p>
      {#if !session.user?.guest}<button class="btn primary" onclick={openCreate}>
        <Plus size={17} aria-hidden="true" />
        {t('sites.create')}
      </button>{/if}
    </div>

    {#if session.modules?.some((m) => ['analytics','speed','wordpress'].includes(m.name))}
      <div class="tools">
        {#if session.modules.some((m) => m.name === 'analytics')}
          <button class="btn" onclick={() => openTool('analytics')}><ChartNoAxesColumn size={18} aria-hidden="true" />Analytics</button>
        {/if}
        {#if session.modules.some((m) => m.name === 'speed')}
          <button class="btn" onclick={() => openTool('speed')}><Gauge size={18} aria-hidden="true" />Speed</button>
        {/if}
        {#if session.modules.some((m) => m.name === 'wordpress')}
          <button class="btn" onclick={() => navigate('/sites?wordpress=1')}><PanelsTopLeft size={18} aria-hidden="true" />WordPress Pro</button>
        {/if}
      </div>
    {/if}

    {#if isAdmin}
      <div class="segmented tabs" role="tablist">
        <button role="tab" aria-selected={tab === 'sites'} onclick={() => (tab = 'sites')}>{t('sites.tab.sites')}</button>
        <button role="tab" aria-selected={tab === 'owners'} onclick={() => (tab = 'owners')}>{t('sites.tab.owners')}</button>
        <button role="tab" aria-selected={tab === 'dns'} onclick={() => (tab = 'dns')}>{t('sites.tab.dns')}</button>
      </div>
    {/if}

    {#if tab === 'owners' && isAdmin}
      <Owners />
    {:else if tab === 'dns' && isAdmin}
      <SiteDns />
    {:else}
      {#if error}<div class="callout crit" role="alert">{errorText(error)}</div>{/if}
      {#if reach && reach.monitor && reach.channels.length === 0 && sites?.length}
        <div class="callout warn"><span>{t('mon.no_channel')} <a href="/notices" use:link>{t('pay.no_channel_link')}</a></span></div>
      {/if}
      {#if isAdmin && monitor !== null && sites?.length}
        <label class="mon">
          <input type="checkbox" role="switch" checked={monitor} onchange={setMonitor} />
          <span class="mon-text"><strong>{t('mon.title')}</strong><span class="muted small">{monitor ? t('mon.hint') : t('mon.off')}</span></span>
        </label>
      {/if}
      {#if sites?.length}
        <div class="find">
          <label class="search">
            <Search size={16} aria-hidden="true" />
            <input type="search" bind:value={q} placeholder={t('list.search_sites')} aria-label={t('list.search_sites')} autocapitalize="none" spellcheck="false" />
          </label>
          {#if ownerCount > 1}
            <label class="check tree-switch">
              <input type="checkbox" role="switch" bind:checked={byOwner} />
              <span>{t('sites.by_owner')}</span>
            </label>
          {/if}
          {#if q}<span class="muted small">{t('list.found', { n: shown.length, all: sites.length })}</span>{/if}
        </div>
      {/if}
      {#if sites && sites.length === 0}
        <div class="panel empty">
          <p>{t(session.user?.guest ? 'share.none' : 'sites.empty')}</p>
          {#if !session.user?.guest}<button class="btn primary" onclick={openCreate}><Plus size={17} aria-hidden="true" />{t('sites.create')}</button>{/if}
        </div>
      {:else if sites}
        <div class="panel">
          <table class="table">
            <thead>
              <tr>
                <SortTh label={t('sites.col.domain')} key="domain" bind:sort />
                <SortTh label={t('sites.col.status')} key="status" bind:sort />
                <SortTh label={t('sites.col.mode')} key="mode" bind:sort />
                {#if !groups}<SortTh label={t('sites.col.owner')} key="owner" bind:sort />{/if}
                <SortTh label={t('sites.col.traffic')} key="traffic" bind:sort class="num" />
                <th><span class="sr-only">{t('site.open')}</span></th>
              </tr>
            </thead>
            <tbody>
              {#if !shown.length}
                <tr><td colspan="6" class="muted">{t('list.nothing')}</td></tr>
              {/if}
              {#each groups || [{ owner: '', sites: shown }] as g (g.owner)}
                {#if groups}
                  <tr class="group">
                    <td colspan="5">
                      <User size={15} aria-hidden="true" />
                      <strong class="mono">{g.owner}</strong>
                      <span class="muted small">· {t('sites.n_sites', { n: g.sites.length })}{#if isAdmin && g.owner in ownerInfo} · {ownerInfo[g.owner] ? t('sites.managed_by', { u: ownerInfo[g.owner] }) : t('sites.managed_admin')}{/if}</span>
                    </td>
                  </tr>
                {/if}
              {#each g.sites as s (s.id)}
                <tr class:child={!!groups}>
                  <td>
                    <a class="domain" href="/sites/{s.id}" use:link>{s.domain}</a>
                    {#if s.ssl_not_after > 0}<span class="lock" title="HTTPS"><Lock size={13} aria-label="HTTPS" /></span>{/if}
                    {#if s.staging_of}<span class="copy-tag">{t('stg.copy')}</span>{/if}
                    {#if s.access}<span class="copy-tag">{t('share.tag')}</span>{/if}
                    {#if s.auth_user}<span class="lock" title={t('auth.title')}><LockKeyhole size={13} aria-label={t('auth.title')} /></span>{/if}
                    {#if s.aliases.length}<div class="muted small">+ {s.aliases.join(', ')}</div>{/if}
                    {#if !s.access && s.ssl_status === 'error'}<div class="small cert">{t('ssl.failed')} · <button class="btn sm ghost" onclick={() => retryCert(s)}>{t('ssl.retry')}</button></div>{:else if s.ssl_status === 'pending'}<div class="muted small" role="status">{t('ssl.pending')}</div>{/if}
                  </td>
                  <td data-label={t('sites.col.status')}><SiteStatus site={s} /></td>
                  <td data-label={t('sites.col.mode')}>
                    {t('site.mode.' + s.mode)}{#if s.mode === 'php_fpm' || s.mode === 'apache'}&nbsp;{s.php_version}{/if}
                  </td>
                  {#if !groups}<td data-label={t('sites.col.owner')} class="mono small">{s.owner}</td>{/if}
                  <td data-label={t('sites.col.traffic')} class="num small"><a class="traffic" href="/sites/{s.id}?tab=traffic" use:link>{s.traffic_month ? bytes(s.traffic_month) : '—'}</a></td>
                  <td class="actions">
                    <a class="btn sm ghost icon" href="{s.ssl_not_after > 0 ? 'https' : 'http'}://{s.domain}/" target="_blank" rel="noopener noreferrer" aria-label="{t('site.open')}: {s.domain}" title={t('site.open')}>
                      <ExternalLink size={16} aria-hidden="true" />
                    </a>
                    {#if !s.access && s.status !== 'deleting'}<a class="btn sm ghost icon del" href="/sites/{s.id}?delete=1" use:link aria-label="{t('site.delete')}: {s.domain}" title={t('site.delete')}><Trash2 size={16} aria-hidden="true" /></a>{/if}
                  </td>
                </tr>
              {/each}
              {/each}
            </tbody>
          </table>
        </div>
      {:else if !error}
        <p class="muted">{t('loading')}</p>
      {/if}
    {/if}
  </div>
{/if}

<Dialog open={!!made} onclose={() => (made = null)} title={t('access.made_title')}>
  {#if made}
    <p class="muted">{t('access.made')}</p>
    <Creds {...made} />
  {/if}
  {#snippet actions()}
    <button class="btn primary" onclick={() => (made = null)}>{t('close')}</button>
  {/snippet}
</Dialog>

<Dialog bind:open title={t('sites.create')}>
  <form id="site-create" class="form" onsubmit={create}>
    <label class="field">
      <span>{t('site.domain')}</span>
      <input bind:value={f.domain} required placeholder="example.com" autocapitalize="none" spellcheck="false" inputmode="url" />
      <span class="hint">
        {#if host && host !== f.domain.trim().toLowerCase()}<span class="mono">{host}</span>.{/if}
        {t('site.domain_hint')}
        {#if session.ip}{t('site.domain_ip', { ip: session.ip })}{/if}
      </span>
    </label>

    {#if host && !host.startsWith('www.')}
      <label class="field">
        <span>{t('site.www')}</span>
        <select bind:value={f.www}>
          <option value="redirect">{t('site.www.redirect', { d: host })}</option>
          <option value="alias">{t('site.www.alias', { d: host })}</option>
          <option value="none">{t('site.www.none')}</option>
        </select>
      </label>
    {/if}

    <ModePicker bind:value={f.mode} apache={stack?.apache !== false} />

    {#if f.mode === 'php_fpm' || f.mode === 'apache'}
      <label class="field">
        <span>{t('site.php_version')}</span>
        <select bind:value={f.php_version}>
          {#each installedPHP as p}
            <option value={p.version}>PHP {p.version}{p.default ? ` (${t('php.default')})` : ''}</option>
          {/each}
        </select>
      </label>
    {:else if f.mode === 'proxy'}
      <label class="field">
        <span>{t('site.proxy_port')}</span>
        <input type="number" min="1024" max="65535" bind:value={f.proxy_port} required />
        <span class="hint">{t('site.proxy_port_hint')}</span>
      </label>
    {:else if f.mode === 'redirect'}
      <label class="field">
        <span>{t('site.redirect_url')}</span>
        <input type="url" bind:value={f.redirect_url} required placeholder="https://example.com/" spellcheck="false" />
        <span class="hint">{t('site.redirect_url_hint')}</span>
      </label>
    {/if}

    {#if dnsOn}
      <label class="check">
        <input type="checkbox" bind:checked={f.dns} />
        <span>{t('site.dns')}<span class="muted small block">{t('site.dns_hint')}</span></span>
      </label>
    {/if}

    <details>
      <summary>{t('site.more')}</summary>
      <div class="form more">
        <label class="field">
          <span>{t('site.aliases')}</span>
          <textarea rows="3" bind:value={f.aliases} spellcheck="false" autocapitalize="none"></textarea>
          <span class="hint">{t('site.aliases_hint')}</span>
        </label>
        {#if isAdmin}
          <label class="field">
            <span>{t('site.owner')}</span>
            <input
              value={ownerName}
              oninput={(e) => {
                ownerTouched = true;
                f.owner = e.currentTarget.value;
              }}
              list="owners"
              autocapitalize="none"
              spellcheck="false"
              maxlength="31"
            />
            <datalist id="owners">
              {#each owners as o}<option value={o.name}></option>{/each}
            </datalist>
            <span class="hint">{t('site.owner_hint')}</span>
          </label>
          {#if !ownerExists}
            <label class="field">
              <span>{t('site.owner_access')}</span>
              <select bind:value={f.owner_user_id}>
                <option value={0}>{t('site.owner_access_none')}</option>
                {#each panelUsers.filter((u) => u.role !== 'admin') as u}<option value={u.id}>{u.login}</option>{/each}
              </select>
            </label>
          {/if}
        {/if}
      </div>
    </details>

    {#if formError}<p class="error" role="alert">{formError}</p>{/if}
  </form>
  {#snippet actions()}
    <button class="btn" onclick={() => (open = false)}>{t('cancel')}</button>
    <button class="btn primary" form="site-create" disabled={busy || !host}>{t('sites.create')}</button>
  {/snippet}
</Dialog>

<style>
  .cert {
    color: var(--crit-text);
  }
  .del {
    color: var(--crit-text);
  }
  .tools {
    display: flex;
    flex-wrap: wrap;
    gap: .5rem;
  }
  .tools :global(svg) { color: var(--brand); }

  .tabs {
    justify-self: start;
  }
  .domain {
    font-weight: 600;
    color: var(--ink);
    text-decoration: none;
    overflow-wrap: anywhere;
  }
  .lock {
    margin-left: 0.3rem;
    color: var(--good-text);
    vertical-align: -1px;
  }
  .domain:hover {
    color: var(--brand);
    text-decoration: underline;
  }
  .mono {
    font-family: ui-monospace, 'SF Mono', Menlo, Consolas, monospace;
  }
  .empty {
    display: grid;
    justify-items: start;
    gap: 1rem;
    padding: 1.5rem;
    color: var(--ink-2);
  }
  .form {
    display: grid;
    gap: 0.9rem;
  }
  .more {
    margin-top: 0.8rem;
  }
  summary {
    cursor: pointer;
    color: var(--brand);
    font-weight: 500;
  }
  .error {
    color: var(--crit-text);
    font-size: 0.875rem;
  }
  .check {
    display: flex;
    gap: 0.6rem;
    align-items: flex-start;
    cursor: pointer;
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
  :global(dialog:has(#site-create)) {
    width: min(620px, calc(100vw - 32px));
  }
  .mon {
    display: flex;
    gap: 0.75rem;
    align-items: flex-start;
    margin: 0 0 0.9rem;
    cursor: pointer;
    max-width: 52rem;
  }
  .mon-text {
    display: grid;
    gap: 0.1rem;
  }
  .mon input {
    flex: none;
    appearance: none;
    width: 34px;
    height: 20px;
    min-height: 20px;
    margin: 0.1rem 0 0;
    padding: 0;
    border: 0;
    border-radius: 999px;
    background: var(--line-strong);
    position: relative;
    cursor: pointer;
    transition: background 0.15s;
  }
  .mon input::after {
    content: '';
    position: absolute;
    top: 3px;
    left: 3px;
    width: 14px;
    height: 14px;
    border-radius: 50%;
    background: #fff;
    transition: transform 0.15s;
  }
  .mon input:checked {
    background: var(--brand);
  }
  .mon input:checked::after {
    transform: translateX(14px);
  }
  .mon input:focus-visible {
    outline: 2px solid var(--brand);
    outline-offset: 2px;
  }
  .copy-tag {
    margin-left: 0.4rem;
    padding: 0.05rem 0.45rem;
    border-radius: 999px;
    background: var(--brand-soft);
    color: var(--brand);
    font-size: 0.75rem;
    font-weight: 500;
  }
</style>
