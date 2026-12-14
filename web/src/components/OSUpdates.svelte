<script>
  import { onDestroy } from 'svelte';
  import { RefreshCw, ShieldAlert, ShieldCheck, LoaderCircle, Power } from '@lucide/svelte';
  import { confirmAction } from './Confirm.svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import { dateTime } from '../lib/format.js';

  let data = $state(null);
  let error = $state(null);
  let checking = $state(false);
  let showAll = $state(false);

  async function load(refresh = false) {
    try {
      data = await api.get('/system/updates' + (refresh ? '?refresh=1' : ''));
      error = null;
    } catch (e) {
      error = e;
    }
  }
  load();
  // While an upgrade runs, look again every few seconds.
  const timer = setInterval(() => data?.running && !document.hidden && load(), 5000);
  onDestroy(() => clearInterval(timer));

  async function check() {
    checking = true;
    await load(true);
    checking = false;
  }

  const u = $derived(data?.updates);
  const groups = ['php', 'db', 'web', 'mail', 'ssh', 'kernel', 'system'];
  const byGroup = $derived.by(() => {
    const m = {};
    for (const p of u?.packages || []) (m[p.group] ||= []).push(p);
    return groups.filter((g) => m[g]).map((g) => ({ g, list: m[g], security: m[g].filter((p) => p.security).length }));
  });

  async function upgrade(securityOnly) {
    const n = securityOnly ? u.security : u.packages.length;
    if (!(await confirmAction(t(securityOnly ? 'os.confirm_security' : 'os.confirm_all', { n }), t('os.install')))) return;
    try {
      await api.post('/system/updates/upgrade', { security_only: securityOnly });
      toast(t('os.started'));
      data.running = true;
      data.failed = null;
    } catch (e) {
      toast(errorText(e), 'error', 8000);
    }
  }

  async function setAuto(e) {
    const on = e.currentTarget.checked;
    try {
      const r = await api.put('/system/updates/auto', { on });
      data.updates = r.updates;
      toast(on ? t('os.auto_on') : t('os.auto_off'));
    } catch (err) {
      e.currentTarget.checked = !on;
      toast(errorText(err), 'error', 8000);
    }
  }
</script>

<section class="panel">
  <div class="panel-head">
    <h2>{t('os.title')}</h2>
    <button class="btn sm" onclick={check} disabled={checking || data?.running}>
      <RefreshCw size={14} class={checking ? 'spin' : ''} aria-hidden="true" />{t('os.check')}
    </button>
  </div>
  <div class="panel-body body">
    {#if error}
      <div class="callout crit" role="alert">{errorText(error)}</div>
    {:else if !u}
      <p class="muted">{checking ? t('os.checking') : t('loading')}</p>
    {:else}
      {#if data.failed && !data.running}
        <div class="callout crit" role="alert">
          <strong>{t('os.failed', { at: dateTime(data.failed.at) })}</strong>
          <p class="why">{data.failed.hosts.length ? t('os.failed_mirror', { hosts: data.failed.hosts.join(', ') }) : t('os.failed_other')}</p>
          <details>
            <summary>{t('os.failed_details')}</summary>
            <pre>{data.failed.error}</pre>
          </details>
        </div>
      {/if}
      {#if data.running}
        <p class="line"><LoaderCircle size={16} class="spin" aria-hidden="true" />{t('os.running')}</p>
      {:else if u.packages.length === 0}
        <p class="line ok"><ShieldCheck size={18} aria-hidden="true" />{t('os.none')}</p>
      {:else}
        <p class="line" class:warn={u.security > 0}>
          {#if u.security > 0}<ShieldAlert size={18} aria-hidden="true" />{/if}
          {t('os.summary', { n: u.packages.length, s: u.security })}
        </p>
        {#if u.security > 0}
          <p class="secnames small">{t('os.security_list')}: {u.packages.filter((p) => p.security).map((p) => p.name).join(', ')}</p>
        {/if}
        <div class="groups">
          {#each byGroup as gr}
            <span class="chip" class:sec={gr.security}>{t('os.group.' + gr.g)}: {gr.list.length}{#if gr.security} · {t('os.sec_short', { n: gr.security })}{/if}</span>
          {/each}
        </div>
        <div class="row">
          {#if u.security > 0}<button class="btn primary" onclick={() => upgrade(true)}>{t('os.install_security', { n: u.security })}</button>{/if}
          <button class="btn" class:primary={u.security === 0} onclick={() => upgrade(false)}>{t('os.install_all', { n: u.packages.length })}</button>
          <button class="btn ghost sm" onclick={() => (showAll = !showAll)}>{showAll ? t('os.hide_list') : t('os.show_list')}</button>
        </div>
        {#if showAll}
          <table class="table">
            <thead><tr><th>{t('os.col.pkg')}</th><th>{t('os.col.from')}</th><th>{t('os.col.to')}</th></tr></thead>
            <tbody>
              {#each u.packages as p (p.name)}
                <tr>
                  <td>{p.name}{#if p.security} <span class="chip sec">{t('os.security')}</span>{/if}</td>
                  <td class="small muted">{p.from}</td>
                  <td class="small">{p.to}</td>
                </tr>
              {/each}
            </tbody>
          </table>
        {/if}
      {/if}

      {#if u.reboot_required}
        <div class="callout warn"><Power size={15} aria-hidden="true" /> {t('os.reboot', { pkgs: (u.reboot_for || []).join(', ') || '—' })}</div>
      {/if}

      <label class="check">
        <input type="checkbox" checked={u.auto} onchange={setAuto} />
        <span>
          <strong>{t('os.auto')}</strong>
          <span class="muted small block">{t('os.auto_hint')}</span>
        </span>
      </label>
      <p class="muted small">{t('os.checked', { at: dateTime(u.checked_at) })}</p>
    {/if}
  </div>
</section>

<style>
  .body {
    display: grid;
    gap: 0.9rem;
  }
  .why {
    margin: 0.3rem 0;
  }
  pre {
    margin: 0.4rem 0 0;
    max-height: 14rem;
    overflow: auto;
    white-space: pre-wrap;
    overflow-wrap: anywhere;
    font-size: 0.8rem;
  }
  .line {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    margin: 0;
    font-weight: 500;
  }
  .ok {
    color: var(--good-text);
  }
  .warn {
    color: var(--warn-text);
  }
  .secnames {
    margin: -0.4rem 0 0;
    color: var(--ink-2);
    overflow-wrap: anywhere;
  }
  .groups {
    display: flex;
    flex-wrap: wrap;
    gap: 0.4rem;
  }
  .chip {
    display: inline-block;
    padding: 0.15rem 0.55rem;
    border-radius: 999px;
    background: var(--surface-2);
    border: 1px solid var(--line);
    font-size: 0.8rem;
  }
  .chip.sec {
    border-color: var(--warn);
    color: var(--warn-text);
  }
  .row {
    display: flex;
    gap: 0.6rem;
    flex-wrap: wrap;
    align-items: center;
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
  .body :global(.spin) {
    animation: spin 1s linear infinite;
  }
</style>
