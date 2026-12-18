<script>
  import { t } from '../lib/i18n.svelte.js';
  import { planModules } from '../lib/planModules.js';

  // One plan with its price and what it gives; the action goes in children.
  let { plan, currency = '', current = false, children } = $props();

  const money = (v) => ((v || 0) / 100).toLocaleString('uk-UA', { maximumFractionDigits: 2 });
  const gb = (mb) => (mb >= 1024 ? (mb / 1024).toLocaleString('uk-UA', { maximumFractionDigits: 1 }) + ' ГБ' : mb + ' МБ');
  const lim = (n) => (n > 0 ? n : '∞');
  const rows = $derived(
    [
      ['sites', lim(plan.sites)],
      ['disk', plan.disk_mb > 0 ? gb(plan.disk_mb) : '∞'],
      ...(plan.traffic_gb ? [['traffic', gb(plan.traffic_gb * 1024)]] : []),
      ['databases', lim(plan.databases)],
      ['mailboxes', lim(plan.mailboxes)],
      ['ftp', lim(plan.ftp)],
      ['cron', lim(plan.cron)],
      ...(plan.ssh === 'shell' ? [['ssh', '✓']] : []),
      ...(plan.docker_apps ? [['docker_apps', plan.docker_apps]] : []),
    ]
  );
</script>

<article class="plan" class:current>
  <h3>{plan.name}</h3>
  <p class="price"><strong>{money(plan.price)}</strong> {currency} <span class="muted small">/ {t('bill.month')}</span></p>
  {#if plan.description}<p class="desc">{plan.description}</p>{/if}
  <ul>
    {#each rows as [k, v]}
      <li><span class="muted">{t('limit.' + k)}</span><span>{v}</span></li>
    {/each}
  </ul>
  {#if planModules(plan).length}<p class="mods">{planModules(plan).join(' · ')}</p>{/if}
  {#if children}<div class="act">{@render children()}</div>{/if}
</article>

<style>
  .plan {
    display: grid;
    gap: 0.5rem;
    align-content: start;
    padding: 1rem;
    border: 1px solid var(--line);
    border-radius: var(--r-lg, 12px);
    background: var(--surface);
  }
  .plan.current {
    border-color: var(--brand);
    box-shadow: inset 0 0 0 1px var(--brand);
  }
  .mods {
    margin: 0;
    font-size: 0.875rem;
  }
  h3 {
    margin: 0;
    font-size: 1.05rem;
  }
  .price {
    margin: 0;
  }
  .price strong {
    font-family: var(--font-display);
    font-size: 1.6rem;
    font-weight: 500;
  }
  .desc {
    margin: 0;
    color: var(--ink-2);
    font-size: 0.9rem;
    white-space: pre-line;
  }
  ul {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: 0.25rem;
    font-size: 0.9rem;
  }
  li {
    display: flex;
    justify-content: space-between;
    gap: 0.5rem;
  }
  .act {
    margin-top: 0.3rem;
  }
</style>
