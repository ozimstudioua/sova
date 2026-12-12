<script>
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { dateTime } from '../lib/format.js';

  let entries = $state([]);
  let error = $state(null);
  let failedOnly = $state(false);
  let done = $state(false);
  let loading = $state(false);

  async function load(reset) {
    loading = true;
    try {
      const before = reset || !entries.length ? '' : `&before=${entries[entries.length - 1].id}`;
      const page = await api.get(`/audit?limit=50${failedOnly ? '&failed=1' : ''}${before}`);
      entries = reset ? page : [...entries, ...page];
      done = page.length < 50;
      error = null;
    } catch (e) {
      error = e;
    } finally {
      loading = false;
    }
  }

  $effect(() => {
    failedOnly;
    load(true);
  });

  function actionLabel(a) {
    const k = 'act.' + a;
    const v = t(k);
    return v === k ? a : v;
  }

  // Group by calendar day so a long log is easy to scan.
  const days = $derived.by(() => {
    const out = [];
    for (const e of entries) {
      const day = new Date(e.ts * 1000).toLocaleDateString(undefined, { weekday: 'long', day: 'numeric', month: 'long' });
      if (!out.length || out[out.length - 1].day !== day) out.push({ day, items: [] });
      out[out.length - 1].items.push(e);
    }
    return out;
  });
</script>

<div class="page">
  <div class="page-head">
    <p>{t('activity.intro')}</p>
    <label class="check">
      <input type="checkbox" bind:checked={failedOnly} />
      {t('activity.failed_only')}
    </label>
  </div>

  {#if error}<div class="callout crit" role="alert">{errorText(error)}</div>{/if}

  {#if !entries.length && !loading && !error}
    <div class="panel panel-body muted">{t('activity.empty')}</div>
  {/if}

  {#each days as d}
    <section class="panel">
      <div class="panel-head"><h2 class="day">{d.day}</h2></div>
      <ol class="log">
        {#each d.items as e (e.id)}
          <li class:fail={!e.ok}>
            <time class="muted small num">{new Date(e.ts * 1000).toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' })}</time>
            <div class="what">
              <div>
                <strong>{actionLabel(e.action)}</strong>
                {#if e.target}<span class="target">{e.target}</span>{/if}
                {#if !e.ok}<span class="failed">{t('activity.failed')}</span>{/if}
              </div>
              <div class="muted small">
                {e.login || '—'}{e.ip ? `, ${e.ip}` : ''}{e.details ? `, ${e.details}` : ''}
              </div>
            </div>
          </li>
        {/each}
      </ol>
    </section>
  {/each}

  {#if entries.length && !done}
    <button class="btn more" onclick={() => load(false)} disabled={loading}>{t('activity.more')}</button>
  {/if}
</div>

<style>
  .check {
    display: inline-flex;
    align-items: center;
    gap: 0.5rem;
    font-weight: 500;
    cursor: pointer;
  }
  .check input {
    width: 18px;
    min-height: 18px;
    height: 18px;
    accent-color: var(--brand);
  }
  .day {
    font-size: 0.875rem;
    color: var(--ink-2);
    text-transform: none;
  }
  .day::first-letter {
    text-transform: uppercase;
  }
  .log {
    list-style: none;
    margin: 0;
    padding: 0;
  }
  .log li {
    display: grid;
    grid-template-columns: 3.5rem minmax(0, 1fr);
    gap: 0.75rem;
    padding: 0.65rem 1.1rem;
    border-left: 3px solid transparent;
  }
  .log li + li {
    border-top: 1px solid var(--line);
  }
  .log li.fail {
    border-left-color: var(--crit);
  }
  time {
    padding-top: 0.1rem;
  }
  .what {
    min-width: 0;
    overflow-wrap: anywhere;
  }
  .target {
    margin-left: 0.4rem;
    font-weight: 500;
    color: var(--ink-2);
  }
  .failed {
    margin-left: 0.4rem;
    color: var(--crit-text);
    font-size: 0.8125rem;
    font-weight: 500;
  }
  .more {
    justify-self: start;
  }
</style>
