<script>
  // A small window on every page while the panel works: what runs, what waits,
  // how it ended. Nothing to do: it is not there.
  import { ChevronDown, CircleAlert, CircleCheck, Clock, LoaderCircle, X } from '@lucide/svelte';
  import { api } from '../lib/api.js';
  import { activity, onAct, taskHref } from '../lib/activity.svelte.js';
  import { session } from '../lib/session.svelte.js';
  import { link } from '../lib/router.svelte.js';
  import { t } from '../lib/i18n.svelte.js';

  const idle = 10000;
  const busy = 2000;
  let open = $state(false);
  let now = $state(Date.now());
  let hidden = $state([]); // ids of finished tasks closed by the user

  const shown = $derived.by(() => {
    const own = activity.requests.filter((r) => now - r.at > 1500).map((r) => ({ key: 'r' + r.id, status: 'running', title: r.label || t('now.request'), since: r.at }));
    const tasks = activity.items
      .filter((i) => !hidden.includes(i.id))
      .map((i) => ({
        key: i.id ? 't' + i.id : i.kind + i.site_id,
        id: i.id,
        status: i.status,
        title: t('task.kind.' + i.kind),
        target: i.kind.startsWith('addon.') ? t('addon.' + i.target) : i.target,
        error: i.error,
        href: i.kind === 'webp' && !(session.modules || []).some((m) => m.name === 'speed') ? '' : taskHref(i),
        since: (i.started_at || i.created_at) * 1000 - activity.ahead,
      }));
    return [...own, ...tasks];
  });
  const running = $derived(shown.filter((i) => i.status === 'running'));
  const waiting = $derived(shown.filter((i) => i.status === 'queued'));
  const failed = $derived(shown.filter((i) => i.status === 'failed'));
  const first = $derived(running[0] || waiting[0] || failed[0] || shown[0]);
  const icons = { running: LoaderCircle, queued: Clock, failed: CircleAlert, done: CircleCheck };

  function time(since) {
    const s = Math.max(0, Math.floor((now - since) / 1000));
    const two = (n) => String(n).padStart(2, '0');
    const h = Math.floor(s / 3600);
    return (h ? h + ':' + two(Math.floor(s / 60) % 60) : Math.floor(s / 60)) + ':' + two(s % 60);
  }

  $effect(() => {
    let timer;
    let gone = false;
    let asking = false;
    let again = false; // something was done while the answer was on its way
    async function ask() {
      clearTimeout(timer);
      if (asking) {
        again = true;
        return;
      }
      asking = true;
      if (!document.hidden) {
        try {
          const d = await api.get('/now');
          if (gone) return;
          activity.ahead = d.now * 1000 - Date.now();
          activity.items = d.items || [];
        } catch {
          // The panel may be restarting: the next time tells.
        }
      }
      asking = false;
      if (again) {
        again = false;
        return ask();
      }
      if (!gone) timer = setTimeout(ask, activity.items.length || activity.requests.length ? busy : idle);
    }
    const back = () => !document.hidden && ask();
    const off = onAct(ask);
    document.addEventListener('visibilitychange', back);
    ask();
    return () => {
      gone = true;
      clearTimeout(timer);
      off();
      document.removeEventListener('visibilitychange', back);
      activity.items = [];
    };
  });
  // The clock ticks only while there is something to show.
  const ticking = $derived(activity.items.length + activity.requests.length > 0);
  $effect(() => {
    if (!ticking) return;
    now = Date.now();
    const clock = setInterval(() => (now = Date.now()), 500);
    return () => clearInterval(clock);
  });
  $effect(() => {
    if (!shown.length) open = false;
  });
</script>

{#snippet mark(status)}
  {@const Icon = icons[status]}
  <span class="mark {status}"><Icon size={17} class={status === 'running' ? 'spin' : ''} aria-hidden="true" /></span>
{/snippet}

{#if first}
  <section class="now" aria-label={t('now.title')}>
    {#if open}
      <ul>
        {#each shown as i (i.key)}
          <li>
            {@render mark(i.status)}
            <span class="what">
              {#if i.href}<a href={i.href} use:link onclick={() => (open = false)}>{i.title}</a>{:else}<span>{i.title}</span>{/if}
              {#if i.target}<span class="muted small cut">{i.target}</span>{/if}
              {#if i.error}<span class="err small">{i.error}</span>{/if}
            </span>
            {#if i.status === 'running'}
              <span class="muted small time">{time(i.since)}</span>
            {:else}
              <span class="muted small">{t('task.status.' + i.status)}</span>
            {/if}
            {#if i.status === 'failed'}
              <button class="btn ghost icon sm" onclick={() => (hidden = [...hidden, i.id])} aria-label={t('close')}><X size={15} aria-hidden="true" /></button>
            {/if}
          </li>
        {/each}
      </ul>
    {/if}
    <button class="line" onclick={() => (open = !open)} aria-expanded={open}>
      {@render mark(first.status)}
      <span class="cut" role="status">{first.title}{first.target ? ': ' + first.target : ''}{first.status === 'failed' || first.status === 'done' || first.status === 'queued' ? ' · ' + t('task.status.' + first.status) : ''}</span>
      {#if first.status === 'running'}<span class="muted small time">{time(first.since)}</span>{/if}
      {#if shown.length > 1}<span class="more">+{shown.length - 1}</span>{/if}
      <ChevronDown size={16} class={open ? '' : 'up'} aria-hidden="true" />
    </button>
  </section>
{/if}

<style>
  .now {
    position: fixed;
    left: calc(max(0px, (100vw - var(--shell)) / 2) + var(--sidebar) + 1rem);
    bottom: 1.25rem;
    z-index: 18;
    width: max-content;
    max-width: min(400px, calc(100vw - var(--sidebar) - 6rem));
    border: 1px solid var(--line);
    border-radius: var(--r-md);
    background: var(--surface);
    color: var(--ink);
    box-shadow: 0 6px 20px rgb(0 0 0 / 0.18);
    overflow: hidden;
    font-size: 0.875rem;
  }
  .line {
    display: flex;
    align-items: center;
    gap: 0.55rem;
    width: 100%;
    min-height: 44px;
    padding: 0.4rem 0.85rem;
    border: 0;
    background: none;
    color: inherit;
    font: inherit;
    text-align: left;
    cursor: pointer;
  }
  .line:hover {
    background: var(--brand-soft);
  }
  .line:focus-visible {
    outline: 2px solid var(--brand);
    outline-offset: -2px;
  }
  .line :global(.up) {
    transform: rotate(180deg);
  }
  .line :global(svg) {
    flex: none;
  }
  .cut {
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .time {
    font-variant-numeric: tabular-nums;
  }
  .more {
    padding: 0 0.45rem;
    border-radius: 99px;
    background: var(--brand-soft);
    color: var(--brand);
    font-size: 0.78rem;
    font-weight: 600;
  }
  .mark {
    display: inline-flex;
    flex: none;
    color: var(--ink-3);
  }
  .mark.running {
    color: var(--brand);
  }
  .mark :global(.spin) {
    animation: spin 1s linear infinite;
  }
  @keyframes spin {
    to {
      transform: rotate(360deg);
    }
  }
  @media (prefers-reduced-motion: reduce) {
    .mark :global(.spin) {
      animation-duration: 4s;
    }
  }
  .mark.done {
    color: var(--good);
  }
  .mark.failed {
    color: var(--crit);
  }
  ul {
    list-style: none;
    margin: 0;
    padding: 0.35rem 0;
    max-height: min(50vh, 360px);
    overflow-y: auto;
    border-bottom: 1px solid var(--line);
  }
  li {
    display: flex;
    align-items: flex-start;
    gap: 0.55rem;
    padding: 0.45rem 0.85rem;
  }
  .what {
    flex: 1;
    min-width: 0;
    display: grid;
  }
  .err {
    color: var(--crit);
    overflow-wrap: anywhere;
    display: -webkit-box;
    -webkit-line-clamp: 4;
    line-clamp: 4;
    -webkit-box-orient: vertical;
    overflow: hidden;
  }
  /* above the phone's bottom bar, left of the round buttons */
  @media (max-width: 960px) {
    .now {
      left: 1rem;
      bottom: calc(var(--bottom-nav) + 0.9rem + env(safe-area-inset-bottom));
      max-width: calc(100vw - 2rem - 44px - 0.6rem);
    }
  }
</style>
