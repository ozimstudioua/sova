<script>
  import { ArrowUp } from '@lucide/svelte';
  import { t } from '../lib/i18n.svelte.js';

  // Back to the top of a long page; shows once it is scrolled down a screen.
  let y = $state(0);
  let h = $state(0);
  const shown = $derived(h > 0 && y > h * 0.8);

  function up() {
    const calm = matchMedia('(prefers-reduced-motion: reduce)').matches;
    scrollTo({ top: 0, behavior: calm ? 'auto' : 'smooth' });
  }
</script>

<svelte:window bind:scrollY={y} bind:innerHeight={h} />

{#if shown}
  <button class="to-top" onclick={up} aria-label={t('to_top')} title={t('to_top')}><ArrowUp size={20} aria-hidden="true" /></button>
{/if}

<style>
  .to-top {
    position: fixed;
    right: max(1rem, calc((100vw - var(--shell, 100vw)) / 2 + 1rem));
    bottom: 1.25rem;
    z-index: 15;
    display: grid;
    place-items: center;
    width: 44px;
    height: 44px;
    border-radius: 50%;
    border: 1px solid var(--line);
    background: var(--surface);
    color: var(--ink);
    box-shadow: 0 6px 20px rgb(0 0 0 / 0.18);
    cursor: pointer;
  }
  .to-top:hover {
    background: var(--brand-soft);
    color: var(--brand);
  }
  .to-top:focus-visible {
    outline: 2px solid var(--brand);
    outline-offset: 2px;
  }
  /* above the phone's bottom bar, where there is one */
  @media (max-width: 960px) {
    :global(.shell) .to-top {
      bottom: calc(var(--bottom-nav) + 0.9rem + env(safe-area-inset-bottom));
    }
  }
</style>
