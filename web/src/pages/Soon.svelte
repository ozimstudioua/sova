<script>
  import { t } from '../lib/i18n.svelte.js';
  let { item } = $props();
</script>

<div class="page">
  <section class="panel soon">
    <item.icon size={40} strokeWidth={1.5} aria-hidden="true" />
    <div>
      <p class="stage">{t('soon.stage', { n: item.stage })}</p>
      <h2>{t('nav.' + item.key)}</h2>
      <p class="desc">{t('soon.' + item.key)}</p>
    </div>
  </section>
</div>

<style>
  .soon {
    display: grid;
    grid-template-columns: auto minmax(0, 1fr);
    gap: 1.25rem;
    padding: 1.5rem;
    max-width: 680px;
    color: var(--brand);
  }
  .stage {
    font-size: 0.8125rem;
    color: var(--ink-3);
  }
  h2 {
    font-family: var(--font-display);
    font-weight: 500;
    font-size: 1.25rem;
    color: var(--ink);
    margin: 0.2rem 0 0.5rem;
  }
  .desc {
    color: var(--ink-2);
    max-width: 60ch;
  }
</style>
