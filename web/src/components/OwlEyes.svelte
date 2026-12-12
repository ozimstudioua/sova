<script>
  // The owl's eyes are the server's health light: open amber when all is
  // well, narrowed for warnings, red for problems, shut while unknown.
  import { system, healthLevel, issueHref } from '../lib/health.svelte.js';
  import { t } from '../lib/i18n.svelte.js';
  import { link } from '../lib/router.svelte.js';
  import { session } from '../lib/session.svelte.js';

  let open = $state(false);
  let root;

  const level = $derived(healthLevel(system.data, system.error));
  const issues = $derived(
    system.error && session.user?.role === 'admin'
      ? [{ level: 'critical', code: 'agent_down' }]
      : system.data?.issues || []
  );
  const label = $derived(
    level === 'ok'
      ? t('health.ok')
      : level === 'unknown'
        ? t('health.loading')
        : t(level === 'critical' ? 'health.critical' : 'health.warning', { n: issues.length })
  );


  function onWindowClick(e) {
    if (open && root && !root.contains(e.target)) open = false;
  }
  function onKey(e) {
    if (e.key === 'Escape') open = false;
  }
</script>

<svelte:window onclick={onWindowClick} onkeydown={onKey} />

<div class="wrap" bind:this={root}>
  <button
    class="eyes {level}"
    aria-label={label}
    title={label}
    aria-expanded={open}
    aria-haspopup="dialog"
    onclick={() => (open = !open)}
  >
    <svg viewBox="0 0 44 22" width="44" height="22" aria-hidden="true">
      {#each [11, 33] as cx}
        <g class="eye">
          <circle class="ring" {cx} cy="11" r="9.5" />
          <circle class="iris" {cx} cy="11" r="7" />
          <circle class="pupil" {cx} cy="11" r="3" />
          <rect class="lid" x={cx - 10} y="0" width="20" height="11" />
        </g>
      {/each}
    </svg>
    {#if issues.length}
      <span class="count num">{issues.length}</span>
    {/if}
  </button>

  {#if open}
    <div class="pop" role="dialog" aria-label={t('health.title')}>
      <h3>{t('health.title')}</h3>
      {#if issues.length === 0}
        <p class="muted small">{t('health.all_good')}</p>
      {:else}
        <ul>
          {#each issues as i}
            <li class={i.level}>
              <span class="dot" aria-hidden="true"></span>
              <a href={issueHref(i)} use:link onclick={() => (open = false)}>
                {t('issue.' + i.code, { target: i.target || '', value: i.value || '' })}
              </a>
            </li>
          {/each}
        </ul>
      {/if}
    </div>
  {/if}
</div>

<style>
  .wrap {
    position: relative;
  }
  .eyes {
    position: relative;
    display: inline-flex;
    align-items: center;
    padding: 6px 8px;
    border: 1px solid var(--line);
    border-radius: 999px;
    background: var(--surface);
    cursor: pointer;
  }
  .eyes:hover {
    border-color: var(--line-strong);
  }
  .ring {
    fill: #1b2333;
  }
  .iris {
    fill: var(--amber);
    transition: fill 0.3s;
  }
  .pupil {
    fill: #1b2333;
  }
  .lid {
    fill: #1b2333;
    transform-box: fill-box;
    transform-origin: top;
    transform: scaleY(0);
    transition: transform 0.25s ease;
  }
  :global([data-theme='dark']) .ring,
  :global([data-theme='dark']) .lid {
    fill: #05070d;
  }

  /* healthy: an occasional slow blink, the only ambient motion in the UI */
  .ok .lid {
    animation: blink 9s infinite;
  }
  .warning .lid {
    transform: scaleY(0.55);
  }
  .critical .iris {
    fill: var(--crit);
  }
  .critical .pupil {
    r: 2;
  }
  .unknown .lid {
    transform: scaleY(1.05);
  }

  @keyframes blink {
    0%,
    95.5%,
    100% {
      transform: scaleY(0);
    }
    97% {
      transform: scaleY(1.05);
    }
  }

  .count {
    position: absolute;
    top: -6px;
    right: -6px;
    min-width: 18px;
    height: 18px;
    padding: 0 5px;
    border-radius: 9px;
    background: var(--crit);
    color: #fff;
    font-size: 11px;
    font-weight: 600;
    line-height: 18px;
  }
  .warning .count {
    background: var(--warn);
    color: #1b2333;
  }

  .pop {
    position: absolute;
    right: 0;
    top: calc(100% + 8px);
    z-index: 50;
    width: min(340px, calc(100vw - 24px));
    padding: 0.9rem 1rem;
    background: var(--surface);
    border: 1px solid var(--line);
    border-radius: var(--r-lg);
    box-shadow: var(--shadow-pop);
  }
  .pop h3 {
    margin-bottom: 0.5rem;
  }
  ul {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: 0.5rem;
  }
  li {
    display: flex;
    gap: 0.6rem;
    align-items: baseline;
    font-size: 0.875rem;
  }
  li a {
    color: var(--ink);
  }
  .dot {
    flex: none;
    width: 8px;
    height: 8px;
    border-radius: 50%;
    background: var(--warn);
    transform: translateY(-1px);
  }
  li.critical .dot {
    background: var(--crit);
  }
</style>
