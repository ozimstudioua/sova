<script>
  import { LayoutTemplate, LoaderCircle, Copy, ExternalLink, CircleCheck, CircleX } from '@lucide/svelte';
  import { api } from '../lib/api.js';
  import { t, errorText, i18n } from '../lib/i18n.svelte.js';
  import { toast } from '../lib/toast.svelte.js';

  let { site, onhistory, ondone } = $props();

  const names = { wordpress: 'WordPress', joomla: 'Joomla', opencart: 'OpenCart', drupal: 'Drupal' };

  let info = $state(null);
  let pick = $state('');
  let form = $state({ title: '', lang: 'uk', login: 'admin', email: '' });
  let formError = $state('');
  let busy = $state(false);
  // What the install gave back: shown until the page is left, the password only here.
  let done = $state(null);
  let task = $state(null);

  async function load() {
    try {
      info = await api.get(`/sites/${site.id}/cms`);
      if (info.running && !task) task = { id: info.running, status: 'running' };
    } catch {
      info = null;
    }
  }
  load();

  function choose(c) {
    pick = c;
    formError = '';
    form = { title: site.domain, lang: i18n.lang === 'en' ? 'en' : 'uk', login: 'admin', email: '' };
  }

  async function install(e) {
    e.preventDefault();
    busy = true;
    formError = '';
    try {
      const r = await api.post(`/sites/${site.id}/cms`, { cms: pick, ...form });
      done = { cms: pick, login: form.login, email: form.email, password: r.password, database: r.database };
      task = { id: r.task, status: 'queued' };
      pick = '';
    } catch (err) {
      formError = errorText(err);
    } finally {
      busy = false;
    }
  }

  // Follow the install until it ends.
  $effect(() => {
    if (!task || task.status === 'done' || task.status === 'failed') return;
    const timer = setInterval(async () => {
      try {
        const list = await api.get(`/tasks?site_id=${site.id}&limit=10`);
        const x = list.find((y) => y.id === task.id);
        if (x) task = x;
        if (x && (x.status === 'done' || x.status === 'failed')) {
          ondone?.();
          if (x.status === 'done') load();
        }
      } catch {}
    }, 3000);
    return () => clearInterval(timer);
  });

  // The installer writes the address of the administration in its log.
  const adminURL = $derived.by(() => {
    const m = task?.log?.match(/(?:administration|finish the install in the browser): (https?:\/\/\S+)/);
    return m ? m[1] : '';
  });
  const finishInBrowser = $derived(/finish the install in the browser/.test(task?.log || ''));
  // The database actually made (another name is taken when one is in the way).
  const dbName = $derived([...(task?.log || '').matchAll(/creating database (\S+)/g)].pop()?.[1] || done?.database);

  function copy(v) {
    navigator.clipboard?.writeText(v).then(() => toast(t('copied')));
  }
</script>

{#if info?.php && (info.empty || task || done)}
  <section class="panel">
    <div class="panel-head">
      <h2><LayoutTemplate size={18} aria-hidden="true" /> {t('cms.title')}</h2>
    </div>
    <div class="panel-body">
      {#if task && task.status !== 'done' && task.status !== 'failed'}
        <p class="state"><LoaderCircle size={18} class="spin" aria-hidden="true" /> {t('cms.installing', { cms: names[done?.cms] || 'CMS' })}</p>
        <p class="muted small">{t('cms.installing_hint')} <button class="linkbtn" onclick={onhistory}>{t('site.tab.history')}</button></p>
      {:else if task?.status === 'failed'}
        <p class="state bad"><CircleX size={18} aria-hidden="true" /> {t('cms.failed')}</p>
        <pre class="err">{task.error}</pre>
        <p class="muted small">{t('cms.failed_hint')}</p>
        <button class="btn" onclick={() => ((task = null), (done = null), load())}>{t('cms.again')}</button>
      {:else if task?.status === 'done'}
        <p class="state ok"><CircleCheck size={18} aria-hidden="true" /> {t(finishInBrowser ? 'cms.done_finish' : 'cms.done', { cms: names[done?.cms] || 'CMS' })}</p>
        {#if adminURL}
          <p><a class="btn primary" href={adminURL} target="_blank" rel="noopener noreferrer">{t(finishInBrowser ? 'cms.finish' : 'cms.open_admin')} <ExternalLink size={14} aria-hidden="true" /></a></p>
        {/if}
        {#if done && !finishInBrowser}
          <dl class="creds">
            <div><dt>{t('cms.login')}</dt><dd><code>{done.login}</code></dd></div>
            <div>
              <dt>{t('cms.password')}</dt>
              <dd>
                <code>{done.password}</code>
                <button class="btn ghost sm icon" onclick={() => copy(done.password)} aria-label={t('copy')} title={t('copy')}><Copy size={14} aria-hidden="true" /></button>
              </dd>
            </div>
          </dl>
          <p class="callout small">{t('cms.save_password')}</p>
        {/if}
        {#if done}<p class="muted small">{t('cms.db_made', { db: dbName })}</p>{/if}
      {:else if !info.mysql}
        <p class="muted">{t('cms.needs_mysql')}</p>
      {:else if !pick}
        <p class="muted small">{t('cms.intro')}</p>
        <div class="cms-grid">
          {#each info.cms as c}
            <button class="cms" onclick={() => choose(c)}>
              <strong>{names[c]}</strong>
              <span class="muted small">{t('cms.about.' + c)}</span>
            </button>
          {/each}
        </div>
      {:else}
        <form class="form" onsubmit={install}>
          <p><strong>{names[pick]}</strong> · <button type="button" class="linkbtn" onclick={() => (pick = '')}>{t('cms.other')}</button></p>
          {#if pick === 'drupal'}<p class="muted small">{t('cms.drupal_note')}</p>{/if}
          <label class="field">
            <span>{t('cms.site_title')}</span>
            <input bind:value={form.title} required maxlength="120" />
          </label>
          <div class="row">
            <label class="field">
              <span>{t('cms.login')}</span>
              <input bind:value={form.login} required minlength="3" maxlength="60" pattern="[A-Za-z0-9_.@\-]+" autocomplete="off" spellcheck="false" />
            </label>
            <label class="field">
              <span>{t('cms.email')}</span>
              <input type="email" bind:value={form.email} required autocomplete="email" />
            </label>
          </div>
          <div class="field">
            <span>{t('cms.lang')}</span>
            <div class="segmented" role="group" aria-label={t('cms.lang')}>
              <button type="button" aria-pressed={form.lang === 'uk'} onclick={() => (form.lang = 'uk')}>Українська</button>
              <button type="button" aria-pressed={form.lang === 'en'} onclick={() => (form.lang = 'en')}>English</button>
            </div>
          </div>
          <p class="muted small">{t('cms.what_happens')}</p>
          {#if formError}<p class="error" role="alert">{formError}</p>{/if}
          <div>
            <button class="btn primary" disabled={busy}>
              {#if busy}<LoaderCircle size={16} class="spin" aria-hidden="true" />{/if}
              {t('cms.install', { cms: names[pick] })}
            </button>
          </div>
        </form>
      {/if}
    </div>
  </section>
{/if}

<style>
  h2 {
    display: flex;
    align-items: center;
    gap: 0.5rem;
  }
  .cms-grid {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(190px, 1fr));
    gap: 0.75rem;
    margin-top: 0.75rem;
  }
  .cms {
    display: grid;
    gap: 0.25rem;
    text-align: left;
    padding: 0.85rem 1rem;
    border: 1px solid var(--line);
    border-radius: var(--r-md);
    background: var(--surface);
    color: var(--ink);
    font: inherit;
    cursor: pointer;
  }
  .cms:hover,
  .cms:focus-visible {
    border-color: var(--brand);
    background: var(--surface-2);
  }
  .form {
    display: grid;
    gap: 1rem;
    max-width: 560px;
  }
  .row {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(200px, 1fr));
    gap: 1rem;
  }
  .state {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    font-weight: 500;
  }
  .state.ok {
    color: var(--good-text);
  }
  .state.bad {
    color: var(--crit-text);
  }
  .creds {
    display: grid;
    gap: 0.4rem;
    margin: 1rem 0;
  }
  .creds div {
    display: flex;
    gap: 0.75rem;
    align-items: center;
  }
  .creds dt {
    min-width: 6rem;
    color: var(--ink-2);
  }
  .creds dd {
    display: flex;
    align-items: center;
    gap: 0.4rem;
    margin: 0;
  }
  .err {
    white-space: pre-wrap;
    font-size: 0.8125rem;
    background: var(--surface-2);
    padding: 0.75rem;
    border-radius: var(--r-md);
    max-height: 14rem;
    overflow: auto;
  }
</style>
