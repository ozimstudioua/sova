<script>
  import { onDestroy } from 'svelte';
  import { Trash2, Undo2, Globe, Database, User, UserCog, File, LoaderCircle } from '@lucide/svelte';
  import { confirmAction } from '../components/Confirm.svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { dateTime } from '../lib/format.js';
  import { session } from '../lib/session.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import { keepText } from '../lib/trash.js';

  const isAdmin = $derived(session.user?.role === 'admin');
  const icons = { site: Globe, db: Database, user: User, owner: UserCog, files: File };
  const choices = [0, 24, 72, 168, 336, 720];

  let data = $state(null);
  let error = $state(null);
  let busy = $state(0); // id of the item a request is out for

  async function load() {
    try {
      data = await api.get('/trash');
      error = null;
    } catch (e) {
      error = e;
    }
  }
  load();
  const moving = $derived(!!data?.items.some((x) => x.state !== 'in'));
  const timer = setInterval(() => !document.hidden && moving && load(), 3000);
  onDestroy(() => clearInterval(timer));

  // What was deleted together is shown together, under what it belonged to.
  const rows = $derived.by(() => {
    const items = data?.items || [];
    const ids = new Set(items.map((x) => x.id));
    return items
      .filter((x) => !ids.has(x.parent))
      .flatMap((x) => {
        const kids = items.filter((k) => k.parent === x.id);
        return [{ ...x, kids: kids.length }, ...kids.map((k) => ({ ...k, kid: true, kids: 0 }))];
      });
  });

  async function act(x, fn, text) {
    busy = x.id;
    try {
      if ((await fn()) !== false) toast(text);
    } catch (e) {
      toast(errorText(e), 'error', 7000);
    } finally {
      busy = 0;
      load();
    }
  }
  async function restore(x) {
    const path = `/trash/${x.id}/restore`;
    await act(
      x,
      async () => {
        try {
          await api.post(path);
        } catch (e) {
          if (e.code === 'file_exists') {
            if (!(await confirmAction(t('trash.replace_confirm', { n: x.name }), t('trash.replace')))) return false;
            await api.post(path + '?replace=1');
          } else if (e.code === 'plan_limit' && x.kids) {
            // Not all of it fits the plan: nothing has come back so far.
            if (!(await confirmAction(errorText(e) + ' ' + t('trash.alone_confirm', { n: x.name }), t('trash.restore')))) return false;
            await api.post(path + '?alone=1');
          } else throw e;
        }
      },
      t('trash.restored', { n: x.name }),
    );
  }
  async function purge(x) {
    const text = t('trash.purge_confirm', { n: x.name }) + (x.kids ? ' ' + t('trash.purge_kids', { n: x.kids }) : '');
    if (!(await confirmAction(text, t('trash.purge'), true))) return;
    act(x, () => api.del('/trash/' + x.id), t('trash.deleting', { n: x.name }));
  }
  async function empty() {
    if (!(await confirmAction(t('trash.empty_confirm', { n: data.items.length }), t('trash.empty'), true))) return;
    act({ id: -1 }, () => api.del('/trash'), t('trash.emptying'));
  }
  async function setHours(v) {
    const hours = Number(v);
    if (!hours && !(await confirmAction(t('trash.off_confirm'), t('trash.off'), true))) {
      const keep = data;
      data = null; // the select goes back to what is in force
      data = keep;
      return load();
    }
    try {
      await api.put('/trash/settings', { hours });
      toast(t('saved'));
    } catch (e) {
      toast(errorText(e), 'error');
    }
    load();
  }
</script>

<div class="page">
  <div class="page-head">
    <p>{t(isAdmin ? 'trash.intro' : 'trash.intro_client')}</p>
    {#if data?.items.length}
      <button class="btn danger" onclick={empty} disabled={busy !== 0}><Trash2 size={16} aria-hidden="true" />{t('trash.empty')}</button>
    {/if}
  </div>

  {#if error}<div class="callout crit" role="alert">{errorText(error)}</div>{/if}

  {#if data}
    {#if isAdmin}
      <section class="panel panel-body">
        <label class="field keep">
          <span>{t('trash.keep')}</span>
          {#key data}
            <select value={data.hours} onchange={(e) => setHours(e.currentTarget.value)}>
              {#each choices.includes(data.hours) ? choices : [...choices, data.hours].sort((a, b) => a - b) as h}
                <option value={h}>{h ? keepText(h) : t('trash.off')}</option>
              {/each}
            </select>
          {/key}
          <span class="hint">{t('trash.keep_hint')}</span>
        </label>
      </section>
    {/if}

    {#if rows.length}
      <div class="panel">
        <table class="table">
          <thead>
            <tr>
              <th>{t('trash.col.what')}</th>
              <th>{t('trash.col.deleted')}</th>
              <th>{t('trash.col.goes')}</th>
              <th><span class="sr-only">{t('trash.restore')}</span></th>
            </tr>
          </thead>
          <tbody>
            {#each rows as x (x.id)}
              {@const Icon = icons[x.kind] || File}
              <tr>
                <td>
                  <div class="what" class:kid={x.kid}>
                    <Icon size={16} aria-hidden="true" />
                    <div>
                      <strong>{x.name}</strong>
                      <span class="muted small block">
                        {t('trash.kind.' + x.kind)}{#if x.kind === 'files'}{' · ' + x.data.owner}{:else if x.data.files}{' · ' + t('trash.with_files')}{:else if x.kind === 'site'}{' · ' + t('trash.files_stay')}{/if}
                      </span>
                      {#if x.data.managed_log}<span class="muted small block">{t('trash.log_copy', { id: x.data.token.slice(0, 8) })}</span>{/if}
                      {#if x.error}<span class="err small block">{t('trash.failed')} {x.error}</span>{/if}
                    </div>
                  </div>
                </td>
                <td data-label={t('trash.col.deleted')} class="small">{dateTime(x.created_at)}<span class="muted block">{x.login}</span></td>
                <td data-label={t('trash.col.goes')} class="small">
                  {#if x.state === 'purging'}{t('trash.state.purging')}{:else if x.state === 'opening'}{t('trash.state.opening')}{:else}{dateTime(x.purge_at)}{/if}
                </td>
                <td class="actions">
                  {#if x.state === 'purging' || x.state === 'opening'}
                    {#if !x.error}<LoaderCircle size={16} class="spin" aria-hidden="true" />{/if}
                  {:else}
                    <button class="btn sm" onclick={() => restore(x)} disabled={busy !== 0}><Undo2 size={15} aria-hidden="true" />{t(x.kids ? 'trash.restore_all' : 'trash.restore')}</button>
                    <button class="btn sm ghost icon" onclick={() => purge(x)} disabled={busy !== 0} aria-label="{t('trash.purge')}: {x.name}" title={t('trash.purge')}><Trash2 size={15} aria-hidden="true" /></button>
                  {/if}
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    {:else}
      <div class="panel panel-body empty">
        <Trash2 size={26} aria-hidden="true" />
        <p>{t('trash.none')}</p>
      </div>
    {/if}
  {:else if !error}
    <p class="muted">{t('loading')}</p>
  {/if}
</div>

<style>
  .keep select {
    width: auto;
    max-width: 100%;
    justify-self: start;
  }
  .what {
    display: flex;
    gap: 0.6rem;
    align-items: flex-start;
    min-width: 0;
  }
  .what :global(svg) {
    flex: none;
    margin-top: 0.2rem;
    color: var(--muted);
  }
  .what strong {
    overflow-wrap: anywhere;
  }
  .kid {
    padding-left: 1.6rem;
  }
  .err {
    color: var(--crit-text);
    overflow-wrap: anywhere;
  }
  .empty {
    display: grid;
    justify-items: center;
    gap: 0.6rem;
    text-align: center;
    color: var(--muted);
  }
</style>
