<script>
  import { Rocket, Check, Minus, Circle, ArrowLeft, ArrowRight, ExternalLink, RefreshCw, EyeOff, Eye } from '@lucide/svelte';
  import ServerSettings from '../components/ServerSettings.svelte';
  import SwapPanel from '../components/SwapPanel.svelte';
  import TelegramCard from '../components/TelegramCard.svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import { navigate } from '../lib/router.svelte.js';
  import { setup, loadSetup, saveSetup, leaveTour, backInTour, setupDone } from '../lib/setup.svelte.js';

  // Where each step's settings live in the panel, for the steps set there.
  const pageOf = { ssh: '/firewall', firewall: '/firewall', mail: '/mail', backups: '/backups', security: '/profile', sites: '/sites', mailboxes: '/mail', copies: '/backups' };

  let cur = $state('');
  let busy = $state(false);

  const data = $derived(setup.data);
  const steps = $derived(data?.steps || []);
  const idx = $derived(Math.max(0, steps.findIndex((s) => s.id === cur)));
  const step = $derived(steps[idx]);

  async function start() {
    backInTour();
    const d = await loadSetup();
    if (!d) return;
    // Where the administrator stopped, else the first step not done yet.
    const first = d.steps.find((s) => s.state === 'todo')?.id || d.steps[0].id;
    cur = d.steps.some((s) => s.id === d.step && s.state !== 'done') ? d.step : first;
  }
  start();

  async function go(id) {
    cur = id;
    window.scrollTo(0, 0);
    try {
      await saveSetup({ step: id });
    } catch {}
  }

  async function refresh() {
    busy = true;
    await loadSetup();
    busy = false;
  }

  async function next() {
    const after = steps.slice(idx + 1).find((s) => s.state !== 'done') || steps[idx + 1];
    if (after) return go(after.id);
    await saveSetup({ step: 'done' });
    toast(t('setup.finished'));
    navigate('/');
  }

  async function skip(on) {
    busy = true;
    try {
      await saveSetup(on ? { skip: step.id } : { unskip: step.id });
      if (on) await next();
    } catch (e) {
      toast(errorText(e), 'error');
    } finally {
      busy = false;
    }
  }

  async function seen() {
    try {
      await saveSetup({ seen: step.id });
    } catch {}
    await next();
  }

  async function hide(on) {
    try {
      await saveSetup({ hidden: on });
      toast(on ? t('setup.hidden') : t('setup.shown'));
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }

  function open(path) {
    leaveTour(step.id);
    navigate(path);
  }

  // ---- what some steps set right here

  let email = $state('');
  $effect(() => {
    if (step?.id === 'admin' || step?.id === 'account') email = step.checks.find((c) => c.key === 'email')?.value || '';
  });
  async function saveEmail(e) {
    e.preventDefault();
    busy = true;
    try {
      await api.patch('/profile', { email: email.trim() });
      toast(t('setup.saved'));
      await loadSetup();
    } catch (err) {
      toast(errorText(err), 'error');
    } finally {
      busy = false;
    }
  }

  let panelDomain = $state('');
  async function panelSite() {
    const list = await api.get('/sites');
    return list.find((x) => x.mode === 'panel');
  }
  async function makePanelSite(e) {
    e.preventDefault();
    busy = true;
    try {
      const res = await api.post('/sites', { domain: panelDomain.trim(), mode: 'panel' });
      toast(t('setup.panel.created'));
      await loadSetup();
      open('/sites/' + res.id);
    } catch (err) {
      toast(errorText(err), 'error', 9000);
    } finally {
      busy = false;
    }
  }
  async function openPanelSite() {
    const x = await panelSite();
    if (x) open('/sites/' + x.id);
  }

  async function autoUpdates(kind, on) {
    busy = true;
    try {
      if (kind === 'panel') await api.put('/update/settings', { auto: on });
      else await api.put('/system/updates/auto', { on });
      await loadSetup();
    } catch (err) {
      toast(errorText(err), 'error', 9000);
    } finally {
      busy = false;
    }
  }

  const check = (k) => step?.checks.find((c) => c.key === k);

  // On a phone the strip scrolls sideways: keep the current step in sight.
  function current(node, on) {
    const show = (v) => {
      const strip = node.closest('ol');
      if (!v || !strip || strip.scrollWidth <= strip.clientWidth) return;
      const li = node.parentElement;
      strip.scrollTo({ left: li.offsetLeft - strip.clientWidth / 2 + li.offsetWidth / 2, behavior: 'smooth' });
    };
    show(on);
    return { update: show };
  }
</script>

{#if data && step}
  <div class="page">
  <div class="tour">
    <nav class="steps panel" aria-label={t('setup.steps')}>
      <div class="progress">
        <Rocket size={18} aria-hidden="true" />
        <strong>{t('setup.progress', { n: setupDone(data), all: steps.length })}</strong>
      </div>
      <ol>
        {#each steps as s, i (s.id)}
          <li>
            <button class="st {s.state}" class:on={s.id === step.id} onclick={() => go(s.id)} title={t('setup.s.' + s.id)} use:current={s.id === step.id} aria-current={s.id === step.id ? 'step' : undefined}>
              <span class="mark" aria-hidden="true">
                {#if s.state === 'done'}<Check size={14} />{:else if s.state === 'skipped'}<Minus size={14} />{:else}{i + 1}{/if}
              </span>
              <span class="label">{t('setup.s.' + s.id)}</span>
              <span class="sr-only">{t('setup.state.' + s.state)}</span>
            </button>
          </li>
        {/each}
      </ol>
      <div class="hide">
        {#if data.hidden}
          <button class="link small" onclick={() => hide(false)}><Eye size={14} aria-hidden="true" /> {t('setup.unhide')}</button>
        {:else}
          <button class="link small" onclick={() => hide(true)}><EyeOff size={14} aria-hidden="true" /> {t('setup.hide')}</button>
        {/if}
      </div>
    </nav>

    <section class="body">
      <div class="panel">
        <div class="panel-head">
          <h2>{idx + 1}. {t('setup.s.' + step.id)}</h2>
          <button class="btn ghost icon" onclick={refresh} disabled={busy} aria-label={t('setup.recheck')} title={t('setup.recheck')}>
            <RefreshCw size={16} aria-hidden="true" class={busy ? 'spin' : ''} />
          </button>
        </div>
        <div class="panel-body">
          <p>{t('setup.why.' + step.id)}</p>
          <ul class="checks">
            {#each step.checks as c (c.key)}
              <li class:ok={c.ok}>
                {#if c.ok}<Check size={16} aria-hidden="true" />{:else}<Circle size={16} aria-hidden="true" />{/if}
                <span>{!c.ok && !c.value && t('setup.c.' + step.id + '.' + c.key + '_none') !== 'setup.c.' + step.id + '.' + c.key + '_none' ? t('setup.c.' + step.id + '.' + c.key + '_none') : t('setup.c.' + step.id + '.' + c.key, { v: c.value || '' })}</span>
              </li>
            {/each}
          </ul>
          {#if step.state === 'skipped'}
            <div class="callout">{t('setup.skipped_note')}</div>
          {/if}
        </div>
      </div>

      {#if step.id === 'account'}
        <div class="panel">
          <form class="panel-body form" onsubmit={saveEmail}>
            <label class="field">
              <span>{t('setup.admin.email')}</span>
              <input type="email" bind:value={email} maxlength="200" required />
              <span class="muted small">{t('setup.admin.email_hint')}</span>
            </label>
            <div><button class="btn" disabled={busy}>{t('save')}</button></div>
          </form>
        </div>
      {:else if step.id === 'notify_me'}
        <TelegramCard />
      {:else if step.id === 'tools'}
        <div class="panel">
          <div class="panel-body tools">
            {#each ['files', 'ftp', 'databases', 'cron', 'activity'] as k}
              <div class="tool">
                <div>
                  <strong>{t('nav.' + k)}</strong>
                  <p class="muted small">{t('setup.tool.' + k)}</p>
                </div>
                <button class="btn" onclick={() => open('/' + k)}><ExternalLink size={16} aria-hidden="true" />{t('setup.open_page')}</button>
              </div>
            {/each}
          </div>
        </div>
      {:else if step.id === 'server'}
        <ServerSettings onsaved={refresh} />
        <SwapPanel />
      {:else if step.id === 'admin'}
        <div class="panel">
          <form class="panel-body form" onsubmit={saveEmail}>
            <label class="field">
              <span>{t('setup.admin.email')}</span>
              <input type="email" bind:value={email} maxlength="200" required />
              <span class="muted small">{t('setup.admin.email_hint')}</span>
            </label>
            <div><button class="btn" disabled={busy}>{t('save')}</button></div>
          </form>
          <div class="panel-body act">
            <span>{check('totp')?.ok ? t('setup.admin.totp_on') : t('setup.admin.totp_off')}</span>
            <button class="btn" onclick={() => open('/profile')}><ExternalLink size={16} aria-hidden="true" />{t('setup.open.profile')}</button>
          </div>
        </div>
      {:else if step.id === 'panel'}
        <div class="panel">
          {#if !check('domain')?.ok}
            <form class="panel-body form" onsubmit={makePanelSite}>
              <label class="field">
                <span>{t('setup.panel.domain')}</span>
                <input bind:value={panelDomain} placeholder="panel.example.com" required spellcheck="false" autocomplete="off" />
                <span class="muted small">{t('setup.panel.domain_hint')}</span>
              </label>
              <div><button class="btn primary" disabled={busy}>{t('setup.panel.create')}</button></div>
            </form>
          {:else}
            <div class="panel-body act">
              <span>{check('cert')?.ok ? t('setup.panel.ready', { d: check('domain').value }) : t('setup.panel.cert_hint', { d: check('domain').value })}</span>
              <button class="btn" onclick={openPanelSite}><ExternalLink size={16} aria-hidden="true" />{t('setup.open.site')}</button>
            </div>
          {/if}
        </div>
      {:else if step.id === 'notify'}
        <TelegramCard />
      {:else if step.id === 'updates'}
        <div class="panel">
          <div class="panel-body form">
            <label class="check">
              <input type="checkbox" checked={check('panel')?.ok} disabled={busy} onchange={(e) => autoUpdates('panel', e.target.checked)} />
              <span>{t('setup.upd.panel')}</span>
            </label>
            <label class="check">
              <input type="checkbox" checked={check('os')?.ok} disabled={busy} onchange={(e) => autoUpdates('os', e.target.checked)} />
              <span>{t('setup.upd.os')}</span>
            </label>
          </div>
        </div>
      {/if}
      {#if pageOf[step.id]}
        <div class="panel">
          <div class="panel-body act">
            <span class="muted">{t('setup.how.' + step.id, { v: check('a')?.value || '' })}</span>
            <button class="btn primary" onclick={() => open(pageOf[step.id])}><ExternalLink size={16} aria-hidden="true" />{t('setup.open.' + step.id)}</button>
          </div>
        </div>
      {/if}

      <div class="foot">
        <button class="btn ghost" onclick={() => go(steps[idx - 1].id)} disabled={idx === 0}><ArrowLeft size={16} aria-hidden="true" />{t('setup.back')}</button>
        <span class="grow"></span>
        {#if step.state === 'todo' && step.id !== 'tools'}
          <button class="btn ghost" onclick={() => skip(true)} disabled={busy}>{t('setup.skip')}</button>
        {:else if step.state === 'skipped'}
          <button class="btn ghost" onclick={() => skip(false)} disabled={busy}>{t('setup.unskip')}</button>
        {/if}
        {#if step.id === 'tools' && step.state === 'todo'}
          <button class="btn primary" onclick={seen}>{t('setup.got_it')}<ArrowRight size={16} aria-hidden="true" /></button>
        {:else}
          <button class="btn primary" onclick={next}>{idx === steps.length - 1 ? t('setup.finish') : t('setup.next')}<ArrowRight size={16} aria-hidden="true" /></button>
        {/if}
      </div>
    </section>
  </div>
  </div>
{/if}

<style>
  .tour {
    display: grid;
    grid-template-columns: 15rem minmax(0, 1fr);
    gap: 1rem;
    align-items: start;
  }

  .steps {
    position: sticky;
    top: 1rem;
    padding: 0.8rem;
  }
  .progress {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    margin-bottom: 0.6rem;
  }
  ol {
    position: relative;
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: 0.15rem;
  }
  .st {
    display: flex;
    align-items: center;
    gap: 0.6rem;
    width: 100%;
    padding: 0.45rem 0.5rem;
    border: 0;
    border-radius: 8px;
    background: none;
    color: inherit;
    font: inherit;
    text-align: left;
    cursor: pointer;
  }
  .st:hover {
    background: var(--hover, rgba(127, 127, 127, 0.08));
  }
  .st.on {
    font-weight: 600;
  }
  .mark {
    display: inline-grid;
    place-items: center;
    width: 1.4rem;
    height: 1.4rem;
    border-radius: 50%;
    border: 1.5px solid var(--line-strong);
    font-size: 0.75rem;
    flex: none;
  }
  .done .mark {
    background: var(--ok, #2e9d5b);
    border-color: var(--ok, #2e9d5b);
    color: #fff;
  }
  .skipped .mark {
    color: var(--muted);
  }
  .skipped {
    color: var(--muted);
  }
  .hide {
    margin-top: 0.8rem;
    border-top: 1px solid var(--line);
    padding-top: 0.6rem;
  }
  .hide button {
    display: inline-flex;
    align-items: center;
    gap: 0.35rem;
  }
  .body {
    display: grid;
    gap: 1rem;
    min-width: 0;
  }
  .checks {
    list-style: none;
    padding: 0;
    margin: 0.6rem 0 0;
    display: grid;
    gap: 0.35rem;
  }
  .checks li {
    display: flex;
    gap: 0.5rem;
    align-items: flex-start;
    color: var(--muted);
  }
  .checks li.ok {
    color: inherit;
  }
  .checks li.ok :global(svg) {
    color: var(--ok, #2e9d5b);
  }
  .checks li :global(svg) {
    flex: none;
    margin-top: 0.15rem;
  }
  .act {
    display: flex;
    gap: 1rem;
    align-items: center;
    justify-content: space-between;
    flex-wrap: wrap;
  }
  .foot {
    display: flex;
    gap: 0.5rem;
    align-items: center;
    flex-wrap: wrap;
  }
  .grow {
    flex: 1;
  }
  .tools {
    display: grid;
    gap: 0.8rem;
  }
  .tool {
    display: flex;
    gap: 1rem;
    align-items: center;
    justify-content: space-between;
  }
  .tool p {
    margin: 0.15rem 0 0;
  }
  .link {
    all: unset;
    cursor: pointer;
    color: var(--brand);
    font-weight: 500;
  }
  .link:focus-visible {
    outline: 2px solid var(--brand);
    outline-offset: 2px;
  }
  .body :global(.spin) {
    animation: setup-spin 1s linear infinite;
  }
  @keyframes setup-spin {
    to {
      transform: rotate(360deg);
    }
  }
  .st.on {
    background: color-mix(in srgb, var(--brand) 12%, transparent);
  }
  @media (max-width: 760px) {
    .tour {
      grid-template-columns: minmax(0, 1fr);
      gap: 0.7rem;
    }
    /* A strip of numbered steps: the step's name is in the heading below. */
    .steps {
      position: static;
      padding: 0.6rem 0.7rem;
      min-width: 0;
    }
    .progress {
      margin-bottom: 0.4rem;
    }
    ol {
      display: flex;
      min-width: 0;
      gap: 0.25rem;
      overflow-x: auto;
      scrollbar-width: none;
      padding: 0.1rem;
    }
    .st {
      width: auto;
      padding: 0.25rem;
    }
    .st .label {
      display: none;
    }
    .st.on .mark {
      border-color: var(--brand);
      box-shadow: 0 0 0 2px color-mix(in srgb, var(--brand) 35%, transparent);
    }
    .mark {
      width: 1.9rem;
      height: 1.9rem;
      font-size: 0.85rem;
    }
    .hide {
      margin-top: 0.4rem;
      padding-top: 0.4rem;
    }
  }
</style>
