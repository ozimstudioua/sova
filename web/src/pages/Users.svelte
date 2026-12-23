<script>
  import { planModules } from '../lib/planModules.js';
  import { UserPlus, Pencil, Ellipsis, ShieldCheck, Copy, Search } from '@lucide/svelte';
  import SortTh from '../components/SortTh.svelte';
  import { matches, comparer, userTree, remembered, remember } from '../lib/listing.js';
  import Dialog from '../components/Dialog.svelte';
  import AccessSelect from '../components/AccessSelect.svelte';
  import SiteModuleSelect from '../components/SiteModuleSelect.svelte';
  import AISelect from '../components/AISelect.svelte';
  import AccessPending from '../components/AccessPending.svelte';
  import UserFields from '../components/UserFields.svelte';
  import { confirmAction } from '../components/Confirm.svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { relative, fullName } from '../lib/format.js';
  import { toast } from '../lib/toast.svelte.js';
  import { session } from '../lib/session.svelte.js';
  import { trashHint, goneText } from '../lib/trash.js';

  import ClientOverview from '../components/ClientOverview.svelte';
  import { route, link } from '../lib/router.svelte.js';

  let list = $state(null);
  const detail = $derived(Number(route.path.match(/^\/users\/(\d+)$/)?.[1]));
  const client = $derived(list?.find(u => u.id === detail && u.role !== 'admin'));
  let error = $state(null);
  let menu = $state(null);
  let loads = $state(0);

  const hasPro = $derived(session.modules.some(m => m.name === 'billingpro'));
  const defaults = () => ({ template: 0, capacity: null });
  // 100000 clients stands for no limit and shows as an empty field.
  const resellerOf = (r) => (r ? { template: r.template, capacity: r.capacity >= 100000 ? null : r.capacity } : defaults());
  let createOpen = $state(false);
  let form = $state({ login: '', role: 'user', reseller: defaults(), first_name: '', last_name: '', phone: '', email: '', password: '', plan_id: 0, ssh: '', ai: '', wordpress: '', analytics: '', speed: '', replay: '', dbdoctor: '', siteaudit: '', antispam: '', diskanalyzer: '', cloudflare: '', send_access: false });
  let plans = $state([]);
  let resellerPlans = $state([]);
  let formError = $state('');
  let saving = $state(false);

  let secret = $state({ open: false, login: '', password: '' });

  async function load() {
    try {
      const [users, x] = await Promise.all([api.get('/users'), api.get('/plans')]);
      list = users;
      plans = x.plans;
      resellerPlans = x.reseller_plans || [];
      error = null;
      loads++;
    } catch (e) {
      error = e;
    }
  }
  load();

  const planOf = (id) => plans.find((p) => p.id === Number(id)) || null;

  // ---- search, sorting and the tree: who is whose ----
  let q = $state('');
  let sort = $state(remembered('users.sort', { key: 'login', dir: 1 }));
  $effect(() => remember('users.sort', sort));
  const roleText = (u) => (u.guest ? t('share.guest') : t('users.role.' + u.role));
  const planText = (u) => (u.role === 'admin' ? '' : u.shop_plan || planOf(u.plan_id)?.name || '');
  const sortKeys = {
    login: (u) => u.login,
    role: roleText,
    status: (u) => t('users.status.' + u.status),
    plan: planText,
    totp: (u) => (u.totp_enabled ? 1 : 0),
    last: (u) => u.last_login_at || 0,
  };
  const rows = $derived(
    list ? userTree(list, comparer(sortKeys[sort.key] || sortKeys.login, sort.dir), (u) => matches(q, u.login, fullName(u), u.email, u.phone, roleText(u), planText(u))) : []
  );
  const resellerName = (id) => list?.find((x) => x.id === id)?.login || '';

  function openCreate() {
    form = { login: '', role: 'user', reseller: defaults(), first_name: '', last_name: '', phone: '', email: '', password: '', plan_id: 0, ssh: '', ai: '', wordpress: '', analytics: '', speed: '', replay: '', dbdoctor: '', siteaudit: '', antispam: '', diskanalyzer: '', cloudflare: '', send_access: false };
    formError = '';
    createOpen = true;
  }

  async function create(e) {
    e.preventDefault();
    saving = true;
    formError = '';
    try {
      const res = await api.post('/users', { ...form, reseller: form.role === 'reseller' ? form.reseller : undefined, plan_id: form.role !== 'admin' ? Number(form.plan_id) : 0, ssh: form.role !== 'admin' ? form.ssh : '', ai: form.role !== 'admin' ? form.ai : '' });
      createOpen = false;
      toast(t('users.created', { login: res.user.login }));
      if (res.mailed) toast(t('users.mailed', { email: res.user.email }));
      else if (res.mailed === false) toast(t('users.not_mailed'), 'error', 9000);
      if (res.password) secret = { open: true, login: res.user.login, password: res.password };
      load();
    } catch (err) {
      formError = errorText(err);
    } finally {
      saving = false;
    }
  }

  // ---- who the user is
  let edit = $state(null); // {id, login, first_name, …, error}
  function openEdit(u) {
    menu = null;
    edit = { guest: u.guest, originalRole: u.role, reseller: resellerOf(u.reseller), originalLimits: resellerOf(u.reseller), shop_plan: u.shop_plan, id: u.id, login: u.login, first_name: u.first_name, last_name: u.last_name, phone: u.phone, email: u.email, lang: u.lang === 'en' ? 'en' : 'uk', role: u.role, plan_id: u.plan_id || 0, ssh: u.ssh, ai: u.ai, wordpress: u.wordpress, analytics: u.analytics, speed: u.speed, replay: u.replay, dbdoctor: u.dbdoctor, siteaudit: u.siteaudit, antispam: u.antispam, antispam, diskanalyzer: u.diskanalyzer, cloudflare: u.cloudflare, error: '' };
  }
  async function saveEdit(e) {
    e.preventDefault();
    saving = true;
    edit.error = '';
    const { id, login, role, first_name, last_name, phone, email, lang, ssh, ai, wordpress, analytics, speed, replay, dbdoctor, siteaudit, antispam, diskanalyzer, cloudflare, plan_id } = edit;
    try {
      const changed = role !== edit.originalRole || (role === 'reseller' &&
        (edit.reseller.capacity !== edit.originalLimits?.capacity || edit.reseller.template !== edit.originalLimits?.template));
      const assignment = changed ? { role, reseller: role === 'reseller' ? edit.reseller : undefined } : {};
      const res = await api.patch('/users/' + id, { ...assignment, first_name, last_name, phone, email, lang, ...(role !== 'admin' ? { ssh, ai, wordpress, analytics, speed, replay, dbdoctor, siteaudit, antispam, diskanalyzer, cloudflare, ...(edit.shop_plan ? {} : { plan_id: Number(plan_id) }) } : {}) });
      if (id === session.user?.id) session.user = { ...session.user, ...res.user };
      edit = null;
      toast(t('users.updated', { login }));
      load();
    } catch (err) {
      if (edit) edit.error = errorText(err);
    } finally {
      saving = false;
    }
  }

  async function setPlan(u, id) {
    try {
      await api.patch('/users/' + u.id, { plan_id: id });
      u.plan_id = id || null;
      toast(t('saved'));
    } catch (e) {
      toast(errorText(e), 'error');
      load();
    }
  }

  // A new password, mailed with the panel's address and the login.
  async function sendAccess(u) {
    menu = null;
    if (!u.email) {
      toast(t('users.send_access_no_email'), 'error', 7000);
      return;
    }
    if (!(await confirmAction(t('users.send_access_confirm', { l: u.login, e: u.email }), t('users.send_access')))) return;
    try {
      const res = await api.post(`/users/${u.id}/send-access`);
      if (res.mailed) toast(t('users.send_access_done', { e: res.email }));
      else {
        toast(t('users.send_access_failed'), 'error', 9000);
        secret = { open: true, login: u.login, password: res.password };
      }
    } catch (e) {
      toast(errorText(e), 'error', 7000);
    }
  }

  async function impersonate(u) {
    menu = null;
    if (!(await confirmAction(t('users.confirm.impersonate', { name: u.login }), t('users.impersonate')))) return;
    try {
      await api.post(`/users/${u.id}/impersonate`);
      // A full reload: every page and cache starts again as the other user.
      location.href = '/';
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }

  async function update(u, patch, confirmKey, danger = false) {
    menu = null;
    if (confirmKey) {
      const label = confirmKey.label;
      if (!(await confirmAction(t(confirmKey.text, { login: u.login }), label, danger))) return;
    }
    try {
      const res = await api.patch('/users/' + u.id, patch);
      toast(t('users.updated', { login: u.login }));
      if (res.password) secret = { open: true, login: u.login, password: res.password };
      load();
    } catch (err) {
      toast(errorText(err), 'error', 7000);
    }
  }

  // ---- delete: the user, and what of theirs goes along
  let del = $state(null); // {user, sites, dbs: names, withSites, withFiles, withDBs, hint, ready}
  async function askRemove(u) {
    menu = null;
    del = { user: u, sites: [], dbs: [], withSites: false, withFiles: false, withDBs: false, hint: '', ready: false };
    try {
      const [hint, owners, sites, dbs] = await Promise.all([trashHint(), api.get('/sysusers'), api.get('/sites'), api.get('/databases')]);
      if (del?.user.id !== u.id) return;
      const own = new Set(owners.filter((o) => o.panel_user_id === u.id).map((o) => o.id));
      del.hint = hint;
      del.sites = sites.filter((x) => own.has(x.owner_id)).map((x) => x.domain);
      del.dbs = dbs.databases.filter((d) => d.user_id === u.id).map((d) => d.name);
      del.ready = true;
    } catch (err) {
      del = null;
      toast(errorText(err), 'error');
    }
  }
  const some = (names) => names.slice(0, 5).join(', ') + (names.length > 5 ? ` +${names.length - 5}` : '');
  async function remove() {
    const { user: u, withSites, withFiles, withDBs } = del;
    const q = new URLSearchParams();
    if (withSites) q.set('sites', '1');
    if (withSites && withFiles) q.set('files', '1');
    if (withDBs) q.set('db', '1');
    saving = true;
    try {
      const res = await api.del(`/users/${u.id}${q.size ? '?' + q : ''}`);
      del = null;
      toast(goneText(res, u.login), 'ok', 7000);
      load();
    } catch (err) {
      toast(errorText(err), 'error', 7000);
    } finally {
      saving = false;
    }
  }

  async function copy(text) {
    try {
      await navigator.clipboard.writeText(text);
      toast(t('copied'));
    } catch {
      /* clipboard needs HTTPS; the value stays visible for manual copy */
    }
  }
</script>

<svelte:window onclick={(e) => menu && !e.target.closest('.more') && (menu = null)} />

{#if detail}
  {#if client}
    {#key client.id}
      <ClientOverview user={client} plan={planOf(client.plan_id)} onedit={() => openEdit(client)} />
    {/key}
  {:else}
    <a use:link href="/users">← {t('nav.users')}</a>
    <p>{error ? errorText(error) : list ? t('err.not_found') : t('loading')}</p>
  {/if}
{:else}
<div class="page">
  <div class="page-head">
    <p>{t('users.intro')}</p>
    <button class="btn primary" onclick={openCreate}>
      <UserPlus size={17} aria-hidden="true" />
      {t('users.create')}
    </button>
  </div>

  {#if error}<div class="callout crit" role="alert">{errorText(error)}</div>{/if}
  <AccessPending tick={loads} />

  {#if list}
    {#if list.length > 1}
      <div class="find">
        <label class="search">
          <Search size={16} aria-hidden="true" />
          <input type="search" bind:value={q} placeholder={t('list.search_users')} aria-label={t('list.search_users')} autocapitalize="none" spellcheck="false" />
        </label>
        {#if q}<span class="muted small">{t('list.found', { n: rows.filter((r) => !r.context).length, all: list.length })}</span>{/if}
      </div>
    {/if}
    <div class="panel">
      <table class="table">
        <thead>
          <tr>
            <SortTh label={t('users.col.login')} key="login" bind:sort />
            <SortTh label={t('users.col.role')} key="role" bind:sort />
            <SortTh label={t('users.col.status')} key="status" bind:sort />
            <SortTh label={t('plans.col.plan')} key="plan" bind:sort />
            <SortTh label={t('users.col.2fa')} key="totp" bind:sort />
            <SortTh label={t('users.col.last')} key="last" bind:sort />
            <th><span class="sr-only">{t('svc.actions', { name: '' })}</span></th>
          </tr>
        </thead>
        <tbody>
          {#if !rows.length}
            <tr><td colspan="7" class="muted">{t('list.nothing')}</td></tr>
          {/if}
          {#each rows as { u, depth, context, clients } (u.id)}
            {@const me = u.id === session.user?.id}
            <tr class:disabled={u.status === 'disabled'} class:context class="depth{depth}">
              <td>
                {#if depth}<span class="tree" aria-hidden="true">└</span>{/if}
                {#if u.role !== 'admin'}
                  <a href="/users/{u.id}" use:link><strong>{u.login}</strong></a>
                {:else}<strong>{u.login}</strong>{/if}
                {#if me}<span class="you">{t('users.you')}</span>{/if}

                {#if u.reseller_of && depth}<span class="sr-only"> · {resellerName(u.reseller_of)}</span>{/if}
                {#if fullName(u)}<div class="small">{fullName(u)}</div>{/if}
                {#if clients}<div class="muted small">{t('users.n_clients', { n: clients })}</div>{/if}
                {#if u.email || u.phone}<div class="muted small">{u.email}{u.email && u.phone ? ' · ' : ''}<span class="phone">{u.phone}</span></div>{/if}
              </td>
              <td data-label={t('users.col.role')}>{u.guest ? t('share.guest') : t('users.role.' + u.role)}</td>
              <td data-label={t('users.col.status')}>{t('users.status.' + u.status)}</td>
              <td data-label={t('plans.col.plan')}>
                {#if u.role === 'admin'}
                  <span class="muted small">{t('plans.admin_none')}</span>
                {:else if u.shop_plan}
                  {u.shop_plan} · Billing Pro
                {:else}
                  <select class="plansel" value={u.plan_id || 0} onchange={(e) => setPlan(u, Number(e.currentTarget.value))} aria-label="{t('plans.col.plan')}: {u.login}">
                    <option value={0}>{t('plans.none')}</option>
                    {#each plans as p}<option value={p.id}>{p.name}</option>{/each}
                  </select>
                {/if}
              </td>
              <td data-label={t('users.col.2fa')}>
                {#if u.totp_enabled}
                  <span class="on"><ShieldCheck size={15} aria-hidden="true" /> {t('yes')}</span>
                {:else}
                  <span class="muted">{t('no')}</span>
                {/if}
              </td>
              <td data-label={t('users.col.last')} class="small">{relative(u.last_login_at)}</td>
              <td class="actions">
                <button class="btn sm icon" onclick={() => openEdit(u)} aria-label="{t('users.edit')}: {u.login}" title={t('users.edit')}><Pencil size={15} aria-hidden="true" /></button>
                <span class="more">
                  <button
                    class="btn sm icon"
                    aria-label={t('svc.actions', { name: u.login })}
                    aria-expanded={menu === u.id}
                    onclick={() => (menu = menu === u.id ? null : u.id)}
                  >
                    <Ellipsis size={16} aria-hidden="true" />
                  </button>
                  {#if menu === u.id}
                    <div class="menu" role="menu">
                      {#if !me && u.role !== 'admin' && u.status === 'active'}
                        <button role="menuitem" onclick={() => impersonate(u)}>{t('users.impersonate')}</button>
                      {/if}
                      {#if !me && !u.guest}
                        <button role="menuitem" onclick={() => sendAccess(u)}>{t('users.send_access')}</button>
                      {/if}
                      <button role="menuitem" onclick={() => update(u, { password: '' }, { text: 'users.confirm.reset_password', label: t('users.reset_password') })}>
                        {t('users.reset_password')}
                      </button>
                      {#if u.totp_enabled}
                        <button role="menuitem" onclick={() => update(u, { reset_totp: true }, { text: 'users.confirm.reset_2fa', label: t('users.reset_2fa') }, true)}>
                          {t('users.reset_2fa')}
                        </button>
                      {/if}
                      {#if !me}
                        <button role="menuitem" onclick={() => update(u, { role: u.role === 'admin' ? 'user' : 'admin' })}>
                          {u.role === 'admin' ? t('users.make_user') : t('users.make_admin')}
                        </button>
                        <button role="menuitem" onclick={() => update(u, { status: u.status === 'active' ? 'disabled' : 'active' }, u.status === 'active' ? { text: 'users.confirm.disable', label: t('users.disable') } : null)}>
                          {u.status === 'active' ? t('users.disable') : t('users.enable')}
                        </button>
                        <button role="menuitem" class="danger" onclick={() => askRemove(u)}>{t('users.delete')}</button>
                      {/if}
                    </div>
                  {/if}
                </span>
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
  {:else if !error}
    <p class="muted">{t('loading')}</p>
  {/if}
</div>

{/if}
{#snippet resellerLimits(settings)}
  <label class="field">
    <span>{t('users.reseller_template')}</span>
    <select bind:value={settings.template} onchange={() => (settings.capacity = resellerPlans.find((p) => p.id === settings.template)?.clients || null)}>
      <option value={0}>{t('users.choose_limits')}</option>
      {#each resellerPlans as p}<option value={p.id}>{p.name}</option>{/each}
      {#if settings.template && !resellerPlans.some((p) => p.id === settings.template)}<option value={settings.template}>{planOf(settings.template)?.name}</option>{/if}
    </select>
    <span class="hint">{t(settings.template ? 'users.reseller_hint' : 'users.reseller_free')}</span>
    {#if settings.template}<span class="hint">{t('users.reseller_modules', { m: planModules(resellerPlans.find((p) => p.id === settings.template) || planOf(settings.template)).join(', ') || '—' })}</span>{/if}
    <a href="/billingpro" use:link>{t('users.reseller_new_plan')}</a>
  </label>
  <label class="field">
    <span>{t('users.reseller_capacity')}</span>
    <input type="number" min="1" max="100000" placeholder={t('users.reseller_unlimited')} bind:value={settings.capacity} />
  </label>
{/snippet}

<Dialog bind:open={createOpen} title={t('users.create')}>
  <form id="create-user" onsubmit={create} class="form">
    <label class="field">
      <span>{t('users.col.login')}</span>
      <input bind:value={form.login} required autocapitalize="none" spellcheck="false" maxlength="32" />
      <span class="hint">{t('users.form.login_hint')}</span>
    </label>
    <label class="field">
      <span>{t('users.col.role')}</span>
      <select bind:value={form.role}>
        <option value="user">{t('users.role.user')}</option>
        {#if hasPro}<option value="reseller">{t('users.role.reseller')}</option>{/if}
        <option value="admin">{t('users.role.admin')}</option>
      </select>
    </label>
    {#if form.role === 'reseller'}{@render resellerLimits(form.reseller)}{/if}
    {#if form.role !== 'admin'}
      <label class="field">
        <span>{t(form.role === 'reseller' ? 'users.own_plan' : 'plans.col.plan')}</span>
        <select bind:value={form.plan_id}>
          <option value={0}>{t('plans.none')}</option>
          {#each plans as p}<option value={p.id}>{p.name}</option>{/each}
        </select>
      </label>
      <AccessSelect bind:value={form.ssh} plan={planOf(form.plan_id)} />
      <SiteModuleSelect bind:account={form} plan={planOf(form.plan_id)} />
      <AISelect bind:value={form.ai} plan={planOf(form.plan_id)} />
    {/if}
    <UserFields bind:form />
    <label class="field">
      <span>{t('login.password')}</span>
      <input type="password" bind:value={form.password} autocomplete="new-password" />
      <span class="hint">{t('users.form.password_hint')}</span>
    </label>
    {#if form.email.trim()}
      <label class="check">
        <input type="checkbox" bind:checked={form.send_access} />
        <span>{t('users.form.send_access')}</span>
      </label>
    {/if}
    {#if formError}<p class="error" role="alert">{formError}</p>{/if}
  </form>
  {#snippet actions()}
    <button class="btn" onclick={() => (createOpen = false)}>{t('cancel')}</button>
    <button class="btn primary" form="create-user" disabled={saving || (form.role === 'reseller' && !hasPro)}>{t('users.create')}</button>
  {/snippet}
</Dialog>

<Dialog open={!!edit} onclose={() => (edit = null)} title={edit ? t('users.edit_title', { login: edit.login }) : ''}>
  {#if edit}
    <form id="edit-user" onsubmit={saveEdit} class="form">
      <UserFields bind:form={edit} />
      <label class="field">
        <span>{t('users.form.lang')}</span>
        <select bind:value={edit.lang}>
          <option value="uk">Українська</option>
          <option value="en">English</option>
        </select>
      </label>
      {#if hasPro && edit.role !== 'admin' && !edit.guest && !edit.shop_plan}
        <label class="field">
          <span>{t('users.col.role')}</span>
          <select bind:value={edit.role}>
            <option value="user">{t('users.role.user')}</option>
            <option value="reseller">{t('users.role.reseller')}</option>
          </select>
        </label>
        {#if edit.role === 'reseller'}{@render resellerLimits(edit.reseller)}{/if}
        {#if edit.originalRole === 'reseller'}<a href="/billingpro" use:link>{t('users.transfer')}</a>{/if}
      {/if}
      {#if edit.role !== 'admin'}
        <label class="field">
          <span>{t(edit.role === 'reseller' ? 'users.own_plan' : 'plans.col.plan')}</span>
          {#if edit.shop_plan}<span>{edit.shop_plan} · Billing Pro</span>{:else}
          <select bind:value={edit.plan_id}>
            <option value={0}>{t('plans.none')}</option>
            {#each plans as p}<option value={p.id}>{p.name}</option>{/each}
          </select>
          {/if}
        </label>
        <AccessSelect bind:value={edit.ssh} plan={planOf(edit.plan_id)} />
        <SiteModuleSelect bind:account={edit} plan={planOf(edit.plan_id)} />
        <AISelect bind:value={edit.ai} plan={planOf(edit.plan_id)} />
      {/if}
      {#if edit.error}<p class="error" role="alert">{edit.error}</p>{/if}
    </form>
  {/if}
  {#snippet actions()}
    <button class="btn" onclick={() => (edit = null)}>{t('cancel')}</button>
    <button class="btn primary" form="edit-user" disabled={saving}>{t('save')}</button>
  {/snippet}
</Dialog>

<Dialog open={!!del} onclose={() => (del = null)} title={t('users.delete')}>
  {#if del}
    <p>{t('users.confirm.delete', { login: del.user.login })}</p>
    {#if del.user.role === 'reseller'}
      <p>{t('err.reseller_transfer_required')} <a href="/billingpro" use:link>{t('users.transfer')}</a></p>
    {/if}
    {#if del.sites.length}
      <label class="check">
        <input type="checkbox" bind:checked={del.withSites} />
        <span>{t('users.delete_sites', { n: del.sites.length })}<span class="muted small block">{some(del.sites)}</span></span>
      </label>
      <label class="check">
        <input type="checkbox" checked={del.withSites && del.withFiles} disabled={!del.withSites} onchange={(e) => (del.withFiles = e.currentTarget.checked)} />
        <span>{t('users.delete_files')}</span>
      </label>
    {/if}
    {#if del.dbs.length}
      <label class="check">
        <input type="checkbox" bind:checked={del.withDBs} />
        <span>{t('users.delete_dbs', { n: del.dbs.length })}<span class="muted small block">{some(del.dbs)}</span></span>
      </label>
    {/if}
    {#if (del.sites.length && !del.withSites) || (del.dbs.length && !del.withDBs)}<p class="muted small">{t('users.delete_rest')}</p>{/if}
    {#if del.hint}<p class="muted small">{del.hint}</p>{/if}
  {/if}
  {#snippet actions()}
    <button class="btn" onclick={() => (del = null)}>{t('cancel')}</button>
    <button class="btn danger" onclick={remove} disabled={saving || !del?.ready}>{t('users.delete')}</button>
  {/snippet}
</Dialog>

<Dialog bind:open={secret.open} title={t('users.generated', { login: secret.login })} onclose={() => (secret.password = '')}>
  <p class="muted">{t('users.generated_hint')}</p>
  <div class="secret">
    <code>{secret.password}</code>
    <button class="btn sm" onclick={() => copy(secret.password)}>
      <Copy size={15} aria-hidden="true" />
      {t('copy')}
    </button>
  </div>
  {#snippet actions()}
    <button class="btn primary" onclick={() => (secret.open = false)}>{t('close')}</button>
  {/snippet}
</Dialog>

<style>
  .phone {
    white-space: nowrap;
  }
  .plansel {
    min-height: 32px;
    max-width: 12rem;
  }
  .you {
    margin-left: 0.4rem;
    padding: 0 0.45rem;
    border-radius: 999px;
    background: var(--brand-soft);
    color: var(--brand);
    font-size: 0.75rem;
    font-weight: 500;
  }
  tr.disabled td:not(.actions) {
    opacity: 0.55;
  }
  .on {
    display: inline-flex;
    align-items: center;
    gap: 0.3rem;
    color: var(--good-text);
    font-weight: 500;
  }
  .form {
    display: grid;
    gap: 0.9rem;
  }
  .error {
    color: var(--crit-text);
    font-size: 0.875rem;
  }
  .secret {
    display: flex;
    gap: 0.6rem;
    align-items: center;
    padding: 0.65rem 0.75rem;
    border-radius: var(--r-md);
    background: var(--surface-2);
    border: 1px solid var(--line);
  }
  .secret code {
    flex: 1;
    font-size: 1.05rem;
    font-weight: 600;
    letter-spacing: 0.04em;
    word-break: break-all;
  }
  .more {
    position: relative;
    display: inline-block;
  }
  .menu {
    position: absolute;
    right: 0;
    top: calc(100% + 4px);
    z-index: 10;
    min-width: 220px;
    padding: 0.3rem;
    background: var(--surface);
    border: 1px solid var(--line);
    border-radius: var(--r-md);
    box-shadow: var(--shadow-pop);
    text-align: left;
  }
  .menu button {
    display: block;
    width: 100%;
    min-height: 38px;
    padding: 0 0.65rem;
    border: 0;
    border-radius: var(--r-sm);
    background: none;
    color: var(--ink);
    font: inherit;
    font-size: 0.875rem;
    text-align: left;
    cursor: pointer;
  }
  .menu button:hover {
    background: var(--surface-2);
  }
  .menu .danger {
    color: var(--crit-text);
  }
  @media (max-width: 720px) {
    .menu {
      left: 0;
      right: auto;
    }
  }
</style>
