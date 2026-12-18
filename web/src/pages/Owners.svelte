<script>
  import { Trash2 } from '@lucide/svelte';
  import Dialog from '../components/Dialog.svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import { confirmAction } from '../components/Confirm.svelte';
  import { trashHint, goneText } from '../lib/trash.js';

  let owners = $state(null);
  let users = $state([]);
  let error = $state(null);

  async function load() {
    try {
      [owners, users] = await Promise.all([api.get('/sysusers'), api.get('/users')]);
      error = null;
    } catch (e) {
      error = e;
    }
  }
  load();

  async function setAccess(o, value) {
    // The former user's password and keys stop working.
    if (o.panel_user_id && !(await confirmAction(t('owners.confirm_move', { n: o.name, u: o.panel_login }), t('owners.move_go')))) {
      owners = null;
      return load();
    }
    try {
      await api.patch('/sysusers/' + o.id, { panel_user_id: Number(value) || 0 });
      toast(t('saved'));
      load();
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }

  let del = $state({ open: false, owner: null, home: false, hint: '' });
  async function askRemove(o) {
    del = { open: true, owner: o, home: false, hint: '' };
    del.hint = await trashHint();
  }
  async function remove() {
    try {
      const res = await api.del(`/sysusers/${del.owner.id}${del.home ? '?home=1' : ''}`);
      toast(goneText(res, del.owner.name), 'ok', 7000);
      del.open = false;
      load();
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }
</script>

<p class="muted">{t('owners.intro')}</p>
{#if error}<div class="callout crit" role="alert">{errorText(error)}</div>{/if}
{#if owners && owners.length === 0}
  <div class="panel panel-body muted">{t('owners.empty')}</div>
{:else if owners}
  <div class="panel">
    <table class="table">
      <thead>
        <tr>
          <th>{t('owners.col.name')}</th>
          <th>{t('owners.col.home')}</th>
          <th>{t('owners.col.sites')}</th>
          <th>{t('owners.col.access')}</th>
          <th><span class="sr-only">{t('owners.delete')}</span></th>
        </tr>
      </thead>
      <tbody>
        {#each owners as o (o.id)}
          <tr>
            <td><strong class="mono">{o.name}</strong>{#if o.kept}<br /><span class="muted small" title={t('owners.kept_hint')}>{t('owners.kept')}</span>{/if}</td>
            <td data-label={t('owners.col.home')} class="mono small">{o.home}</td>
            <td data-label={t('owners.col.sites')} class="num">{o.sites}</td>
            <td data-label={t('owners.col.access')}>
              <select value={o.panel_user_id || 0} onchange={(e) => setAccess(o, e.currentTarget.value)} aria-label="{t('owners.col.access')}: {o.name}">
                <option value={0}>{t('site.owner_access_none')}</option>
                {#if o.panel_user_id && !users.some((u) => u.id === o.panel_user_id && u.role !== 'admin')}<option value={o.panel_user_id}>{o.panel_login}</option>{/if}
                {#each users.filter((u) => u.role !== 'admin') as u}<option value={u.id}>{u.login}</option>{/each}
              </select>
            </td>
            <td class="actions">
              <button class="btn sm danger icon" disabled={o.sites > 0} title={o.sites > 0 ? t('err.owner_has_sites') : t('owners.delete')} aria-label="{t('owners.delete')}: {o.name}" onclick={() => askRemove(o)}>
                <Trash2 size={15} aria-hidden="true" />
              </button>
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
  </div>
{/if}

<Dialog bind:open={del.open} title={t('owners.delete')}>
  <p>{t('owners.delete_confirm', { n: del.owner?.name })}</p>
  {#if del.owner?.kept}
    <p class="muted">{t('owners.kept_hint')}</p>
  {:else}
    <label class="check">
      <input type="checkbox" bind:checked={del.home} />
      <span>{t('owners.delete_home', { h: del.owner?.home })}</span>
    </label>
  {/if}
  {#if del.hint}<p class="muted small">{del.hint}</p>{/if}
  {#snippet actions()}
    <button class="btn" onclick={() => (del.open = false)}>{t('cancel')}</button>
    <button class="btn danger" onclick={remove}>{t('owners.delete')}</button>
  {/snippet}
</Dialog>

<style>
  .mono {
    font-family: ui-monospace, 'SF Mono', Menlo, Consolas, monospace;
  }
  select {
    min-height: 34px;
    width: auto;
    max-width: 100%;
  }
  .check {
    display: flex;
    gap: 0.6rem;
    align-items: flex-start;
  }
  .check input {
    width: 18px;
    height: 18px;
    min-height: 18px;
    margin-top: 2px;
    accent-color: var(--brand);
  }
</style>
