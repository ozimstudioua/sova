<script>
  // People let in to this site: an invitation link, rights, taking it back.
  import { UserRoundPlus, Trash2, Copy, TriangleAlert } from '@lucide/svelte';
  import { confirmAction } from './Confirm.svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { relative, dateTime } from '../lib/format.js';
  import { toast } from '../lib/toast.svelte.js';

  let { site } = $props();
  let data = $state(null);
  let error = $state(null);
  let form = $state({ note: '', files: true, databases: false });
  let made = $state(null);
  let busy = $state(false);

  async function load() {
    try {
      data = await api.get(`/sites/${site.id}/access`);
      error = null;
    } catch (e) {
      error = e;
    }
  }
  load();

  async function invite(e) {
    e.preventDefault();
    busy = true;
    try {
      const r = await api.post(`/sites/${site.id}/access`, form);
      made = { link: `${location.origin}/#invite=${r.token}`, days: r.days };
      form = { note: '', files: true, databases: false };
    } catch (err) {
      toast(errorText(err), 'error');
    }
    busy = false;
    load();
  }
  async function rights(a, patch) {
    try {
      await api.patch(`/sites/${site.id}/access/${a.id}`, { files: a.files, databases: a.databases, ...patch });
      toast(t('saved'));
    } catch (err) {
      toast(errorText(err), 'error');
    }
    load();
  }
  const who = (a) => a.login || a.note || t('share.unnamed');
  async function revoke(a) {
    if (!(await confirmAction(t(a.login ? 'share.revoke_confirm' : 'share.cancel_confirm', { u: who(a), d: site.domain }), t('share.revoke'), true))) return;
    try {
      await api.del(`/sites/${site.id}/access/${a.id}`);
      if (!a.login) made = null;
      toast(t('share.revoked'));
    } catch (err) {
      toast(errorText(err), 'error');
    }
    load();
  }
  async function copy() {
    try {
      await navigator.clipboard.writeText(made.link);
      toast(t('copied'));
    } catch {
      /* needs HTTPS or localhost */
    }
  }
</script>

{#if error}<div class="callout crit" role="alert">{errorText(error)}</div>{/if}
{#if data}
  <section class="panel">
    <div class="panel-head"><h2>{t('share.title')}</h2></div>
    <div class="panel-body body">
      <p class="muted small">{t('share.hint')}</p>
      {#if data.people.length}
        <ul>
          {#each data.people as a (a.id)}
            <li>
              <span class="what">
                <strong>{who(a)}</strong>
                <span class="muted small">
                  {#if a.login}{a.note ? a.note + ' · ' : ''}{a.seen_at ? t('share.seen', { t: relative(a.seen_at) }) : ''}
                  {:else if a.expires_at * 1000 < Date.now()}{t('share.expired')}
                  {:else}{t('share.waiting', { t: dateTime(a.expires_at) })}{/if}
                </span>
              </span>
              <span class="rights">
                <label class="check"><input type="checkbox" checked={a.files} onchange={(e) => rights(a, { files: e.target.checked })} />{t('share.files')}</label>
                <label class="check"><input type="checkbox" checked={a.databases} onchange={(e) => rights(a, { databases: e.target.checked })} />{t('share.databases')}</label>
                <button class="btn sm ghost icon danger-text" onclick={() => revoke(a)} title={t('share.revoke')} aria-label="{t('share.revoke')}: {who(a)}"><Trash2 size={15} aria-hidden="true" /></button>
              </span>
            </li>
          {/each}
        </ul>
      {/if}
    </div>
  </section>

  <section class="panel">
    <div class="panel-head"><h2>{t('share.invite')}</h2></div>
    <form class="panel-body body" onsubmit={invite}>
      <label class="field narrow">
        <span>{t('share.note')}</span>
        <input bind:value={form.note} maxlength="80" placeholder={t('share.note_example')} />
      </label>
      <p class="muted small">{t('share.always')}</p>
      <label class="check"><input type="checkbox" bind:checked={form.files} /><span>{t('share.files')}<span class="muted small block">{t('share.files_hint')}</span></span></label>
      <label class="check"><input type="checkbox" bind:checked={form.databases} /><span>{t('share.databases')}<span class="muted small block">{t('share.databases_hint')}</span></span></label>
      {#if form.files && data.neighbours.length}
        <div class="callout warn"><TriangleAlert size={17} aria-hidden="true" /><span>{t('share.neighbours', { o: site.owner, l: data.neighbours.slice(0, 5).join(', ') + (data.neighbours.length > 5 ? '…' : '') })}</span></div>
      {/if}
      <div><button class="btn primary" disabled={busy}><UserRoundPlus size={16} aria-hidden="true" />{t('share.make')}</button></div>
      {#if made}
        <div class="callout made" role="status">
          <p>{t('share.made', { n: made.days })}</p>
          <code>{made.link}</code>
          <button type="button" class="btn sm" onclick={copy}><Copy size={14} aria-hidden="true" />{t('copy')}</button>
        </div>
      {/if}
    </form>
  </section>
{/if}

<style>
  .body {
    display: grid;
    gap: 0.9rem;
  }
  p {
    margin: 0;
  }
  ul {
    list-style: none;
    margin: 0;
    padding: 0;
  }
  li {
    display: flex;
    flex-wrap: wrap;
    justify-content: space-between;
    align-items: center;
    gap: 0.5rem 1rem;
    padding: 0.6rem 0;
    border-top: 1px solid var(--line);
  }
  li:first-child {
    border-top: 0;
  }
  .what {
    display: grid;
    min-width: 0;
    overflow-wrap: anywhere;
  }
  .rights {
    display: flex;
    align-items: center;
    gap: 1rem;
  }
  .narrow {
    max-width: 24rem;
  }
  .block {
    display: block;
  }
  .made {
    display: grid;
    gap: 0.6rem;
    justify-items: start;
  }
  code {
    overflow-wrap: anywhere;
  }
</style>
