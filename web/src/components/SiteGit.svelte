<script>
  import { GitBranch, Rocket, Copy, KeyRound, Webhook, LoaderCircle, Unlink, CircleCheck, CircleX, RefreshCw } from '@lucide/svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { relative } from '../lib/format.js';
  import { toast } from '../lib/toast.svelte.js';
  import { confirmAction } from './Confirm.svelte';

  let { site, onhistory } = $props();

  let data = $state(null);
  let form = $state(null);
  let formError = $state('');
  let busy = $state(false);

  // keepForm: a poll while a deploy runs must not undo what is being typed.
  async function load(keepForm = false) {
    try {
      data = await api.get(`/sites/${site.id}/git`);
      if (keepForm && form) return;
      const c = data.config;
      form = c
        ? { repo: c.repo, branch: c.branch, dir: c.dir, commands: c.commands, auto: c.auto }
        : { repo: '', branch: 'main', dir: data.default_dir, commands: '', auto: false };
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }
  load();

  // While a deploy runs, follow it.
  $effect(() => {
    if (!data?.running) return;
    const timer = setInterval(() => load(true), 3000);
    return () => clearInterval(timer);
  });

  async function save(e) {
    e.preventDefault();
    busy = true;
    formError = '';
    try {
      await api.put(`/sites/${site.id}/git`, form);
      toast(t('saved'));
      await load();
    } catch (err) {
      formError = errorText(err);
    } finally {
      busy = false;
    }
  }
  async function deploy() {
    try {
      await api.post(`/sites/${site.id}/git/deploy`);
      toast(t('git.queued'));
      data.running = true;
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }
  async function renewKey() {
    if (!(await confirmAction(t('git.key_renew_confirm'), t('git.key_renew'), true))) return;
    try {
      const r = await api.post(`/sites/${site.id}/git/key`);
      data.public_key = r.public_key;
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }
  async function unlink() {
    if (!(await confirmAction(t('git.unlink_confirm'), t('git.unlink'), true))) return;
    await api.del(`/sites/${site.id}/git`);
    load();
  }
  async function copy(text) {
    try {
      await navigator.clipboard.writeText(text);
      toast(t('copied'));
    } catch {
      /* needs HTTPS */
    }
  }
  const hookURL = $derived(data?.hook_path ? location.origin + data.hook_path : '');
  const usesSSH = $derived(form && !/^https:\/\//.test(form.repo));
</script>

{#if data && form}
  {#if data.config}
    <section class="panel">
      <div class="panel-head">
        <h2><GitBranch size={17} aria-hidden="true" /> {t('git.state')}</h2>
        <button class="btn primary" onclick={deploy} disabled={data.running}>
          {#if data.running}<LoaderCircle size={16} class="spin" aria-hidden="true" />{t('git.running')}{:else}<Rocket size={16} aria-hidden="true" />{t('git.deploy')}{/if}
        </button>
      </div>
      <div class="panel-body state">
        {#if data.config.last_at}
          <p class="last">
            {#if data.config.last_status === 'done'}<CircleCheck size={18} class="good" aria-hidden="true" />{:else}<CircleX size={18} class="bad" aria-hidden="true" />{/if}
            <span>
              {data.config.last_status === 'done' ? t('git.last_ok') : t('git.last_failed')} {relative(data.config.last_at)}
              {#if data.config.last_commit}· <code>{data.config.last_commit}</code> {data.config.last_subject}{/if}
            </span>
          </p>
        {:else}
          <p class="muted">{t('git.never')}</p>
        {/if}
        <p class="muted small">{t('git.history_hint')} <button class="linkbtn" onclick={onhistory}>{t('site.tab.history')}</button></p>
      </div>
    </section>
  {:else}
    <section class="panel panel-body intro">
      <GitBranch size={26} aria-hidden="true" />
      <p>{t(site.access ? 'share.no_git' : 'git.intro')}</p>
    </section>
  {/if}

  {#if !site.access}
  <section class="panel">
    <div class="panel-head"><h2>{t('git.settings')}</h2></div>
    <form class="panel-body form" onsubmit={save}>
      <label class="field">
        <span>{t('git.repo')}</span>
        <input bind:value={form.repo} required placeholder="git@github.com:me/site.git" spellcheck="false" autocomplete="off" />
        <span class="hint">{t('git.repo_hint')}</span>
      </label>
      <div class="grid2">
        <label class="field">
          <span>{t('git.branch')}</span>
          <input bind:value={form.branch} placeholder="main" spellcheck="false" />
        </label>
        <label class="field">
          <span>{t('git.dir')}</span>
          <input bind:value={form.dir} placeholder={data.default_dir} spellcheck="false" />
        </label>
      </div>
      <p class="hint muted small">{t('git.dir_hint')}</p>
      <label class="field">
        <span>{t('git.commands')}</span>
        <textarea rows="4" bind:value={form.commands} spellcheck="false" placeholder={'composer install --no-dev --optimize-autoloader\nphp artisan migrate --force'}></textarea>
        <span class="hint">{t('git.commands_hint')}</span>
      </label>
      <label class="check"><input type="checkbox" bind:checked={form.auto} /><span>{t('git.auto')}</span></label>
      {#if formError}<p class="error" role="alert">{formError}</p>{/if}
      <div class="acts">
        <button class="btn primary" disabled={busy}>{data.config ? t('save') : t('git.connect')}</button>
        {#if data.config}<button type="button" class="btn ghost danger-text" onclick={unlink}><Unlink size={15} aria-hidden="true" />{t('git.unlink')}</button>{/if}
      </div>
    </form>
  </section>

  {#if data.config}
    {#if data.public_key && usesSSH}
      <section class="panel">
        <div class="panel-head">
          <h2><KeyRound size={17} aria-hidden="true" /> {t('git.key')}</h2>
          <button class="btn sm ghost" onclick={renewKey}><RefreshCw size={14} aria-hidden="true" />{t('git.key_renew')}</button>
        </div>
        <div class="panel-body grid">
          <p>{t('git.key_hint')}</p>
          <div class="copyrow">
            <code class="key">{data.public_key}</code>
            <button class="btn sm" onclick={() => copy(data.public_key)}><Copy size={14} aria-hidden="true" />{t('copy')}</button>
          </div>
        </div>
      </section>
    {/if}
    <section class="panel">
      <div class="panel-head"><h2><Webhook size={17} aria-hidden="true" /> {t('git.hook')}</h2></div>
      <div class="panel-body grid">
        {#if !data.config.auto}<p class="callout warn">{t('git.hook_off')}</p>{/if}
        <p>{t('git.hook_hint')}</p>
        <div class="copyrow">
          <code class="key">{hookURL}</code>
          <button class="btn sm" onclick={() => copy(hookURL)}><Copy size={14} aria-hidden="true" />{t('copy')}</button>
        </div>
        <ul class="muted small tips">
          <li>{t('git.hook_github')}</li>
          <li>{t('git.hook_gitlab')}</li>
          <li>{t('git.hook_tls')}</li>
        </ul>
      </div>
    </section>
  {/if}
  {/if}
{:else}
  <p class="muted">{t('loading')}</p>
{/if}

<style>
  h2 {
    display: inline-flex;
    align-items: center;
    gap: 0.5rem;
  }
  section + section {
    margin-top: 1rem;
  }
  .intro {
    display: flex;
    gap: 1rem;
    align-items: center;
    color: var(--ink-2);
  }
  .intro p {
    margin: 0;
  }
  .state {
    display: grid;
    gap: 0.4rem;
  }
  .state p {
    margin: 0;
  }
  .last {
    display: flex;
    gap: 0.5rem;
    align-items: center;
    flex-wrap: wrap;
  }
  .last :global(.good) {
    color: var(--good-text);
  }
  .last :global(.bad) {
    color: var(--crit-text);
  }
  .form,
  .grid {
    display: grid;
    gap: 0.9rem;
  }
  .grid p {
    margin: 0;
  }
  .grid2 {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 0.8rem 1rem;
  }
  textarea {
    font-family: var(--font-mono, monospace);
    font-size: 0.85rem;
  }
  .check {
    display: flex;
    gap: 0.5rem;
    align-items: center;
  }
  .check input {
    width: 16px;
    height: 16px;
    min-height: 16px;
    accent-color: var(--brand);
  }
  .acts {
    display: flex;
    gap: 0.5rem;
    flex-wrap: wrap;
  }
  .copyrow {
    display: flex;
    gap: 0.6rem;
    align-items: flex-start;
  }
  .key {
    flex: 1;
    min-width: 0;
    overflow-wrap: anywhere;
    padding: 0.5rem 0.7rem;
    background: var(--surface-2);
    border-radius: 8px;
    font-size: 0.8rem;
  }
  .tips {
    margin: 0;
    padding-left: 1.2rem;
    display: grid;
    gap: 0.25rem;
  }
  .linkbtn {
    all: unset;
    cursor: pointer;
    color: var(--brand);
    text-decoration: underline;
  }
  .error {
    color: var(--crit-text);
  }
  @media (max-width: 560px) {
    .grid2 {
      grid-template-columns: minmax(0, 1fr);
    }
    .copyrow {
      flex-direction: column;
    }
    .key {
      width: 100%;
    }
  }
</style>
