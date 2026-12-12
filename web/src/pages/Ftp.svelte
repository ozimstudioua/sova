<script>
  import { onDestroy } from 'svelte';
  import { Plus, Pencil, Trash2, HardDriveUpload, LoaderCircle, KeyRound, Copy } from '@lucide/svelte';
  import Dialog from '../components/Dialog.svelte';
  import { confirmAction } from '../components/Confirm.svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { session } from '../lib/session.svelte.js';
  import { toast } from '../lib/toast.svelte.js';

  const isAdmin = $derived(session.user?.role === 'admin');
  let data = $state(null);
  let error = $state(null);
  let installing = $state(false);

  async function load() {
    try {
      data = await api.get('/ftp');
      const active = await api.get('/tasks?active=1&limit=20');
      installing = active.some((x) => x.kind === 'ftp.install');
      error = null;
    } catch (e) {
      error = e;
    }
  }
  load();
  const timer = setInterval(() => {
    if (!document.hidden && installing) load();
  }, 3000);
  onDestroy(() => clearInterval(timer));

  async function install() {
    try {
      await api.post('/ftp/install');
      installing = true;
      toast(t('ftp.installing'));
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }

  function genPassword() {
    const chars = 'abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789';
    const b = crypto.getRandomValues(new Uint8Array(16));
    return Array.from(b, (x) => chars[x % chars.length]).join('');
  }

  let ed = $state(null);
  let edError = $state('');
  let saving = $state(false);
  let created = $state(null);
  const owner = $derived(data && ed ? data.owners.find((o) => o.id === Number(ed.owner_id)) : null);

  function open(a) {
    edError = '';
    ed = a
      ? { ...a, password: '' }
      : { id: 0, login: '', owner_id: data.owners[0]?.id || 0, dir: data.owners[0]?.sites[0] || '', password: genPassword(), enabled: true, comment: '' };
  }
  async function save(e) {
    e.preventDefault();
    saving = true;
    edError = '';
    const body = { login: ed.login, owner_id: Number(ed.owner_id), dir: ed.dir, password: ed.password, enabled: ed.enabled, comment: ed.comment };
    try {
      if (ed.id) await api.patch('/ftp/accounts/' + ed.id, body);
      else await api.post('/ftp/accounts', body);
      if (ed.password) created = { login: ed.login, password: ed.password };
      ed = null;
      toast(t('saved'));
      load();
    } catch (err) {
      edError = errorText(err);
    } finally {
      saving = false;
    }
  }
  async function remove(a) {
    if (!(await confirmAction(t('ftp.delete_confirm', { n: a.login }), t('delete'), true))) return;
    try {
      await api.del('/ftp/accounts/' + a.id);
      load();
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }
  function copy(s) {
    navigator.clipboard?.writeText(s);
    toast(t('copied'));
  }
</script>

<div class="page">
  <div class="page-head">
    <p>{t('ftp.intro')}</p>
    {#if data?.status.installed}
      <button class="btn primary" onclick={() => open(null)} disabled={!data.owners.length}><Plus size={17} aria-hidden="true" />{t('ftp.create')}</button>
    {/if}
  </div>
  {#if error}<div class="callout crit" role="alert">{errorText(error)}</div>{/if}

  {#if data && !data.status.installed}
    <section class="panel panel-body enable">
      <HardDriveUpload size={28} aria-hidden="true" />
      <div class="stack">
        <h2>{t('ftp.off_title')}</h2>
        <p class="muted">{t('ftp.off_text')}</p>
        {#if installing}
          <span class="muted busy"><LoaderCircle size={16} class="spin" aria-hidden="true" />{t('ftp.installing')}</span>
        {:else if isAdmin}
          <div><button class="btn primary" onclick={install}>{t('ftp.install')}</button></div>
        {:else}
          <p class="small muted">{t('ftp.ask_admin')}</p>
        {/if}
      </div>
    </section>
  {:else if data}
    {#if isAdmin && !data.status.active}
      <div class="callout crit" role="alert">{t('ftp.down')}</div>
    {/if}
    <section class="panel panel-body conn">
      <div><span class="muted small">{t('ftp.server')}</span><code>{data.host}</code></div>
      <div><span class="muted small">{t('ftp.port')}</span><code>21</code></div>
      <div><span class="muted small">{t('ftp.encryption')}</span><span>{t('ftp.tls')}</span></div>
      <div><span class="muted small">{t('ftp.passive')}</span><code>{data.passive}</code></div>
    </section>
    {#if !data.accounts.length}
      <div class="panel panel-body muted">{data.owners.length ? t('ftp.empty') : t('ftp.no_owners')}</div>
    {:else}
      <div class="panel">
        <table class="table">
          <thead>
            <tr>
              <th>{t('ftp.login')}</th>
              <th>{t('ftp.folder')}</th>
              <th>{t('ftp.state')}</th>
              <th><span class="sr-only">{t('edit')}</span></th>
            </tr>
          </thead>
          <tbody>
            {#each data.accounts as a (a.id)}
              <tr class:disabled={!a.enabled}>
                <td><strong>{a.login}</strong>{#if a.comment}<div class="muted small">{a.comment}</div>{/if}</td>
                <td data-label={t('ftp.folder')}><code class="path">/var/www/{a.owner}/data{a.dir ? '/' + a.dir : ''}</code></td>
                <td data-label={t('ftp.state')}>{a.enabled ? t('ftp.on') : t('ftp.off')}</td>
                <td class="actions">
                  <button class="btn sm ghost icon" onclick={() => open(a)} aria-label="{t('edit')}: {a.login}" title={t('edit')}><Pencil size={15} aria-hidden="true" /></button>
                  <button class="btn sm ghost icon" onclick={() => remove(a)} aria-label="{t('delete')}: {a.login}" title={t('delete')}><Trash2 size={15} aria-hidden="true" /></button>
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    {/if}
  {:else if !error}
    <p class="muted">{t('loading')}</p>
  {/if}
</div>

<Dialog open={!!ed} onclose={() => (ed = null)} title={ed?.id ? t('ftp.edit', { n: ed.login }) : t('ftp.create')}>
  {#if ed}
    <form id="ftp-ed" class="form" onsubmit={save}>
      {#if !ed.id}
        <label class="field">
          <span>{t('ftp.login')}</span>
          <input bind:value={ed.login} required maxlength="32" pattern="[a-z][a-z0-9._\-]{'{1,31}'}" autocapitalize="none" spellcheck="false" autocomplete="off" />
          <span class="hint">{t('ftp.login_hint')}</span>
        </label>
      {/if}
      <label class="field">
        <span>{t('ftp.owner')}</span>
        <select bind:value={ed.owner_id}>
          {#each data.owners as o}<option value={o.id}>{o.name}</option>{/each}
        </select>
      </label>
      <label class="field">
        <span>{t('ftp.folder')}</span>
        <span class="row">
          <span class="muted small prefix">…/data/</span>
          <input bind:value={ed.dir} list="ftp-dirs" spellcheck="false" autocapitalize="none" placeholder={t('ftp.folder_all')} />
        </span>
        <datalist id="ftp-dirs">
          {#each owner?.sites || [] as d}<option value={d}></option>{/each}
        </datalist>
        <span class="hint">{t('ftp.folder_hint')}</span>
      </label>
      <label class="field">
        <span>{ed.id ? t('mail.new_password') : t('mail.password')}</span>
        <span class="row">
          <input bind:value={ed.password} type="text" minlength="8" maxlength="128" autocomplete="new-password" spellcheck="false" required={!ed.id} placeholder={ed.id ? t('mail.password_keep') : ''} />
          <button type="button" class="btn sm icon" onclick={() => (ed.password = genPassword())} aria-label={t('mail.generate')} title={t('mail.generate')}><KeyRound size={15} aria-hidden="true" /></button>
        </span>
      </label>
      <label class="field"><span>{t('ftp.comment')}</span><input bind:value={ed.comment} maxlength="200" /></label>
      <label class="check"><input type="checkbox" bind:checked={ed.enabled} /><span>{t('ftp.enabled')}</span></label>
      {#if edError}<p class="error" role="alert">{edError}</p>{/if}
    </form>
  {/if}
  {#snippet actions()}
    <button class="btn" onclick={() => (ed = null)}>{t('cancel')}</button>
    <button class="btn primary" form="ftp-ed" disabled={saving}>{t('save')}</button>
  {/snippet}
</Dialog>

<Dialog open={!!created} onclose={() => (created = null)} title={t('ftp.created_title')}>
  {#if created}
    <p class="muted">{t('ftp.created_text')}</p>
    <dl class="creds">
      <dt>{t('ftp.server')}</dt><dd><code>{data?.host}</code></dd>
      <dt>{t('ftp.login')}</dt><dd><code>{created.login}</code></dd>
      <dt>{t('mail.password')}</dt>
      <dd>
        <code>{created.password}</code>
        <button class="btn sm ghost icon" onclick={() => copy(created.password)} aria-label={t('copy')} title={t('copy')}><Copy size={14} aria-hidden="true" /></button>
      </dd>
    </dl>
  {/if}
  {#snippet actions()}
    <button class="btn primary" onclick={() => (created = null)}>{t('done')}</button>
  {/snippet}
</Dialog>

<style>
  .form {
    display: grid;
    gap: 1rem;
  }
  .row {
    display: flex;
    gap: 0.4rem;
    align-items: center;
  }
  .row input {
    flex: 1;
    min-width: 0;
  }
  .prefix {
    white-space: nowrap;
  }
  .enable {
    display: flex;
    gap: 1rem;
    align-items: flex-start;
  }
  .stack {
    display: grid;
    gap: 0.6rem;
  }
  .stack h2,
  .stack p {
    margin: 0;
  }
  .busy {
    display: inline-flex;
    gap: 0.4rem;
    align-items: center;
  }
  .conn {
    display: flex;
    flex-wrap: wrap;
    gap: 0.6rem 2rem;
  }
  .conn > div {
    display: grid;
    gap: 0.15rem;
  }
  .path {
    font-size: 0.85rem;
    word-break: break-all;
  }
  tr.disabled td {
    color: var(--ink-3);
  }
  .creds {
    display: grid;
    grid-template-columns: auto 1fr;
    gap: 0.4rem 1rem;
    margin: 0.8rem 0 0;
    align-items: center;
  }
  .creds dd {
    margin: 0;
    display: flex;
    gap: 0.4rem;
    align-items: center;
  }
  .error {
    color: var(--crit-text);
    font-size: 0.875rem;
  }
</style>
