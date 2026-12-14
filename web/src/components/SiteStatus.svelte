<script>
  import { t, whyDown } from '../lib/i18n.svelte.js';
  let { site } = $props();
  // A working site the monitor cannot open shows as down.
  const down = $derived(site.status === 'active' && site.enabled && site.health && !site.health.up);
  const state = $derived(down ? 'down' : site.status === 'active' && !site.enabled ? 'disabled' : site.status);
  const tip = $derived(
    site.health && site.status === 'active' && site.enabled
      ? site.health.up
        ? t('mon.up', { ms: site.health.ms, code: site.health.code })
        : t('mon.down_since', { why: whyDown(site.health.error), at: new Date(site.health.down_since * 1000).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) })
      : undefined
  );
</script>

<span class="status {state}" title={tip}>
  <span class="dot" aria-hidden="true"></span>
  {down ? t('mon.down') : t('site.status.' + state)}
  {#if site.health && !down && state === 'active' && site.health.ms > 3000}<span class="slow">· {t('mon.slow', { s: (site.health.ms / 1000).toFixed(1) })}</span>{/if}
</span>
{#if down}<span class="why small">{whyDown(site.health.error)}</span>{/if}
{#if site.health?.dns === 'cloudflare' && site.status === 'active' && site.enabled}
  <span class="dns via small" title={t('mon.dns_cf_hint')}>{t('mon.dns_cf')}</span>
{:else if site.health?.dns && site.status === 'active' && site.enabled}
  <span class="dns small" title={t('mon.dns_hint')}>{site.health.dns === 'none' ? t('mon.dns_none') : t('mon.dns_elsewhere', { ips: site.health.dns_ips.join(', ') })}</span>
{/if}

<style>
  .status {
    display: inline-flex;
    align-items: center;
    gap: 0.45rem;
    font-weight: 500;
    white-space: nowrap;
  }
  .dot {
    width: 8px;
    height: 8px;
    border-radius: 50%;
    background: var(--ink-3);
  }
  .active {
    color: var(--good-text);
  }
  .active .dot {
    background: var(--good);
  }
  .error,
  .down {
    color: var(--crit-text);
  }
  .error .dot,
  .down .dot {
    background: var(--crit);
  }
  .down .dot {
    animation: pulse 1.2s ease-in-out infinite;
  }
  .slow {
    color: var(--warn-text);
    font-weight: 400;
  }
  .why {
    display: block;
    color: var(--crit-text);
  }
  .dns {
    display: block;
    color: var(--warn-text);
    overflow-wrap: anywhere;
  }
  .via {
    color: var(--ink-3);
  }
  .pending .dot,
  .deleting .dot {
    background: var(--warn);
    animation: pulse 1.2s ease-in-out infinite;
  }
  @keyframes pulse {
    50% {
      opacity: 0.3;
    }
  }
</style>
