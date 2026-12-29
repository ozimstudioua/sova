<script>
  import NoticeTable from '../components/NoticeTable.svelte';
  import { onDestroy } from 'svelte';
  import { RefreshCw, Download, LoaderCircle, CircleCheck, CircleAlert } from '@lucide/svelte';
  import { confirmAction } from '../components/Confirm.svelte';
  import { api } from '../lib/api.js';
  import { session } from '../lib/session.svelte.js';
  import { refreshSystem } from '../lib/health.svelte.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import { dateTime } from '../lib/format.js';
  import ModuleUpdates from '../components/ModuleUpdates.svelte';
  import OSUpdates from '../components/OSUpdates.svelte';

  let data = $state(null);
  let error = $state(null);
  let checking = $state(false);
  let modules = $state();
  // Set while an update we started runs: the panel restarts in the middle.
  let waiting = $state(false);

  async function load(refresh) {
    try {
      data = await api.get('/update' + (refresh ? '?refresh=1' : ''));
      error = null;
    } catch (e) {
      if (!waiting) error = e;
    }
  }
  load();

  async function check() {
    checking = true;
    await Promise.all([load(true), modules?.load(true)]);
    refreshSystem(); // the number in the menu
    checking = false;
  }

  const running = $derived(waiting || data?.status?.running);

  async function start() {
    let text = t('upd.confirm', { from: data.current, to: data.latest });
    if (data.busy_tasks) text += '\n\n' + t('upd.busy', { n: data.busy_tasks });
    if (!(await confirmAction(text, t('upd.install')))) return;
    try {
      await api.post('/update');
      waiting = true;
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }

  // While updating, follow the log; once the panel answers with a new
  // version, reload so the browser gets the new interface.
  const timer = setInterval(async () => {
    if (!running) return;
    try {
      const s = await api.get('/session');
      if (s.version && s.version !== session.version) {
        toast(t('upd.done', { v: s.version }));
        setTimeout(() => location.reload(), 1200);
        return;
      }
    } catch {
      return; // restarting
    }
    await load();
    if (waiting && data?.status && !data.status.running && data.status.result === 'failed') waiting = false;
  }, 2000);
  onDestroy(() => clearInterval(timer));

  async function setAuto(e) {
    try {
      const s = await api.put('/update/settings', { auto: e.target.checked });
      data.settings = s;
      toast(s.auto ? t('upd.auto_on') : t('upd.auto_off'));
    } catch (err) {
      e.target.checked = !e.target.checked;
      toast(errorText(err), 'error');
    }
  }

  let logEl = $state();
  $effect(() => {
    data?.status?.log;
    if (logEl) logEl.scrollTop = logEl.scrollHeight;
  });
</script>

<div class="page narrow">
  <div class="page-head"><p>{t('upd.intro')}</p></div>
  {#if error}<div class="callout crit" role="alert">{errorText(error)}</div>{/if}

  {#if data}
    <section class="panel panel-body state">
      <div class="versions">
        <div>
          <div class="muted small">{t('upd.current')}</div>
          <div class="ver">{data.current}</div>
        </div>
        <div>
          <div class="muted small">{t('upd.latest')}</div>
          <div class="ver">{data.latest || '—'}</div>
        </div>
      </div>

      {#if running}
        <p class="line busy" role="status"><LoaderCircle size={18} class="spin" aria-hidden="true" />{t('upd.running')}</p>
      {:else if data.available}
        <p class="line"><Download size={18} aria-hidden="true" />{t('upd.available', { v: data.latest })}</p>
        <button class="btn primary" onclick={start}><Download size={16} aria-hidden="true" />{t('upd.install_v', { v: data.latest })}</button>
      {:else if data.latest}
        <p class="line ok"><CircleCheck size={18} aria-hidden="true" />{t('upd.uptodate')}</p>
      {/if}
      {#if data.check_err}
        <p class="line crit"><CircleAlert size={18} aria-hidden="true" />{t('upd.check_failed')}: {data.check_err}</p>
      {/if}

      <div class="row">
        <button class="btn ghost sm" onclick={check} disabled={checking || running}>
          <RefreshCw size={15} class={checking ? 'spin' : ''} aria-hidden="true" />{t('upd.check')}
        </button>
        {#if data.checked_at > 0}<span class="muted small">{t('upd.checked', { at: dateTime(data.checked_at) })}</span>{/if}
      </div>
    </section>

    <section class="panel panel-body">
      <label class="check">
        <input type="checkbox" checked={data.settings.auto} onchange={setAuto} />
        <span>
          <strong>{t('upd.auto')}</strong>
          <span class="muted small block">{t('upd.auto_hint')}</span>
        </span>
      </label>
    </section>

    {#if data.status?.log}
      <section class="panel panel-body">
        <h2>
          {t('upd.log')}
          {#if !running && data.status.result === 'ok'}<span class="ok small">· {t('upd.result_ok')}</span>{/if}
          {#if !running && data.status.result === 'failed'}<span class="crit small">· {t('upd.result_failed')}</span>{/if}
        </h2>
        {#if data.status.at}<p class="muted small">{dateTime(data.status.at)}</p>{/if}
        <pre bind:this={logEl}>{data.status.log}</pre>
      </section>
    {/if}

    <ModuleUpdates bind:this={modules} />
    <OSUpdates />

  <NoticeTable cats={['updates']} />
    <p class="muted small">{t('upd.source')}: <a href={data.repo + '/releases'} target="_blank" rel="noopener noreferrer">{data.repo.replace('https://', '')}</a></p>
  {:else if !error}
    <p class="muted">{t('loading')}</p>
  {/if}
</div>

<style>
  .narrow {
    max-width: 760px;
  }
  .state {
    display: grid;
    gap: 0.9rem;
    justify-items: start;
  }
  .versions {
    display: flex;
    gap: 2.5rem;
  }
  .ver {
    font-family: var(--font-display);
    font-weight: 500;
    font-size: 1.5rem;
  }
  .line {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    margin: 0;
  }
  .ok {
    color: var(--good-text);
  }
  .crit {
    color: var(--crit-text);
  }
  .row {
    display: flex;
    align-items: center;
    gap: 0.75rem;
    flex-wrap: wrap;
  }
  .check {
    display: flex;
    gap: 0.75rem;
    align-items: flex-start;
    cursor: pointer;
  }
  .check input {
    margin-top: 0.3rem;
  }
  .block {
    display: block;
  }
  .busy :global(.spin),
  .row :global(.spin) {
    animation: spin 1s linear infinite;
  }
  @keyframes spin {
    to {
      transform: rotate(360deg);
    }
  }
  pre {
    margin: 0.5rem 0 0;
    max-height: 22rem;
    overflow: auto;
    white-space: pre-wrap;
    overflow-wrap: anywhere;
    font-size: 0.8125rem;
    background: var(--surface-2);
    padding: 0.75rem;
    border-radius: 8px;
  }
</style>
