<script>
  import NoticeTable from '../components/NoticeTable.svelte';
  import { onDestroy } from 'svelte';
  import { RefreshCw, Play, Square, RotateCw, FileCog, Power, PowerOff, Ellipsis } from '@lucide/svelte';
  import { confirmAction } from '../components/Confirm.svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { bytes, locale } from '../lib/format.js';
  import { toast } from '../lib/toast.svelte.js';
  import { refreshSystem, system } from '../lib/health.svelte.js';
  import SwapPanel from '../components/SwapPanel.svelte';
  import ServerSettings from '../components/ServerSettings.svelte';

  let list = $state(null);
  let error = $state(null);
  let busy = $state({});
  let menu = $state(null);
  let rebooting = $state(false);
  let previousBoot = $state('');
  let rebootTimeout;

  async function reboot() {
    if (rebooting) return;
    const host = system.data?.info?.hostname || location.hostname;
    if (!(await confirmAction(t('svc.reboot_confirm', { host }), t('svc.reboot'), true))) return;
    rebooting = true;
    try {
      const result = await api.post('/system/reboot', { confirm: true });
      previousBoot = result.boot;
      rebootTimeout = setTimeout(() => {
        previousBoot = '';
        rebooting = false;
        toast(t('svc.reboot_unknown'), 'error', 12000);
      }, 5 * 60 * 1000);
    } catch (e) {
      rebooting = false;
      toast(e.status === 0 ? t('svc.reboot_unknown') : errorText(e), 'error', 10000);
    }
  }

  // Use the existing system poll. A successful response before shutdown
  // or a restart of just the panel does not establish a new boot.
  $effect(() => {
    const boot = system.data?.boot;
    if (!previousBoot || !boot || previousBoot === boot) return;
    clearTimeout(rebootTimeout);
    previousBoot = '';
    rebooting = false;
    toast(t('svc.reboot_done'));
    load(true);
  });

  async function load(fresh = false) {
    try {
      list = await api.get('/services' + (fresh ? '?fresh=1' : ''));
      error = null;
    } catch (e) {
      error = e;
    }
  }
  load();
  const timer = setInterval(() => !document.hidden && !rebooting && load(), 15000);
  onDestroy(() => {
    clearInterval(timer);
    clearTimeout(rebootTimeout);
  });

  const icons = { start: Play, stop: Square, restart: RotateCw, reload: FileCog, enable: Power, disable: PowerOff };

  function actionsFor(s) {
    if (s.protected) return ['restart', 'reload'];
    const a = s.active === 'active' ? ['restart', 'reload', 'stop'] : ['start'];
    if (s.enabled === 'enabled') a.push('disable');
    else if (s.enabled === 'disabled') a.push('enable');
    return a;
  }

  async function run(s, action) {
    menu = null;
    if (['stop', 'restart', 'disable'].includes(action)) {
      const ok = await confirmAction(t('svc.confirm.' + action, { name: s.name }), t('svc.action.' + action), action !== 'restart');
      if (!ok) return;
    }
    busy[s.unit] = action;
    try {
      await api.post(`/services/${encodeURIComponent(s.unit)}/${action}`);
      toast(t('svc.done.' + action, { name: s.name }));
      await load(true);
      refreshSystem();
    } catch (e) {
      toast(errorText(e), 'error', 7000);
    } finally {
      delete busy[s.unit];
    }
  }

  function stateLabel(s) {
    const k = 'svc.state.' + s.active;
    const v = t(k);
    return v === k ? s.active : v;
  }
  function autostart(s) {
    const k = 'svc.autostart.' + s.enabled;
    const v = t(k);
    return v === k ? s.enabled : v;
  }
  function since(s) {
    if (!s.since) return '—';
    const d = new Date(s.since.replace(/^\w+ /, '').replace(/ [A-Z]+$/, ''));
    return isNaN(d) ? s.since : d.toLocaleString(locale(), { day: '2-digit', month: 'short', hour: '2-digit', minute: '2-digit' });
  }
</script>

<svelte:window onclick={(e) => menu && !e.target.closest('.more') && (menu = null)} />

<div class="page">
  <div class="page-head">
    <p>{t('svc.intro')}</p>
    <div class="server-actions">
      <button class="btn" onclick={() => load(true)} disabled={rebooting}>
        <RefreshCw size={16} aria-hidden="true" />
        {t('refresh')}
      </button>
      <button class="btn danger" onclick={reboot} disabled={rebooting}>
        <Power size={16} aria-hidden="true" />
        {t('svc.reboot')}
      </button>
    </div>
  </div>

  {#if rebooting}
    <div class="callout warn" role="status">{t(previousBoot ? 'svc.reboot_wait' : 'svc.reboot_request')}</div>
  {:else if error}
    <div class="callout crit" role="alert">{errorText(error)}</div>
  {/if}

  {#if list === null && !error}
    <p class="muted">{t('loading')}</p>
  {:else if list && list.length === 0}
    <div class="panel panel-body muted">{t('svc.empty')}</div>
  {:else if list}
    <div class="panel" inert={rebooting}>
      <table class="table">
        <thead>
          <tr>
            <th>{t('svc.col.service')}</th>
            <th>{t('svc.col.state')}</th>
            <th>{t('svc.col.memory')}</th>
            <th>{t('svc.col.autostart')}</th>
            <th>{t('svc.col.since')}</th>
            <th><span class="sr-only">{t('svc.actions', { name: '' })}</span></th>
          </tr>
        </thead>
        <tbody>
          {#each list as s (s.unit)}
            <tr>
              <td>
                <div class="name">{s.name}</div>
                <div class="muted small">{s.unit}</div>
              </td>
              <td data-label={t('svc.col.state')}>
                <span class="state {s.active}">
                  <span class="dot" aria-hidden="true"></span>
                  {stateLabel(s)}
                </span>
              </td>
              <td data-label={t('svc.col.memory')} class="num">{s.memory_bytes ? bytes(s.memory_bytes) : '—'}</td>
              <td data-label={t('svc.col.autostart')}>{autostart(s)}</td>
              <td data-label={t('svc.col.since')} class="small">{since(s)}</td>
              <td class="actions">
                {#if busy[s.unit]}
                  <span class="muted small">{t('svc.action.' + busy[s.unit])}…</span>
                {:else}
                  {@const acts = actionsFor(s)}
                  <button class="btn sm" onclick={() => run(s, acts[0])}>
                    {#if icons[acts[0]]}{@const I = icons[acts[0]]}<I size={15} aria-hidden="true" />{/if}
                    {t('svc.action.' + acts[0])}
                  </button>
                  {#if acts.length > 1}
                    <span class="more">
                      <button
                        class="btn sm icon"
                        aria-label={t('svc.actions', { name: s.name })}
                        aria-expanded={menu === s.unit}
                        onclick={() => (menu = menu === s.unit ? null : s.unit)}
                      >
                        <Ellipsis size={16} aria-hidden="true" />
                      </button>
                      {#if menu === s.unit}
                        <div class="menu" role="menu">
                          {#each acts.slice(1) as a}
                            {@const I = icons[a]}
                            <button role="menuitem" class:danger={a === 'stop' || a === 'disable'} onclick={() => run(s, a)}>
                              <I size={15} aria-hidden="true" />
                              {t('svc.action.' + a)}
                            </button>
                          {/each}
                        </div>
                      {/if}
                    </span>
                  {/if}
                {/if}
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
  {/if}

  <NoticeTable cats={['server']} />
  <ServerSettings />
  <SwapPanel />
</div>

<style>
  .server-actions {
    display: flex;
    flex-wrap: wrap;
    gap: 0.65rem;
  }
  .name {
    font-weight: 600;
  }
  .state {
    display: inline-flex;
    align-items: center;
    gap: 0.45rem;
    font-weight: 500;
  }
  .dot {
    width: 8px;
    height: 8px;
    border-radius: 50%;
    background: var(--ink-3);
  }
  .state.active .dot {
    background: var(--good);
  }
  .state.active {
    color: var(--good-text);
  }
  .state.failed .dot {
    background: var(--crit);
  }
  .state.failed {
    color: var(--crit-text);
  }
  .state.activating .dot,
  .state.deactivating .dot,
  .state.reloading .dot {
    background: var(--warn);
  }
  .actions {
    position: relative;
  }
  .actions .btn + .more {
    margin-left: 0.35rem;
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
    min-width: 230px;
    padding: 0.3rem;
    background: var(--surface);
    border: 1px solid var(--line);
    border-radius: var(--r-md);
    box-shadow: var(--shadow-pop);
    text-align: left;
  }
  .menu button {
    display: flex;
    align-items: center;
    gap: 0.55rem;
    width: 100%;
    min-height: 38px;
    padding: 0 0.65rem;
    border: 0;
    border-radius: var(--r-sm);
    background: none;
    color: var(--ink);
    font: inherit;
    font-size: 0.875rem;
    cursor: pointer;
  }
  .menu button:hover {
    background: var(--surface-2);
  }
  .menu button.danger {
    color: var(--crit-text);
  }
  @media (max-width: 720px) {
    /* On a card the menu hangs from the row of buttons, not from the
       small button, so it stays on the screen. */
    .more {
      position: static;
    }
    .menu {
      left: 0;
      right: auto;
      max-width: calc(100vw - 2.5rem);
    }
  }
</style>
