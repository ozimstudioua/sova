<script>
  import { retrySSL } from '../lib/ssl.js';
  import { trashHint, goneText } from '../lib/trash.js';
  import { onDestroy } from 'svelte';
  import { ScanSearch, FolderOpen, Database, Mail, Network, Archive, ArrowLeft, ExternalLink, Power, Trash2, ArrowLeftRight, Copy, RefreshCw, LoaderCircle, CircleAlert } from '@lucide/svelte';
  import Dialog from '../components/Dialog.svelte';
  import ModePicker from '../components/ModePicker.svelte';
  import SiteStatus from '../components/SiteStatus.svelte';
  import SiteSSL from '../components/SiteSSL.svelte';
  import PhpExtra from '../components/PhpExtra.svelte';
  import SiteGit from '../components/SiteGit.svelte';
  import SiteCMS from '../components/SiteCMS.svelte';
  import SiteStaging from '../components/SiteStaging.svelte';
  import SiteTraffic from '../components/SiteTraffic.svelte';
  import SiteShare from '../components/SiteShare.svelte';
  import SiteAuth from '../components/SiteAuth.svelte';
  import SiteMonitor from '../components/SiteMonitor.svelte';
  import { session } from '../lib/session.svelte.js';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { link, navigate, route } from '../lib/router.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import { dateTime } from '../lib/format.js';
  import { toAsciiHost } from '../lib/idn.js';

  let { id } = $props();

  let site = $state(null);
  let error = $state(null);
  let tab = $state('overview');
  function selectTab(key) {
    navigate('/sites/' + id + (key === 'overview' ? '' : '?tab=' + key));
    resetForm();
  }

  // Resolve managed zones on demand. A subdomain can belong to a parent zone.
  async function openDomain(kind) {
    const from = route.path;
    try {
      const data = await api.get('/' + kind);
      if (route.path !== from || tab !== 'overview') return;
      const match = kind === 'dns'
        ? data.zones.filter(z => site.domain === z.name || site.domain.endsWith('.' + z.name))
            .sort((a,b) => b.name.length - a.name.length)[0]
        : data.domains.find(d => d.name === site.domain);
      navigate('/' + kind + (match ? '/' + match.id : ''));
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }
  // The quick search can open another tab of the page already shown.
  $effect(() => {
    const q = new URLSearchParams(route.search).get('tab');
    tab = tabs.includes(q) ? q : 'overview';
  });
  let stack = $state(null);
  let tasks = $state([]);

  const busy = $derived(site && (site.status === 'pending' || site.status === 'deleting'));

  // A failed certificate is shown on every tab, with a way to ask again.
  let certError = $state('');
  let retrying = $state(false);
  const certFailed = $derived(!!site && !site.access && site.ssl_status === 'error');
  $effect(() => {
    if (certFailed) api.get(`/sites/${id}/ssl`).then((d) => (certError = d.certificate?.error || ''), () => {});
  });
  async function retryCert() {
    retrying = true;
    try {
      await retrySSL(id);
      await load();
      loadTasks();
    } catch (err) {
      toast(errorText(err), 'error');
    } finally {
      retrying = false;
    }
  }
  // Page encodings of old sites; UTF-8 is PHP's own default.
  const charsets = ['windows-1251', 'koi8-u', 'koi8-r', 'iso-8859-1', 'windows-1252', 'iso-8859-2', 'windows-1250'];
  // Changed advanced settings; the page encoding has its own field.
  const phpExtra = $derived(form ? Object.keys(form.php.ini).filter((k) => k !== 'default_charset').length + (form.php.pm ? 1 : 0) + (form.php.legacy ? 1 : 0) : 0);
  const usesPHP = $derived(site && (site.mode === 'php_fpm' || site.mode === 'apache'));

  async function load() {
    try {
      const fresh = await api.get('/sites/' + id);
      // A site that just finished applying refreshes the history too.
      if (site && site.status !== fresh.status) loadTasks();
      site = fresh;
      error = null;
    } catch (e) {
      if (e.status === 404 && site?.status === 'deleting') {
        toast(t('site.deleted', { d: site.domain }));
        navigate('/sites', true);
        return;
      }
      error = e;
    }
  }
  async function loadTasks() {
    try {
      tasks = await api.get(`/tasks?site_id=${id}&limit=20`);
    } catch {
      /* history is secondary */
    }
  }
  // The list's delete button comes here: the question opens by itself.
  load().then(() => {
    if (new URLSearchParams(location.search).get('delete') !== '1' || !site || site.access) return;
    history.replaceState(history.state, '', location.pathname);
    askRemove();
  });
  loadTasks();
  api.get('/stack').then((s) => (stack = s)).catch(() => {});

  const timer = setInterval(() => {
    if (!document.hidden && (busy || site?.ssl_status === 'pending')) load();
  }, 1500);
  onDestroy(() => clearInterval(timer));

  // ---- settings forms ----
  let form = $state(null);
  let saving = $state(false);
  let formError = $state('');

  function resetForm() {
    if (!site) return;
    form = {
      aliases: site.aliases.join('\n'),
      www: site.www,
      mode: site.mode,
      php_version: site.php_version,
      php_module: !!site.php_module,
      proxy_port: site.proxy_port || 3000,
      redirect_url: site.redirect_url || '',
      doc_root: site.doc_root,
      max_body_mb: site.max_body_mb,
      memory_limit: site.memory_limit,
      upload_max: site.upload_max,
      max_exec_time: site.max_exec_time,
      max_children: site.max_children,
      show_errors: site.show_errors,
      php: { pm: site.php?.pm || '', max_requests: site.php?.max_requests || null, idle_timeout: site.php?.idle_timeout || null, legacy: !!site.php?.legacy, ini: { ...(site.php?.ini || {}) } },
    };
    formError = '';
  }
  $effect(() => {
    if (site && !form) resetForm();
  });

  async function save(patch) {
    saving = true;
    formError = '';
    try {
      await api.patch('/sites/' + id, patch);
      toast(t('site.saved'));
      await load();
      loadTasks();
      return true;
    } catch (err) {
      formError = errorText(err);
      return false;
    } finally {
      saving = false;
    }
  }

  function saveSettings(e) {
    e.preventDefault();
    const patch = {
      aliases: form.aliases.split(/[\s,]+/).map(toAsciiHost).filter(Boolean),
      www: form.www,
      mode: form.mode,
      doc_root: form.doc_root.trim().replace(/^\/+|\/+$/g, ''),
      max_body_mb: Number(form.max_body_mb),
    };
    if (form.mode === 'php_fpm' || form.mode === 'apache') patch.php_version = form.php_version;
    if (form.php_module !== !!site.php_module) patch.php_module = form.php_module;
    if (form.mode === 'proxy') patch.proxy_port = Number(form.proxy_port);
    if (form.mode === 'redirect') patch.redirect_url = form.redirect_url.trim();
    save(patch);
  }

  function savePHP(e) {
    e.preventDefault();
    save({
      memory_limit: String(form.memory_limit).toUpperCase(),
      upload_max: String(form.upload_max).toUpperCase(),
      max_exec_time: Number(form.max_exec_time),
      max_children: Number(form.max_children),
      show_errors: form.show_errors,
      php: { pm: form.php.pm, max_requests: Number(form.php.max_requests) || 0, idle_timeout: Number(form.php.idle_timeout) || 0, legacy: !!form.php.legacy, ini: form.php.ini },
    });
  }
  let phpMore = $state(false);

  const toggle = () => save({ enabled: !site.enabled });
  const retry = () => save({});

  // ---- delete ----
  // Giving the site (and its subdomains) to another owner account.
  let moveOpen = $state(false);
  let moveBusy = $state(false);
  let moveError = $state('');
  let move = $state({ owner: '', user: 0, subdomains: true });
  let moveOwners = $state([]);
  let moveUsers = $state([]);
  const moveNew = $derived(move.owner.trim() !== '' && !moveOwners.some((o) => o.name === move.owner.trim()));
  async function askMove() {
    move = { owner: '', user: 0, subdomains: true };
    moveError = '';
    moveOpen = true;
    try {
      [moveOwners, moveUsers] = await Promise.all([api.get('/sysusers'), api.get('/users')]);
    } catch {
      /* the names are a convenience */
    }
  }
  async function doMove() {
    moveBusy = true;
    moveError = '';
    try {
      const res = await api.post(`/sites/${id}/transfer`, { owner: move.owner.trim(), owner_user_id: moveNew ? Number(move.user) : 0, subdomains: move.subdomains });
      moveOpen = false;
      toast(t('site.transfer_started', { n: res.sites.length }));
      await load();
      loadTasks();
    } catch (e) {
      moveError = errorText(e);
    } finally {
      moveBusy = false;
    }
  }

  let delOpen = $state(false);
  let delFiles = $state(false);
  let delDBs = $state([]); // {id, name, on}
  let delZone = $state(true);
  let delMail = $state(true);
  let delHint = $state('');
  let deleting = $state(false);
  async function askRemove() {
    delFiles = false;
    delDBs = [];
    delZone = true;
    delMail = site.name_mail_boxes === 0;
    delHint = '';
    delOpen = true;
    const [hint, dbs] = await Promise.all([trashHint(), api.get('/databases').catch(() => null)]);
    delHint = hint;
    delDBs = (dbs?.databases || []).filter((d) => d.site_id === Number(id)).map((d) => ({ id: d.id, name: d.name, on: false }));
  }
  async function remove() {
    const q = new URLSearchParams();
    if (delFiles) q.set('files', '1');
    const dbs = delDBs.filter((d) => d.on).map((d) => d.id);
    if (dbs.length) q.set('db', dbs.join(','));
    if (site.name_zone && delZone) q.set('zone', '1');
    if (site.name_mail_boxes != null && delMail) q.set('mail', '1');
    deleting = true;
    try {
      const res = await api.del(`/sites/${id}${q.size ? '?' + q : ''}`);
      delOpen = false;
      toast(goneText(res, site.domain), 'ok', 7000);
      navigate('/sites', true);
    } catch (err) {
      toast(errorText(err), 'error');
    } finally {
      deleting = false;
    }
  }

  // ---- logs ----
  let logKind = $state('frontend.access');
  let logLines = $state(200);
  let log = $state(null);
  let logBox = $state();
  let live = $state(false);
  let logFilter = $state('');
  let onlyErrors = $state(false);
  const logKinds = $derived(
    ['frontend.access', 'frontend.error']
      .concat(site?.mode === 'apache' ? ['backend.access', 'backend.error'] : [])
      .concat(usesPHP ? ['php.error'] : [])
  );
  const atBottom = () => !logBox || logBox.scrollHeight - logBox.scrollTop - logBox.clientHeight < 40;
  const scrollDown = () => queueMicrotask(() => logBox && (logBox.scrollTop = logBox.scrollHeight));
  async function loadLog() {
    try {
      log = await api.get(`/sites/${id}/log?kind=${logKind}&lines=${logLines}`);
      scrollDown();
    } catch (err) {
      log = { error: errorText(err) };
    }
  }
  async function followLog() {
    if (!log || log.error) return;
    try {
      const r = await api.get(`/sites/${id}/log?kind=${logKind}&lines=${logLines}&from=${log.size || 0}`);
      const stick = atBottom();
      if (r.appended) {
        if (r.lines.length) log.lines = log.lines.concat(r.lines).slice(-5000);
      } else {
        log.lines = r.lines; // rotated: start over from its tail
      }
      log.size = r.size;
      if (stick && r.lines.length) scrollDown();
    } catch {
      /* the next tick tries again */
    }
  }
  $effect(() => {
    if (tab === 'logs') {
      logKind;
      logLines;
      loadLog();
    }
  });
  $effect(() => {
    if (tab !== 'logs' || !live) return;
    const timer = setInterval(followLog, 2000);
    return () => clearInterval(timer);
  });
  // How bad a line is: crit (5xx, errors), warn (4xx, warnings) or ''.
  function level(line, kind) {
    if (kind.endsWith('.access')) {
      const m = line.match(/" (\d{3}) /);
      return m ? (m[1] >= '500' ? 'crit' : m[1] >= '400' ? 'warn' : '') : '';
    }
    if (/\[(error|crit|alert|emerg)\]|PHP (Fatal|Parse) error|Uncaught|:error\]|:crit\]/i.test(line)) return 'crit';
    if (/\[warn\]|:warn\]|PHP (Warning|Deprecated|Notice)/i.test(line)) return 'warn';
    return '';
  }
  const shownLines = $derived.by(() => {
    if (!log?.lines) return [];
    const f = logFilter.trim().toLowerCase();
    const out = [];
    for (const l of log.lines) {
      const lv = level(l, logKind);
      if (onlyErrors && !lv) continue;
      if (f && !l.toLowerCase().includes(f)) continue;
      out.push({ text: l, lv });
    }
    return out;
  });

  async function copy(text) {
    try {
      await navigator.clipboard.writeText(text);
      toast(t('copied'));
    } catch {
      /* needs HTTPS or localhost */
    }
  }

  // Somebody else's site opens only what its owner shared.
  const shared = $derived(site?.access);
  const tabs = $derived(shared ? ['overview', ...(shared.files ? ['git'] : []), 'traffic', 'logs', 'history'] : ['overview', 'ssl', 'php', 'git', 'staging', 'traffic', 'logs', 'history', 'share', 'settings']);
  const scheme = $derived(site?.ssl_not_after > 0 ? 'https' : 'http');
  const docBase = $derived(site?.paths ? site.paths.home + '/data/www/' : '');
</script>

<div class="page">
  <a href="/sites" use:link class="back"><ArrowLeft size={16} aria-hidden="true" />{t('sites.title')}</a>

  {#if error && !site}
    <div class="callout crit" role="alert">{errorText(error)}</div>
  {:else if !site}
    <p class="muted">{t('loading')}</p>
  {:else}
    <header class="head">
      <div class="title">
        <h2 class="domain">{site.domain}</h2>
        <div class="meta">
          <SiteStatus {site} />
          <span class="muted">{t('site.mode.' + site.mode + '.short', { port: site.proxy_port, url: site.redirect_url })}{usesPHP ? `, PHP ${site.php_version}` : ''}</span>
        </div>
      </div>
      <div class="head-actions">
        <a class="btn" href="{scheme}://{site.domain}/" target="_blank" rel="noopener noreferrer">
          <ExternalLink size={16} aria-hidden="true" />{t('site.open')}
        </a>
        {#if !shared}<button class="btn" onclick={toggle} disabled={busy || saving}>
          <Power size={16} aria-hidden="true" />{site.enabled ? t('site.disable') : t('site.enable')}
        </button>
        {#if session.user?.role === 'admin' && site.mode !== 'panel' && site.mode !== 'billing'}<button class="btn icon" onclick={askMove} disabled={site.status !== 'active' && site.status !== 'error'} aria-label={t('site.transfer')} title={t('site.transfer')}>
          <ArrowLeftRight size={16} aria-hidden="true" />
        </button>{/if}
        <button class="btn danger icon" onclick={askRemove} disabled={site.status === 'deleting'} aria-label={t('site.delete')} title={t('site.delete')}>
          <Trash2 size={16} aria-hidden="true" />
        </button>{/if}
      </div>
    </header>

    {#if busy}
      <div class="callout" role="status">
        <LoaderCircle size={18} class="spin" aria-hidden="true" />
        <span>{t('site.pending')}</span>
      </div>
    {:else if site.status === 'error'}
      <div class="callout crit" role="alert">
        <CircleAlert size={18} aria-hidden="true" />
        <div class="err">
          <strong>{t('site.error_title')}</strong>
          <pre>{site.error}</pre>
          {#if !shared}<button class="btn sm" onclick={retry}><RefreshCw size={15} aria-hidden="true" />{t('site.retry')}</button>{/if}
        </div>
      </div>
    {:else if !site.enabled}
      <div class="callout warn">{t('site.disabled_note')}</div>
    {/if}

    {#if certFailed && tab !== 'ssl'}
      <div class="callout crit" role="alert">
        <CircleAlert size={18} aria-hidden="true" />
        <div class="err">
          <strong>{t('ssl.failed')}</strong>
          <span>{certError}</span>
          <button class="btn sm" onclick={retryCert} disabled={retrying}><RefreshCw size={15} aria-hidden="true" />{t('ssl.retry')}</button>
        </div>
      </div>
    {/if}

    <nav class="tabbar" aria-label={site.domain}>
      {#each tabs as k}
        <button class:on={tab === k} aria-current={tab === k ? 'page' : undefined} onclick={() => selectTab(k)}>{t('site.tab.' + k)}</button>
      {/each}
    </nav>

    {#if tab === 'overview'}
      <nav class="shortcuts" aria-label={t('ui.manage')}>
        {#if !shared || shared.files}<a href={`/files?owner=${encodeURIComponent(site.owner)}&path=${encodeURIComponent('www/' + site.doc_root)}`} use:link>
          <FolderOpen size={19} aria-hidden="true"/>{t('ui.files')}
        </a>{/if}
        {#if !shared && session.modules.some(m => m.name === 'siteaudit') && site.enabled && site.status === 'active' && site.mode !== 'panel'}
          <a href="/siteaudit?site={site.id}" use:link><ScanSearch size={19} aria-hidden="true"/>{t('nav.siteaudit')}</a>
        {/if}
        {#if !shared || shared.databases}<a href="/databases?site={site.id}" use:link><Database size={19} aria-hidden="true"/>{t('nav.databases')}</a>{/if}
        {#if !shared}<button onclick={() => openDomain('dns')}><Network size={19} aria-hidden="true"/>DNS</button>
        <button onclick={() => openDomain('mail')}><Mail size={19} aria-hidden="true"/>{t('nav.mail')}</button>
        <a href={'/backups?domain=' + encodeURIComponent(site.domain)} use:link><Archive size={19} aria-hidden="true"/>{t('nav.backups')}</a>{/if}
      </nav>
      {#if shared}<p class="muted small">{t('share.yours')}</p>{:else}<SiteCMS {site} onhistory={() => (selectTab('history'), loadTasks())} ondone={loadTasks} />{/if}
      <section class="panel">
        <div class="panel-head"><h2>{t('site.names')}</h2></div>
        <ul class="names">
          <li><a href="{scheme}://{site.domain}/" target="_blank" rel="noopener noreferrer">{site.domain}</a></li>
          {#if site.www === 'redirect'}<li class="muted">www.{site.domain} → {site.domain}</li>{/if}
          {#if site.www === 'alias'}<li><a href="{scheme}://www.{site.domain}/" target="_blank" rel="noopener noreferrer">www.{site.domain}</a></li>{/if}
          {#each site.aliases as a}<li><a href="{scheme}://{a}/" target="_blank" rel="noopener noreferrer">{a}</a></li>{/each}
        </ul>
      </section>

      <section class="panel">
        <div class="panel-head"><h2>{t('site.paths')}</h2></div>
        <dl class="paths">
          {#each [['doc_root', site.paths.doc_root], ['home', site.paths.home], ['logs', site.paths.home + '/data/logs'], ['tmp', site.paths.tmp]] as [k, v]}
            <div>
              <dt>{t('site.path.' + k)}</dt>
              <dd>
                <code>{v}</code>
                <button class="btn ghost sm icon" onclick={() => copy(v)} aria-label="{t('copy')}: {v}" title={t('copy')}><Copy size={14} aria-hidden="true" /></button>
              </dd>
            </div>
          {/each}
          <div>
            <dt>{t('sites.col.owner')}</dt>
            <dd><code>{site.owner}</code></dd>
          </div>
        </dl>
        <p class="muted small note">{t('site.paths_note')}</p>
      </section>
    {:else if tab === 'ssl'}
      <SiteSSL {site} onchange={() => (load(), loadTasks())} />
    {:else if tab === 'settings' && form}
      <form class="panel panel-body form" onsubmit={saveSettings}>
        <ModePicker bind:value={form.mode} apache={stack?.apache !== false} />
        {#if form.mode === 'php_fpm' || form.mode === 'apache'}
          <label class="field narrow">
            <span>{t('site.php_version')}</span>
            <select bind:value={form.php_version}>
              {#each (stack?.php || []).filter((p) => p.installed || p.version === site.php_version) as p}
                <option value={p.version}>PHP {p.version}{p.default ? ` (${t('php.default')})` : ''}</option>
              {/each}
            </select>
          </label>
          {#if site.owner_kept && form.mode === 'apache' && session.user?.role === 'admin'}
            <label class="check">
              <input type="checkbox" bind:checked={form.php_module} />
              <span>{t('site.php_module')}<br /><span class="hint">{t('site.php_module_hint')}</span></span>
            </label>
          {/if}
        {:else if form.mode === 'proxy'}
          <label class="field narrow">
            <span>{t('site.proxy_port')}</span>
            <input type="number" min="1024" max="65535" bind:value={form.proxy_port} required />
            <span class="hint">{t('site.proxy_port_hint')}</span>
          </label>
        {:else if form.mode === 'redirect'}
          <label class="field">
            <span>{t('site.redirect_url')}</span>
            <input type="url" bind:value={form.redirect_url} required placeholder="https://example.com/" spellcheck="false" />
            <span class="hint">{t('site.redirect_url_hint')}</span>
          </label>
        {/if}
        {#if !site.domain.startsWith('www.')}
          <label class="field">
            <span>{t('site.www')}</span>
            <select bind:value={form.www}>
              <option value="redirect">{t('site.www.redirect', { d: site.domain })}</option>
              <option value="alias">{t('site.www.alias', { d: site.domain })}</option>
              <option value="none">{t('site.www.none')}</option>
            </select>
          </label>
        {/if}
        <label class="field">
          <span>{t('site.aliases')}</span>
          <textarea rows="3" bind:value={form.aliases} spellcheck="false" autocapitalize="none"></textarea>
          <span class="hint">{t('site.aliases_hint')}</span>
        </label>
        <label class="field">
          <span>{t('site.doc_root')}</span>
          <input bind:value={form.doc_root} required spellcheck="false" autocapitalize="none" />
          <span class="hint">{t('site.doc_root_hint', { base: docBase, d: site.domain })}</span>
        </label>
        <label class="field narrow">
          <span>{t('site.max_body')}</span>
          <input type="number" min="1" max="10240" bind:value={form.max_body_mb} required />
          <span class="hint">{t('site.max_body_hint')}</span>
        </label>
        {#if formError}<p class="error" role="alert">{formError}</p>{/if}
        <div><button class="btn primary" disabled={saving || busy}>{t('save')}</button></div>
      </form>
      <SiteAuth {site} onchange={() => (load(), loadTasks())} />
      <SiteMonitor {site} onchange={load} />
    {:else if tab === 'php' && form}
      {#if !usesPHP}
        <div class="panel panel-body muted">{t('site.php.not_used')}</div>
      {:else}
        <form class="panel panel-body form" onsubmit={savePHP}>
          <div class="grid2">
            <label class="field">
              <span>{t('site.php.memory')}</span>
              <input bind:value={form.memory_limit} pattern="[1-9][0-9]{'{0,4}'}[Mm]" required />
            </label>
            <label class="field">
              <span>{t('site.php.upload')}</span>
              <input bind:value={form.upload_max} pattern="[1-9][0-9]{'{0,4}'}[Mm]" required />
            </label>
            <label class="field">
              <span>{t('site.php.exec')}</span>
              <input type="number" min="1" max="3600" bind:value={form.max_exec_time} required />
            </label>
            <label class="field">
              <span>{t('site.php.children')}</span>
              <input type="number" min="1" max="500" bind:value={form.max_children} required />
            </label>
          </div>
          <p class="hint muted small">{t('site.php.children_hint')}</p>
          <label class="check">
            <input type="checkbox" bind:checked={form.show_errors} />
            <span>
              {t('site.php.errors')}
              <span class="muted small block">{t('site.php.errors_hint')}</span>
            </span>
          </label>
          <label class="field narrow">
            <span>{t('site.php.charset')}</span>
            <select
              value={form.php.ini?.default_charset ?? ''}
              onchange={(e) => {
                const { default_charset, ...rest } = form.php.ini || {};
                form.php.ini = e.currentTarget.value ? { ...rest, default_charset: e.currentTarget.value } : rest;
              }}
            >
              <option value="">{t('site.php.charset_utf8')}</option>
              {#each charsets.concat(form.php.ini?.default_charset && !charsets.includes(form.php.ini.default_charset) ? [form.php.ini.default_charset] : []) as c}<option value={c}>{c}</option>{/each}
            </select>
            <span class="hint">{t('site.php.charset_hint')}</span>
          </label>
          <button type="button" class="btn ghost sm more" onclick={() => (phpMore = !phpMore)} aria-expanded={phpMore}>
            {phpMore ? t('php.x.less') : t('php.x.more')}
            {#if !phpMore && phpExtra}<span class="muted small">· {t('php.x.set_n', { n: phpExtra })}</span>{/if}
          </button>
          {#if phpMore}
            <PhpExtra bind:value={form.php} admin={session.user?.role === 'admin'} uploadMax={form.upload_max} />
          {/if}
          {#if formError}<p class="error" role="alert">{formError}</p>{/if}
          <div><button class="btn primary" disabled={saving || busy}>{t('save')}</button></div>
        </form>
      {/if}
    {:else if tab === 'traffic'}
      <SiteTraffic {site} />
    {:else if tab === 'share' && !shared}
      <SiteShare {site} />
    {:else if tab === 'logs'}
      <section class="panel">
        <div class="panel-head logs-head">
          <select bind:value={logKind} aria-label={t('site.tab.logs')}>
            {#each logKinds as k}<option value={k}>{t('site.log.' + k)}</option>{/each}
          </select>
          <div class="segmented" role="group" aria-label={t('site.log.lines')}>
            {#each [100, 500, 2000] as n}
              <button type="button" aria-pressed={logLines === n} onclick={() => (logLines = n)}>{n}</button>
            {/each}
          </div>
          <input class="logfilter" type="search" bind:value={logFilter} placeholder={t('site.log.filter')} aria-label={t('site.log.filter')} />
          <label class="logcheck"><input type="checkbox" bind:checked={onlyErrors} />{t('site.log.only_errors')}</label>
          <button class="btn sm" class:live aria-pressed={live} onclick={() => ((live = !live), live && scrollDown())}>
            <span class="dot" aria-hidden="true"></span>{live ? t('site.log.live_on') : t('site.log.live')}
          </button>
          {#if !live}<button class="btn sm ghost icon" onclick={loadLog} aria-label={t('refresh')} title={t('refresh')}><RefreshCw size={15} aria-hidden="true" /></button>{/if}
        </div>
        {#if log?.error}
          <p class="panel-body error">{log.error}</p>
        {:else if log && log.lines.length === 0 && !live}
          <p class="panel-body muted">{t('site.log.empty')}</p>
        {:else if log}
          <div class="log" bind:this={logBox} role="log" aria-live={live ? 'polite' : 'off'}>
            {#each shownLines as l, i (i)}<div class="ln {l.lv}">{l.text}</div>{/each}
            {#if !shownLines.length}<div class="ln muted">{live ? t('site.log.waiting') : t('site.log.no_match')}</div>{/if}
          </div>
          <p class="muted small path">
            <code>{log.path}</code>
            {#if logFilter || onlyErrors}· {t('site.log.shown', { n: shownLines.length, m: log.lines.length })}{/if}
          </p>
        {/if}
      </section>
    {:else if tab === 'staging'}
      <SiteStaging {site} onhistory={() => (selectTab('history'), loadTasks())} onchange={() => (load(), loadTasks())} />
    {:else if tab === 'git'}
      <SiteGit {site} onhistory={() => (selectTab('history'), loadTasks())} />
    {:else if tab === 'history'}
      <section class="panel">
        {#if tasks.length === 0}
          <p class="panel-body muted">{t('site.history_empty')}</p>
        {:else}
          <ol class="tasks">
            {#each tasks as task (task.id)}
              <li class={task.status}>
                <div class="task-top">
                  <strong>{t('task.kind.' + task.kind)}</strong>
                  <span class="tstatus">{t('task.status.' + task.status)}</span>
                  <span class="muted small">{dateTime(task.created_at)}, {task.login}</span>
                </div>
                {#if task.log}<pre class="small">{task.log}</pre>{/if}
                {#if task.error}<pre class="small error">{task.error}</pre>{/if}
              </li>
            {/each}
          </ol>
        {/if}
      </section>
    {/if}
  {/if}
</div>

<Dialog bind:open={moveOpen} title={t('site.transfer')}>
  <form id="site-transfer" class="form" onsubmit={(e) => (e.preventDefault(), doMove())}>
    <p>{t('site.transfer_intro', { d: site?.domain, o: site?.owner })}</p>
    <label class="field">
      <span>{t('site.transfer_to')}</span>
      <input bind:value={move.owner} list="transfer-owners" required maxlength="31" autocapitalize="none" spellcheck="false" />
      <datalist id="transfer-owners">
        {#each moveOwners.filter((o) => o.name !== site?.owner) as o}<option value={o.name}></option>{/each}
      </datalist>
      <span class="hint">{t('site.transfer_to_hint')}</span>
    </label>
    {#if moveNew}
      <label class="field">
        <span>{t('site.transfer_who')}</span>
        <select bind:value={move.user}>
          <option value={0}>{t('site.transfer_admin')}</option>
          {#each moveUsers.filter((u) => u.role !== 'admin') as u}<option value={u.id}>{u.login}</option>{/each}
        </select>
        <span class="hint">{t('site.transfer_who_hint')}</span>
      </label>
    {/if}
    <label class="check">
      <input type="checkbox" bind:checked={move.subdomains} />
      <span>{t('site.transfer_subdomains', { d: site?.domain })}</span>
    </label>
    <p class="muted small">{t('site.transfer_note')}</p>
    {#if moveError}<p class="error" role="alert">{moveError}</p>{/if}
  </form>
  {#snippet actions()}
    <button class="btn" onclick={() => (moveOpen = false)}>{t('cancel')}</button>
    <button class="btn primary" form="site-transfer" disabled={moveBusy || !move.owner.trim()}>{t('site.transfer_go')}</button>
  {/snippet}
</Dialog>

<Dialog bind:open={delOpen} title={t('site.delete')}>
  <p>{t('site.delete_confirm', { d: site?.domain })}</p>
  <label class="check">
    <input type="checkbox" bind:checked={delFiles} />
    <span>{t('site.delete_files')}<span class="muted small block"><code>{site?.paths?.doc_root}</code></span></span>
  </label>
  {#each delDBs as d (d.id)}
    <label class="check">
      <input type="checkbox" bind:checked={d.on} />
      <span>{t('site.delete_db')} <code>{d.name}</code></span>
    </label>
  {/each}
  {#if site?.name_zone}
    <label class="check">
      <input type="checkbox" bind:checked={delZone} />
      <span>{t('site.delete_zone', { d: site.domain })}</span>
    </label>
  {/if}
  {#if site && site.name_mail_boxes != null}
    <label class="check">
      <input type="checkbox" bind:checked={delMail} />
      <span>{t('site.delete_mail', { d: site.domain, n: site.name_mail_boxes })}</span>
    </label>
  {/if}
  {#if site && (site.name_zone || site.name_mail_boxes != null)}<p class="muted small">{t('site.delete_name_hint')}</p>{/if}
  {#if delHint}<p class="muted small">{delHint}</p>{/if}
  {#snippet actions()}
    <button class="btn" onclick={() => (delOpen = false)}>{t('cancel')}</button>
    <button class="btn danger" onclick={remove} disabled={deleting}>{t('site.delete')}</button>
  {/snippet}
</Dialog>

<style>
  .more {
    justify-self: start;
  }
  .back {
    display: inline-flex;
    align-items: center;
    gap: 0.35rem;
    justify-self: start;
    color: var(--ink-2);
    text-decoration: none;
    font-weight: 500;
  }
  .back:hover {
    color: var(--brand);
  }
  .head {
    display: flex;
    align-items: flex-end;
    justify-content: space-between;
    gap: 1rem;
    flex-wrap: wrap;
  }
  .title {
    min-width: 0;
    display: grid;
    gap: 0.4rem;
  }
  .domain {
    font-family: var(--font-display);
    font-weight: 600;
    font-size: clamp(1.4rem, 3.6vw, 2.2rem);
    letter-spacing: -0.02em;
    overflow-wrap: anywhere;
  }
  .meta {
    display: flex;
    gap: 1rem;
    flex-wrap: wrap;
    align-items: center;
    font-size: 0.875rem;
  }
  .head-actions {
    display: flex;
    gap: 0.5rem;
    flex-wrap: wrap;
  }
  .callout :global(.spin) {
    animation: spin 1s linear infinite;
    color: var(--brand);
    flex: none;
  }
  @keyframes spin {
    to {
      transform: rotate(360deg);
    }
  }
  .err {
    display: grid;
    gap: 0.5rem;
    justify-items: start;
    min-width: 0;
  }
  pre {
    margin: 0;
    white-space: pre-wrap;
    overflow-wrap: anywhere;
    font-family: ui-monospace, 'SF Mono', Menlo, Consolas, monospace;
    font-size: 0.8125rem;
  }

  .shortcuts {display:flex; flex-wrap:wrap; gap:.6rem}
  .shortcuts a, .shortcuts button {
    display:flex; flex:1 1 auto; align-items:center; justify-content:center;
    gap:.55rem; padding:.85rem .7rem; color:var(--brand);
    font:inherit; font-weight:550; font-size:.875rem; cursor:pointer;
    text-decoration:none; background:var(--surface); border:1px solid var(--line); border-radius:var(--r-md);
  }
  .shortcuts :is(a,button):hover {background:var(--brand-soft);border-color:var(--brand)}
  .tabbar {
    display: flex;
    gap: 0.25rem;
    border-bottom: 1px solid var(--line);
    overflow-x: auto;
    scrollbar-width: none;
  }
  .tabbar button {
    flex: none;
    padding: 0.6rem 0.9rem;
    border: 0;
    border-bottom: 2px solid transparent;
    margin-bottom: -1px;
    background: none;
    color: var(--ink-2);
    font: inherit;
    font-weight: 500;
    cursor: pointer;
  }
  .tabbar button.on {
    color: var(--ink);
    border-bottom-color: var(--amber);
  }

  .names {
    list-style: none;
    margin: 0;
    padding: 0.4rem 0;
  }
  .names li {
    padding: 0.35rem 1.1rem;
    overflow-wrap: anywhere;
  }
  .names a {
    color: var(--ink);
    font-weight: 500;
  }
  .paths {
    margin: 0;
    padding: 0.4rem 0;
  }
  .paths div {
    display: grid;
    grid-template-columns: 13rem minmax(0, 1fr);
    gap: 0.75rem;
    align-items: center;
    padding: 0.35rem 1.1rem;
  }
  .paths dt {
    color: var(--ink-3);
    font-size: 0.875rem;
  }
  .paths dd {
    margin: 0;
    display: flex;
    align-items: center;
    gap: 0.3rem;
    min-width: 0;
  }
  code {
    font-family: ui-monospace, 'SF Mono', Menlo, Consolas, monospace;
    font-size: 0.8125rem;
    overflow-wrap: anywhere;
  }
  .note {
    padding: 0 1.1rem 1rem;
  }

  .form {
    display: grid;
    gap: 1rem;
  }
  .narrow {
    max-width: 280px;
  }
  .grid2 {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 1rem;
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
  .error {
    color: var(--crit-text);
    font-size: 0.875rem;
  }

  .logs-head {
    flex-wrap: wrap;
    justify-content: flex-start;
  }
  .logs-head select {
    width: auto;
    min-height: 36px;
  }
  .log {
    max-height: 60vh;
    overflow: auto;
    padding: 0.9rem 1.1rem;
    background: var(--surface-2);
    font-family: var(--font-mono, monospace);
    font-size: 0.8rem;
    line-height: 1.55;
  }
  .ln {
    white-space: pre;
    width: max-content;
    min-width: 100%;
  }
  .ln.crit {
    color: var(--crit-text);
    background: color-mix(in srgb, var(--crit-text) 8%, transparent);
  }
  .ln.warn {
    color: var(--warn-text, #d29922);
  }
  .logfilter {
    width: 14rem;
    max-width: 100%;
    min-height: 36px;
  }
  .logcheck {
    display: inline-flex;
    align-items: center;
    gap: 0.4rem;
    font-size: 0.875rem;
  }
  .logcheck input {
    width: 16px;
    height: 16px;
    min-height: 16px;
    accent-color: var(--brand);
  }
  .dot {
    width: 8px;
    height: 8px;
    border-radius: 50%;
    background: var(--ink-3);
  }
  .live .dot {
    background: var(--good-text);
    animation: pulse 1.4s ease-in-out infinite;
  }
  @keyframes pulse {
    50% {
      opacity: 0.3;
    }
  }
  @media (prefers-reduced-motion: reduce) {
    .live .dot {
      animation: none;
    }
  }
  .path {
    padding: 0.5rem 1.1rem 0.8rem;
  }

  .tasks {
    list-style: none;
    margin: 0;
    padding: 0;
  }
  .tasks li {
    display: grid;
    gap: 0.35rem;
    padding: 0.75rem 1.1rem;
    border-left: 3px solid transparent;
  }
  .tasks li + li {
    border-top: 1px solid var(--line);
  }
  .tasks li.failed {
    border-left-color: var(--crit);
  }
  .tasks li.running,
  .tasks li.queued {
    border-left-color: var(--warn);
  }
  .task-top {
    display: flex;
    gap: 0.75rem;
    align-items: baseline;
    flex-wrap: wrap;
  }
  .tstatus {
    font-size: 0.8125rem;
    font-weight: 500;
  }
  .done .tstatus {
    color: var(--good-text);
  }
  .failed .tstatus {
    color: var(--crit-text);
  }
  .tasks pre {
    color: var(--ink-2);
  }

  @media (max-width: 720px) {
    .paths div {
      grid-template-columns: minmax(0, 1fr);
      gap: 0.1rem;
    }
    .grid2 {
      grid-template-columns: minmax(0, 1fr);
    }
    .narrow {
      max-width: none;
    }
  }
</style>
