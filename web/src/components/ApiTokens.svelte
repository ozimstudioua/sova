<script>
  import { Plus, Trash2, Copy, KeyRound } from '@lucide/svelte';
  import Dialog from './Dialog.svelte';
  import { confirmAction } from './Confirm.svelte';
  import { api } from '../lib/api.js';
  import { i18n, t, errorText } from '../lib/i18n.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import { relative } from '../lib/format.js';

  const sections = ['clients', 'sites', 'databases', 'files', 'cron', 'backups', 'dns', 'mail', 'server'];
  let list = $state(null);
  let form = $state(null);
  let formError = $state('');
  let made = $state(''); // the new token, shown once
  const madeClusterKey = $derived(made.startsWith('sova_cluster.'));

  async function load() {
    try {
      list = await api.get('/tokens');
    } catch (e) {
      list = [];
    }
  }
  load();

  async function create(e) {
    e.preventDefault();
    formError = '';
    const limited = !form.cluster && form.scope === 'some';
    if (limited && !form.sections.length) {
      formError = t('tok.err.sections');
      return;
    }
    try {
      const r = await api.post('/tokens', { name: form.name.trim(), allowed_ips: form.ips.trim(), cluster: form.cluster, read_only: !form.cluster && form.access === 'read', sections: limited ? form.sections : [] });
      form = null;
      made = r.token;
      load();
    } catch (err) {
      formError = err.code === 'token_invalid' ? t('tok.err.' + err.message) : errorText(err);
    }
  }

  async function remove(x) {
    if (!(await confirmAction(t('tok.confirm_delete', { name: x.name }), t('delete'), true))) return;
    try {
      await api.del('/tokens/' + x.id);
      load();
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }

  async function copy() {
    try {
      await navigator.clipboard.writeText(made);
      toast(t('copied'));
    } catch {
      toast(t('mig.copy_failed'), 'error');
    }
  }
</script>

<section class="panel">
  <div class="panel-head">
    <h2>{t('tok.title')}</h2>
    <button class="btn sm" onclick={() => ((form = { name: '', ips: '', cluster: false, access: 'write', scope: 'all', sections: [] }), (formError = ''))}><Plus size={14} aria-hidden="true" />{t('tok.create')}</button>
  </div>
  <p class="panel-body muted small">{t('tok.intro')} <a href="https://docs.sova.biz.ua/{i18n.lang === 'en' ? 'en/' : ''}api/" target="_blank" rel="noopener">{t('tok.docs')}</a></p>
  {#if list?.length}
    <ul class="list">
      {#each list as x (x.id)}
        <li>
          <KeyRound size={18} aria-hidden="true" />
          <div class="main">
            <strong>{x.name}</strong> {#if x.cluster}<span class="small">{t('nav.cluster')}</span>{/if} <code class="small">{x.prefix}…</code>
            <div class="muted small">
              {t('tok.by', { login: x.owner })} ·
              {x.last_used_at ? t('tok.used', { when: relative(x.last_used_at), ip: x.last_ip }) : t('tok.unused')}
              {#if !x.cluster && (x.read_only || x.sections.length)} · {[x.read_only && t('tok.ro'), ...x.sections.map((s) => t('tok.s.' + s))].filter(Boolean).join(' · ')}{/if}
              {#if x.allowed_ips} · {t('tok.only', { ips: x.allowed_ips })}{/if}
            </div>
          </div>
          <button class="btn ghost sm icon" onclick={() => remove(x)} aria-label={t('delete')}><Trash2 size={15} aria-hidden="true" /></button>
        </li>
      {/each}
    </ul>
  {/if}
</section>

<Dialog open={!!form} title={t('tok.create')} onclose={() => (form = null)}>
  {#if form}
    <form id="tok-form" class="form" onsubmit={create}>
      <label class="cluster">
        <input type="checkbox" bind:checked={form.cluster} />
        {t('tok.cluster')}
      </label>
      {#if form.cluster}<p class="muted small">{t('tok.cluster_hint')}</p>{/if}
      <label class="field">
        <span>{t('tok.name')}</span>
        <input bind:value={form.name} required maxlength="60" placeholder={form.cluster ? t('nav.cluster') : t('tok.name_ph')} />
      </label>
      <label class="field">
        <span>{t('tok.ips')}</span>
        <input bind:value={form.ips} spellcheck="false" autocapitalize="none" placeholder="203.0.113.10, 2001:db8::/48" />
        <span class="hint">{t(form.cluster ? 'tok.cluster_ips' : 'tok.ips_hint')}</span>
      </label>
      {#if !form.cluster}
        <fieldset>
          <legend>{t('tok.rights')}</legend>
          <label><input type="radio" value="write" bind:group={form.access} />{t('tok.rw')}</label>
          <label><input type="radio" value="read" bind:group={form.access} />{t('tok.ro')}</label>
          {#if form.access === 'read'}<p class="hint">{t('tok.ro_hint')}</p>{/if}
        </fieldset>
        <fieldset>
          <legend>{t('tok.scope')}</legend>
          <label><input type="radio" value="all" bind:group={form.scope} />{t('tok.scope_all')}</label>
          <label><input type="radio" value="some" bind:group={form.scope} />{t('tok.scope_some')}</label>
          {#if form.scope === 'some'}
            <div class="sections">
              {#each sections as s (s)}
                <label><input type="checkbox" value={s} bind:group={form.sections} />{t('tok.s.' + s)}</label>
              {/each}
            </div>
            <p class="hint">{t('tok.scope_hint')}</p>
          {/if}
        </fieldset>
      {/if}
      {#if formError}<p class="error" role="alert">{formError}</p>{/if}
    </form>
  {/if}
  {#snippet actions()}
    <button class="btn" onclick={() => (form = null)}>{t('cancel')}</button>
    <button class="btn primary" form="tok-form">{t(form?.cluster ? 'tok.cluster_create' : 'tok.create')}</button>
  {/snippet}
</Dialog>

<Dialog open={!!made} title={t(madeClusterKey ? 'tok.cluster_made' : 'tok.made')} onclose={() => (made = '')}>
  {#if made}
    {#if madeClusterKey}
      <div class="address">
        <p class="small muted">{t('tok.cluster_address')}</p>
        <code>{location.origin}</code>
      </div>
    {/if}
    <p>{t(madeClusterKey ? 'tok.cluster_once' : 'tok.made_hint')}</p>
    <div class="token"><code>{made}</code><button class="btn sm" onclick={copy}><Copy size={14} aria-hidden="true" />{t('copy')}</button></div>
    <p class="muted small">{t(madeClusterKey ? 'tok.cluster_copy' : 'tok.usage')}</p>
  {/if}
  {#snippet actions()}
    <button class="btn primary" onclick={() => (made = '')}>{t('tok.done')}</button>
  {/snippet}
</Dialog>

<style>
  .form { display: grid; gap: 1rem; }
  .cluster + p { margin-top: -.55rem; }
  .cluster { display: flex; align-items: center; gap: .5rem; font-weight: 500; cursor: pointer; }
  fieldset { border: 0; margin: 0; padding: 0; display: flex; flex-wrap: wrap; gap: .5rem 1.25rem; min-width: 0; }
  legend { padding: 0; margin-bottom: .4rem; font-weight: 500; }
  fieldset label { display: flex; align-items: center; gap: .5rem; cursor: pointer; }
  fieldset .hint { flex-basis: 100%; margin: 0; color: var(--ink-3); font-size: .85rem; }
  .sections { flex-basis: 100%; display: grid; grid-template-columns: repeat(auto-fill, minmax(13rem, 1fr)); gap: .5rem 1.25rem; padding: .7rem; background: var(--surface-2); border-radius: var(--r-md); }
  .address code, .token code { user-select: all; overflow-wrap: anywhere; }
  .list {
    list-style: none;
    margin: 0;
    padding: 0;
  }
  .list li {
    display: flex;
    align-items: center;
    gap: 0.85rem;
    padding: 0.8rem 1.1rem;
    border-top: 1px solid var(--line);
    color: var(--ink-2);
  }
  .main {
    flex: 1;
    min-width: 0;
    color: var(--ink);
  }
  .token {
    display: flex;
    gap: 0.6rem;
    align-items: center;
    padding: 0.7rem;
    background: var(--surface-2);
    border: 1px solid var(--line);
    border-radius: var(--r-md);
    word-break: break-all;
    margin: 0;
  }
  .token code {
    flex: 1;
  }
</style>
