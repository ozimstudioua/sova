<script>
  import { Globe, ArrowRight } from '@lucide/svelte';
  import { cached } from '../../lib/cache.js';
  import { t, errorText } from '../../lib/i18n.svelte.js';
  import { link } from '../../lib/router.svelte.js';
  import SiteStatus from '../SiteStatus.svelte';

  let sites = $state(null);
  let error = $state(null);
  cached('/sites').then((x) => (sites = x)).catch((e) => (error = e));

  const live = $derived((sites || []).filter((s) => s.status === 'active' && s.enabled));
  const down = $derived(live.filter((s) => s.health && !s.health.up));
  const bad = $derived((sites || []).filter((s) => s.status === 'error' || (s.status === 'active' && s.enabled && s.health && !s.health.up)));
</script>

<section class="panel">
  <div class="panel-head"><h2><Globe size={18} aria-hidden="true" /> {t('w.sites')}</h2></div>
  <div class="panel-body body">
    {#if error}
      <p class="muted">{errorText(error)}</p>
    {:else if !sites}
      <p class="muted">{t('loading')}</p>
    {:else}
      <p class="big num">{live.length - down.length}<span class="muted">/{live.length}</span></p>
      <p class="muted small">{t('w.sites_up')}</p>
      {#if bad.length}
        <ul class="list">
          {#each bad.slice(0, 6) as s}
            <li><a href="/sites/{s.id}" use:link>{s.domain}</a> <SiteStatus site={s} /></li>
          {/each}
        </ul>
      {/if}
    {/if}
    <a class="btn sm" href="/sites" use:link>{t('w.open')} <ArrowRight size={15} aria-hidden="true" /></a>
  </div>
</section>
