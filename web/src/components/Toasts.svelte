<script>
  import { toasts } from '../lib/toast.svelte.js';
  import { CircleCheck, CircleAlert } from '@lucide/svelte';
</script>

<div class="toasts" role="status" aria-live="polite">
  {#each toasts as item (item.id)}
    <div class="toast {item.kind}">
      {#if item.kind === 'error' || item.kind === 'warn'}
        <CircleAlert size={18} aria-hidden="true" />
      {:else}
        <CircleCheck size={18} aria-hidden="true" />
      {/if}
      <span>{item.text}</span>
    </div>
  {/each}
</div>

<style>
  .toasts {
    position: fixed;
    right: max(1rem, calc((100vw - var(--shell)) / 2 + 1rem));
    bottom: 1rem;
    z-index: 100;
    display: grid;
    gap: 0.5rem;
    width: min(380px, calc(100vw - 2rem));
  }
  @media (max-width: 960px) {
    .toasts {
      bottom: calc(var(--bottom-nav) + env(safe-area-inset-bottom) + 0.75rem);
      right: 50%;
      transform: translateX(50%);
    }
  }
  .toast {
    display: flex;
    gap: 0.6rem;
    align-items: flex-start;
    padding: 0.75rem 0.9rem;
    border-radius: var(--r-md);
    background: var(--ink);
    color: var(--bg);
    box-shadow: var(--shadow-pop);
    font-size: 0.875rem;
    animation: rise 0.18s ease-out;
  }
  .toast :global(svg) {
    flex: none;
    margin-top: 1px;
    color: var(--good);
  }
  .toast.error :global(svg) {
    color: var(--crit);
  }
  .toast.warn :global(svg) {
    color: var(--warn);
  }
  @keyframes rise {
    from {
      transform: translateY(6px);
      opacity: 0;
    }
  }
</style>
