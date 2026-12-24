<script>
  import { t } from '../lib/i18n.svelte.js';
  let { ticket } = $props();
  const state = $derived(ticket.status === 'closed' ? 'closed' : !ticket.number ? 'sending' : ticket.last_side === 'support' ? 'answered' : ticket.status);
</script>

<span class="st {state}">{t('sup.st.' + state)}</span>

<style>
  .st {
    display: inline-block;
    padding: 0.1rem 0.6rem;
    border-radius: 999px;
    border: 1px solid var(--line);
    background: var(--surface-2);
    color: var(--ink-2);
    font-size: 0.8125rem;
    font-weight: 500;
    white-space: nowrap;
  }
  .answered {
    border-color: transparent;
    background: color-mix(in srgb, var(--good) 14%, transparent);
    color: var(--good-text);
  }
  .active {
    border-color: transparent;
    background: var(--brand-soft);
    color: var(--brand);
  }
  .new,
  .sending {
    border-color: transparent;
    background: var(--warn-soft);
    color: var(--warn-text);
  }
</style>
