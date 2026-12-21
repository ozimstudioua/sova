<script>
  import { onDestroy } from 'svelte';
  import { Plus, Database, Stethoscope, X, LoaderCircle, ExternalLink, KeyRound, Trash2, UserPlus, Copy, Settings2, Upload, Download, Globe } from '@lucide/svelte';
  import Dialog from '../components/Dialog.svelte';
  import ModuleHost from '../components/ModuleHost.svelte';
  import DBImport from '../components/DBImport.svelte';
  import { confirmAction } from '../components/Confirm.svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { session } from '../lib/session.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import { bytes } from '../lib/format.js';
  import { trashHint, goneText } from '../lib/trash.js';
  import { uploads } from '../lib/dbimport.svelte.js';

  const isAdmin = $derived(session.user?.role === 'admin');

  let data = $state(null);
  import { route, link } from '../lib/router.svelte.js';
  let sites = $state([]);
  const siteID = $derived(Number(new URLSearchParams(route.search).get('site')) || 0);
  const selectedSite = $derived(sites.find(s => s.id === siteID));
  const shown = $derived((data?.databases || []).filter(d => !siteID || d.site_id === siteID));
  const doctor = $derived(session.modules.some(m => m.name === 'dbdoctor'));
  let inspecting = $state(null);
  const diagnosis = $derived(doctor && shown.find(d => d.id === inspecting && !d.shared));
  const firstCheck = $derived(doctor && shown.find(d => !d.shared && !d.importing && !uploads[d.id]));
  let opener;
  let reportNode = $state();
  function inspect(d, button) {
    opener = button;
    inspecting = d.id;
    if (reportNode) focusReport(reportNode);
  }
  function focusReport(node) {
    node.focus({ preventScroll: true });
    node.scrollIntoView({ block: 'start' });
  }
  let error = $state(null);

  async function load() {
    try {
      data = await api.get('/databases?shared=1');
      error = null;
    } catch (e) {
      error = e;
    }
  }
  load();
  api.get('/sites').then((s) => (sites = s)).catch(() => {});
  const timer = setInterval(() => !document.hidden && (data?.installing?.length || data?.databases.some((d) => d.importing)) && load(), 3000);
  onDestroy(() => clearInterval(timer));

  const ownMySQL = $derived(data?.status.mysql.flavor === 'mysql');
  const engineName = $derived({ mysql: ownMySQL ? 'MySQL' : 'MariaDB', pgsql: 'PostgreSQL' });
  const engines = $derived(data ? ['mysql', 'pgsql'].filter((e) => data.status[e].installed) : []);
  const busyInstall = (e) => data?.installing?.includes(e);

  async function install(engine) {
    try {
      await api.post('/databases/install', { engine });
      toast(t('db.installing'));
      load();
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }

  // ---- credentials shown once ----
  let creds = $state(null);
  async function copy(text) {
    try {
      await navigator.clipboard.writeText(text);
      toast(t('copied'));
    } catch {
      /* needs a secure context */
    }
  }

  // ---- create ----
  let open = $state(false);
  let f = $state({});
  let formError = $state('');
  let busy = $state(false);
  let userTouched = $state(false);
  function openCreate() {
    f = { engine: engines[0], name: '', user: '', password: '', site_id: selectedSite?.id || 0, comment: '' };
    userTouched = false;
    formError = '';
    open = true;
  }
  $effect(() => {
    if (open && !userTouched) f.user = f.name;
  });
  async function create(e) {
    e.preventDefault();
    busy = true;
    formError = '';
    const body = { engine: f.engine, name: f.name.trim(), user: f.user.trim(), password: f.password, comment: f.comment.trim() };
    if (Number(f.site_id)) body.site_id = Number(f.site_id);
    try {
      const res = await api.post('/databases', body);
      open = false;
      creds = { engine: f.engine, db: body.name, user: res.user, password: res.password };
      load();
    } catch (err) {
      formError = errorText(err);
    } finally {
      busy = false;
    }
  }

  // ---- export ----
  async function exportDB(d) {
    try {
      await api.get(`/databases/${d.id}/export?check=1`);
    } catch (e) {
      return toast(errorText(e), 'error');
    }
    const a = document.createElement('a');
    a.href = `/api/databases/${d.id}/export`;
    a.download = '';
    a.click();
    toast(t('db.export_started'), 'ok', 7000);
  }

  // ---- use from other computers ----
  let remoteIP = $state('');
  let remoteNote = $state('');
  let remoteError = $state('');
  let switching = $state('');
  const remoteOn = (e) => !!data?.remote?.[e];
  const remotePending = (e) => !!data?.remote?.[e + '_pending'];
  const outside = $derived(data?.client_ip && data.client_ip !== '127.0.0.1' && data.client_ip !== '::1' ? data.client_ip : '');
  async function switchRemote(engine) {
    const on = remotePending(engine) ? remoteOn(engine) : !remoteOn(engine);
    if (!(await confirmAction(t(on ? 'dbr.on_confirm' : 'dbr.off_confirm', { e: engineName[engine] }), t(on ? 'dbr.turn_on' : 'dbr.turn_off'), !on))) return;
    switching = engine;
    try {
      await api.put('/databases/remote', { engine, on });
      toast(t('saved'));
    } catch (err) {
      toast(errorText(err), 'error', 12000);
    }
    switching = '';
    load();
  }
  async function addRemote(e) {
    e.preventDefault();
    remoteError = '';
    busy = true;
    try {
      await api.post(`/databases/${cur}/remote`, { source: remoteIP.trim(), comment: remoteNote.trim() });
      remoteIP = remoteNote = '';
    } catch (err) {
      remoteError = errorText(err);
    }
    busy = false;
    load();
  }
  async function dropRemote(d, x) {
    try {
      await api.del(`/databases/${d.id}/remote/${x.id}`);
    } catch (err) {
      toast(errorText(err), 'error');
    }
    load();
  }

  // ---- manage one database ----
  let cur = $state(null);
  const curDB = $derived(cur && data?.databases.find((d) => d.id === cur));
  let importing = $state(null); // the id of the database whose import is shown
  const importDB = $derived(importing && data?.databases.find((d) => d.id === importing));
  let newUser = $state('');
  let userError = $state('');
  let siteSel = $state(0);
  let comment = $state('');
  function manage(d) {
    cur = d.id;
    newUser = '';
    userError = '';
    remoteIP = remoteNote = remoteError = '';
    siteSel = d.site_id || 0;
    comment = d.comment;
  }
  async function saveMeta() {
    try {
      await api.patch('/databases/' + cur, { site_id: Number(siteSel), comment: comment.trim() });
      toast(t('saved'));
      load();
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }
  async function addUser(e) {
    e.preventDefault();
    userError = '';
    try {
      const res = await api.post(`/databases/${cur}/users`, { name: newUser.trim() });
      creds = { engine: curDB.engine, db: curDB.name, user: res.user, password: res.password };
      newUser = '';
      cur = null;
      load();
    } catch (err) {
      userError = errorText(err);
    }
  }
  async function resetPassword(d, u) {
    if (!(await confirmAction(t('db.reset_confirm', { u: u.name }), t('db.reset')))) return;
    try {
      const res = await api.post(`/databases/${d.id}/users/${u.id}/password`, {});
      cur = null;
      creds = { engine: d.engine, db: d.name, user: res.user, password: res.password };
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }
  async function removeUser(d, u) {
    if (!(await confirmAction(t('db.user_delete_confirm', { u: u.name }), t('db.user_delete'), true))) return;
    try {
      await api.del(`/databases/${d.id}/users/${u.id}`);
      load();
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }
  async function removeDB(d) {
    const hint = await trashHint();
    if (!(await confirmAction(t('db.delete_confirm', { n: d.name }) + ' ' + hint, t('db.delete'), true))) return;
    try {
      const res = await api.del('/databases/' + d.id);
      cur = null;
      toast(goneText(res, d.name), 'ok', 7000);
      load();
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }
</script>

<div class="page">
  <div class="page-head">
    <p>{t('db.intro')}</p>
    <div class="row">
      {#if firstCheck}
        <button class="btn" onclick={(e) => inspect(diagnosis || firstCheck, e.currentTarget)}><Stethoscope size={17} aria-hidden="true" />DB Doctor</button>
      {/if}
      {#if data?.status.phpmyadmin}
        <a class="btn" href="/phpmyadmin/" target="_blank" rel="noopener">phpMyAdmin<ExternalLink size={15} aria-hidden="true" /></a>
      {/if}
      {#if engines.length && !session.user?.guest}
        <button class="btn primary" onclick={openCreate}><Plus size={17} aria-hidden="true" />{t('db.create')}</button>
      {/if}
    </div>
  </div>

  {#if error}<div class="callout crit" role="alert">{errorText(error)}</div>{/if}

  {#if data}
    {#if !engines.length && !isAdmin}
      <div class="panel panel-body muted">{t('db.ask_admin')}</div>
    {/if}

    {#if siteID}
      <div class="row">
        {#if selectedSite}<a href="/sites/{siteID}" use:link>← {selectedSite.domain}</a>{/if}
        <a class="btn sm" href="/databases" use:link>{t('ui.all_db')}</a>
      </div>
    {/if}
    {#if shown.length}
      <div class="panel database-list">
        <table class="table">
          <thead>
            <tr>
              <th>{t('db.col.name')}</th>
              <th>{t('db.col.engine')}</th>
              <th>{t('db.col.users')}</th>
              <th>{t('db.col.site')}</th>
              <th class="num">{t('db.col.size')}</th>
              <th><span class="sr-only">{t('edit')}</span></th>
            </tr>
          </thead>
          <tbody>
            {#each shown as d (d.id)}
              <tr>
                <td>
                  {#if d.shared}<strong>{d.name}</strong>{:else}<button class="name" onclick={() => manage(d)}>{d.name}</button>{/if}
                  {#if d.comment}<span class="muted small block">{d.comment}</span>{/if}
                </td>
                <td data-label={t('db.col.engine')}><span class="eng {d.engine}">{engineName[d.engine]}</span></td>
                <td data-label={t('db.col.users')}><span class="mono">{d.users.map((u) => u.name).join(', ') || '—'}</span></td>
                <td data-label={t('db.col.site')}>{d.site_domain || '—'}</td>
                <td data-label={t('db.col.size')} class="num">{bytes(d.size)}</td>
                <td class="actions">
                  {#if d.importing || uploads[d.id]}
                    <button class="btn sm ghost busy" onclick={() => (importing = d.id)}><LoaderCircle size={15} class="spin" aria-hidden="true" />{t('dbi.going')}</button>
                  {:else}
                    <button class="btn sm ghost icon" onclick={() => (importing = d.id)} aria-label="{t('dbi.open')}: {d.name}" title={t('dbi.open')}><Upload size={16} aria-hidden="true" /></button>
                    <button class="btn sm ghost icon" onclick={() => exportDB(d)} aria-label="{t('db.export')}: {d.name}" title={t('db.export')}><Download size={16} aria-hidden="true" /></button>
                  {/if}
                  {#if doctor && !d.shared}
                    <button class="btn sm ghost icon" aria-label="DB Doctor · {d.name}" title="SOVA DB Doctor" aria-expanded={d.id === inspecting} disabled={d.importing || !!uploads[d.id]} onclick={(e) => inspect(d, e.currentTarget)}><Stethoscope size={17} aria-hidden="true" /></button>
                  {/if}
                  {#if !d.shared}<button class="btn sm ghost icon" onclick={() => manage(d)} aria-label="{t('db.manage')}: {d.name}" title={t('db.manage')}><Settings2 size={16} aria-hidden="true" /></button>{/if}
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
      {#if diagnosis}
        <section class="panel diagnosis" tabindex="-1" bind:this={reportNode} use:focusReport>
          <div class="panel-head">
            <h2><Stethoscope size={19} aria-hidden="true" /> DB Doctor</h2>
            <select aria-label={t('db.name')} bind:value={inspecting}>
              {#each shown.filter(d => !d.shared) as db}
                <option value={db.id} disabled={db.importing || !!uploads[db.id]}>{db.name} · {engineName[db.engine]}</option>
              {/each}
            </select>
            <button class="btn sm ghost icon" aria-label={t('close')} onclick={() => { inspecting = null; opener?.focus(); }}><X size={18} aria-hidden="true" /></button>
          </div>
          {#key diagnosis.id}
            <ModuleHost page="dbdoctor" embedded={{ id: diagnosis.id, engine: diagnosis.engine }} />
          {/key}
        </section>
      {/if}
    {:else if engines.length}
      <div class="panel panel-body empty">
        <Database size={26} aria-hidden="true" />
        <p>{t('db.empty')}</p>
      </div>
    {/if}

    {#if isAdmin}
      <section class="panel">
        <div class="panel-head"><h2>{t('db.servers')}</h2></div>
        <ul class="engines">
          {#each [['mysql', engineName.mysql, t(ownMySQL ? 'db.mysql_own' : 'db.mysql_hint')], ['pgsql', 'PostgreSQL', t('db.pgsql_hint')], ['phpmyadmin', 'phpMyAdmin', t('db.pma_hint')]] as [key, label, hint]}
            {@const st = key === 'phpmyadmin' ? { installed: data.status.phpmyadmin, active: data.status.phpmyadmin } : data.status[key]}
            <li>
              <div>
                <strong>{label}</strong>
                {#if st.version}<span class="muted small">{st.version}</span>{/if}
                <span class="muted small block">{hint}</span>
                {#if key !== 'phpmyadmin' && st.installed}
                  <span class="remote-line small"><Globe size={14} aria-hidden="true" />{t('dbr.title')}: {t(remotePending(key) ? 'dbr.pending' : remoteOn(key) ? 'dbr.is_on' : 'dbr.is_off')}
                    <button class="btn sm ghost" onclick={() => switchRemote(key)} disabled={!!switching || !st.active}>{#if switching === key}<LoaderCircle size={14} class="spin" aria-hidden="true" />{/if}{t(remotePending(key) ? 'dbr.retry' : remoteOn(key) ? 'dbr.turn_off' : 'dbr.turn_on')}</button></span>
                {/if}
              </div>
              {#if busyInstall(key)}
                <span class="muted busy"><LoaderCircle size={16} class="spin" aria-hidden="true" />{t('db.installing')}</span>
              {:else if st.installed}
                <span class="st {st.active ? 'active' : 'error'}">{st.active ? t('db.running') : t('db.stopped')}</span>
              {:else}
                <button class="btn sm" onclick={() => install(key)} disabled={key === 'phpmyadmin' && !data.status.mysql.installed} title={key === 'phpmyadmin' && !data.status.mysql.installed ? t('db.pma_needs') : undefined}>{t('db.install')}</button>
              {/if}
            </li>
          {/each}
        </ul>
      </section>
    {/if}
  {:else if !error}
    <p class="muted">{t('loading')}</p>
  {/if}
</div>

<Dialog bind:open title={t('db.create')}>
  <form id="db-create" class="form" onsubmit={create}>
    {#if engines.length > 1}
      <div class="seg" role="radiogroup" aria-label={t('db.col.engine')}>
        {#each engines as e}
          <label class:on={f.engine === e}><input type="radio" bind:group={f.engine} value={e} />{engineName[e]}</label>
        {/each}
      </div>
    {/if}
    <label class="field">
      <span>{t('db.name')}</span>
      <input bind:value={f.name} required pattern="[a-z][a-z0-9_]*" maxlength="63" autocapitalize="none" spellcheck="false" placeholder="shop" />
      <span class="hint">{t('db.name_hint')}</span>
    </label>
    <label class="field">
      <span>{t('db.user')}</span>
      <input bind:value={f.user} oninput={() => (userTouched = true)} pattern="[a-z][a-z0-9_]*" maxlength="32" autocapitalize="none" spellcheck="false" />
    </label>
    <label class="field">
      <span>{t('db.password')}</span>
      <input bind:value={f.password} type="text" minlength="10" maxlength="128" autocomplete="new-password" spellcheck="false" placeholder={t('db.password_auto')} />
    </label>
    {#if sites.length}
      <label class="field">
        <span>{t('db.col.site')}</span>
        <select bind:value={f.site_id}>
          <option value={0}>—</option>
          {#each sites as s}<option value={s.id}>{s.domain}</option>{/each}
        </select>
      </label>
    {/if}
    <label class="field">
      <span>{t('db.comment')}</span>
      <input bind:value={f.comment} maxlength="200" />
    </label>
    {#if formError}<p class="error" role="alert">{formError}</p>{/if}
  </form>
  {#snippet actions()}
    <button class="btn" onclick={() => (open = false)}>{t('cancel')}</button>
    <button class="btn primary" form="db-create" disabled={busy || !f.name?.trim()}>{t('db.create')}</button>
  {/snippet}
</Dialog>

<Dialog open={!!curDB} onclose={() => (cur = null)} title={curDB?.name || ''}>
  {#if curDB}
    {@const d = curDB}
    <div class="form">
      <p class="muted small">{engineName[d.engine]} · {bytes(d.size)}</p>
      <div class="row"><button class="btn sm" onclick={() => ((importing = d.id), (cur = null))}><Upload size={15} aria-hidden="true" />{t('dbi.open')}</button><button class="btn sm" onclick={() => exportDB(d)} disabled={d.importing}><Download size={15} aria-hidden="true" />{t('db.export')}</button></div>
      <div>
        <h3>{t('db.col.users')}</h3>
        <ul class="users">
          {#each d.users as u (u.id)}
            <li>
              <code>{u.name}</code>
              <span class="row">
                <button class="btn sm ghost" onclick={() => resetPassword(d, u)}><KeyRound size={15} aria-hidden="true" />{t('db.reset')}</button>
                <button class="btn sm ghost icon" onclick={() => removeUser(d, u)} aria-label="{t('db.user_delete')}: {u.name}" title={t('db.user_delete')}><Trash2 size={15} aria-hidden="true" /></button>
              </span>
            </li>
          {/each}
        </ul>
      </div>
      <form class="adduser" onsubmit={addUser}>
        <input bind:value={newUser} required pattern="[a-z][a-z0-9_]*" maxlength="32" autocapitalize="none" spellcheck="false" placeholder={t('db.new_user')} aria-label={t('db.new_user')} />
        <button class="btn sm"><UserPlus size={15} aria-hidden="true" />{t('db.add_user')}</button>
      </form>
      {#if userError}<p class="error" role="alert">{userError}</p>{/if}
      <div class="remote">
        <h3>{t('dbr.title')}</h3>
        {#if remotePending(d.engine)}
          <p class="muted small">{t('dbr.pending')}</p>
        {:else if !remoteOn(d.engine)}
          <p class="muted small">{t(isAdmin ? 'dbr.off_admin' : 'dbr.off')}</p>
        {:else}
          <p class="muted small">{t('dbr.hint')}</p>
          {#if d.remote.length}
            <ul class="users">
              {#each d.remote as x (x.id)}
                <li>
                  <span><code>{x.source}</code>{#if x.comment}&nbsp; <span class="muted small">{x.comment}</span>{/if}</span>
                  <button class="btn sm ghost icon" onclick={() => dropRemote(d, x)} aria-label="{t('dbr.drop')}: {x.source}" title={t('dbr.drop')}><Trash2 size={15} aria-hidden="true" /></button>
                </li>
              {/each}
            </ul>
            <p class="small">{t('dbr.connect')} <code>{data.host}</code>, {t('db.port').toLowerCase()} <code>{data.remote[d.engine + '_port'] || (d.engine === 'mysql' ? 3306 : 5432)}</code>, {t('dbr.tls')}</p>
          {/if}
          <form class="adduser" onsubmit={addRemote}>
            <input bind:value={remoteIP} required maxlength="45" spellcheck="false" placeholder={t('dbr.ip')} aria-label={t('dbr.ip')} />
            <input bind:value={remoteNote} maxlength="200" placeholder={t('db.comment')} aria-label={t('db.comment')} />
            <button class="btn sm" disabled={busy}>{t('db.add_user')}</button>
          </form>
          {#if outside && !d.remote.some((x) => x.source === outside) && remoteIP !== outside}
            <div><button class="btn sm ghost" onclick={() => (remoteIP = outside)}>{t('dbr.mine', { ip: outside })}</button></div>
          {/if}
          {#if remoteError}<p class="error" role="alert">{remoteError}</p>{/if}
        {/if}
      </div>
      <div class="grid2">
        <label class="field">
          <span>{t('db.col.site')}</span>
          <select bind:value={siteSel}>
            <option value={0}>—</option>
            {#each sites as s}<option value={s.id}>{s.domain}</option>{/each}
          </select>
        </label>
        <label class="field"><span>{t('db.comment')}</span><input bind:value={comment} maxlength="200" /></label>
      </div>
      <div class="row"><button class="btn sm" onclick={saveMeta}>{t('save')}</button></div>
    </div>
  {/if}
  {#snippet actions()}
    <button class="btn danger" onclick={() => removeDB(curDB)}><Trash2 size={15} aria-hidden="true" />{t('db.delete')}</button>
    <button class="btn" onclick={() => (cur = null)}>{t('close')}</button>
  {/snippet}
</Dialog>

<DBImport db={importDB} onclose={() => (importing = null)} onchange={load} />

<Dialog open={!!creds} onclose={() => (creds = null)} title={t('db.creds')}>
  {#if creds}
    <div class="form">
      <p class="callout">{t('db.creds_once')}</p>
      <dl class="creds">
        {#each [[t('db.host'), creds.engine === 'mysql' ? 'localhost' : '127.0.0.1'], [t('db.port'), creds.engine === 'mysql' ? '3306' : '5432'], [t('db.name'), creds.db], [t('db.user'), creds.user], [t('db.password'), creds.password]] as [k, v]}
          <div>
            <dt>{k}</dt>
            <dd><code>{v}</code><button class="btn ghost sm icon" onclick={() => copy(v)} aria-label="{t('copy')}: {k}"><Copy size={14} aria-hidden="true" /></button></dd>
          </div>
        {/each}
      </dl>
    </div>
  {/if}
  {#snippet actions()}
    <button class="btn primary" onclick={() => (creds = null)}>{t('db.creds_saved')}</button>
  {/snippet}
</Dialog>

<style>
  .database-list { container-type: inline-size; }
  .database-list td { overflow-wrap: anywhere; }
  @container (max-width: 780px) {
    @media (min-width: 721px) {
      .table th, .table td { padding-inline: 0.55rem; }
      .table .actions { width: 94px; white-space: normal; }
    }
  }
  @media (max-width: 720px) {
    .actions .btn.icon, .diagnosis .btn.icon { width: 42px; height: 42px; }
    .table td[data-label] { max-width: 100%; }
  }
  .diagnosis { scroll-margin-top: 82px; min-width: 0; }
  .diagnosis .panel-head { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
  .diagnosis h2 { display: flex; gap: 8px; align-items: center; margin-right: auto; color: var(--brand); }
  .diagnosis select { max-width: min(100%, 30rem); width: auto; flex: 0 1 auto; min-width: 0; }
  .actions [aria-expanded=true] { background: var(--brand-soft); color: var(--brand); }
  @media (max-width: 620px) {
    .diagnosis select { order: 3; flex-basis: 100%; }
  }
  .row {
    display: flex;
    gap: 0.5rem;
    flex-wrap: wrap;
    align-items: center;
  }
  .name {
    all: unset;
    cursor: pointer;
    font-weight: 600;
    color: var(--ink);
    overflow-wrap: anywhere;
  }
  .name:hover,
  .name:focus-visible {
    color: var(--brand);
    text-decoration: underline;
  }
  .block {
    display: block;
  }
  .mono,
  code {
    font-family: ui-monospace, 'SF Mono', Menlo, Consolas, monospace;
    font-size: 0.8125rem;
    overflow-wrap: anywhere;
  }
  .eng {
    display: inline-block;
    padding: 0.1rem 0.5rem;
    border-radius: 6px;
    font-size: 0.75rem;
    font-weight: 600;
    border: 1px solid var(--line);
    background: var(--surface-2);
    color: var(--ink-2);
  }
  .empty {
    display: flex;
    gap: 0.8rem;
    align-items: center;
    color: var(--ink-2);
  }
  .engines {
    list-style: none;
    margin: 0;
    padding: 0;
  }
  .engines li {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 1rem;
    padding: 0.85rem 1.1rem;
    border-top: 1px solid var(--line);
  }
  .engines li:first-child {
    border-top: 0;
  }
  .engines strong {
    margin-right: 0.4rem;
  }
  .st {
    font-size: 0.875rem;
    font-weight: 500;
    white-space: nowrap;
  }
  .st.active {
    color: var(--good-text);
  }
  .st.error {
    color: var(--crit-text);
  }
  .busy {
    display: inline-flex;
    gap: 0.4rem;
    align-items: center;
    white-space: nowrap;
  }
  .busy :global(.spin) {
    animation: spin 1s linear infinite;
  }
  @keyframes spin {
    to {
      transform: rotate(360deg);
    }
  }
  .form {
    display: grid;
    gap: 1rem;
  }
  .grid2 {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 1rem;
  }
  .seg {
    display: inline-flex;
    border: 1px solid var(--line);
    border-radius: 10px;
    padding: 3px;
    gap: 3px;
    justify-self: start;
  }
  .seg label {
    padding: 0.4rem 0.9rem;
    border-radius: 7px;
    cursor: pointer;
    font-weight: 500;
    color: var(--ink-2);
  }
  .seg label.on {
    background: var(--brand);
    color: #fff;
  }
  .seg label:has(input:focus-visible) {
    outline: 2px solid var(--focus, var(--brand));
    outline-offset: 2px;
  }
  .seg input {
    position: absolute;
    opacity: 0;
    pointer-events: none;
  }
  h3 {
    font-size: 0.9375rem;
    margin: 0 0 0.4rem;
  }
  .users {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: 0.3rem;
  }
  .users li {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 0.5rem;
    flex-wrap: wrap;
  }
  .remote {
    display: grid;
    gap: 0.5rem;
  }
  .remote p,
  .remote h3 {
    margin: 0;
  }
  .remote-line {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.35rem;
    margin-top: 0.3rem;
  }
  .adduser {
    display: flex;
    gap: 0.5rem;
  }
  .adduser input {
    flex: 1;
    min-width: 0;
  }
  .creds {
    display: grid;
    gap: 0.5rem;
    margin: 0;
  }
  .creds div {
    display: grid;
    grid-template-columns: 7rem minmax(0, 1fr);
    align-items: center;
    gap: 0.5rem;
  }
  .creds dt {
    color: var(--ink-3);
    font-size: 0.875rem;
  }
  .creds dd {
    margin: 0;
    display: flex;
    align-items: center;
    gap: 0.3rem;
  }
  .error {
    color: var(--crit-text);
    font-size: 0.875rem;
  }
  @media (max-width: 600px) {
    .grid2 {
      grid-template-columns: minmax(0, 1fr);
    }
  }
</style>
