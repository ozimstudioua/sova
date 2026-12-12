<script>
  import { ShieldCheck, ArrowRight } from '@lucide/svelte';
  import { cached } from '../../lib/cache.js';
  import { t, errorText } from '../../lib/i18n.svelte.js';
  import { link } from '../../lib/router.svelte.js';

  let list = $state(null);
  let error = $state(null);
  cached('/certificates').then((x) => (list = x)).catch((e) => (error = e));

  const now = Date.now() / 1000;
  const soon = $derived(
    (list || [])
      .filter((x) => x.certificate && x.certificate.not_after > 0 && x.certificate.not_after - now < 21 * 86400)
      .sort((a, b) => a.certificate.not_after - b.certificate.not_after),
  );
  const missing = $derived((list || []).filter((x) => !x.certificate || !x.certificate.not_after).length);
  const days = (ts) => Math.floor((ts - now) / 86400);
</script>

<section class="panel">
  <div class="panel-head"><h2><ShieldCheck size={18} aria-hidden="true" /> {t('w.ssl')}</h2></div>
  <div class="panel-body body">
    {#if error}
      <p class="muted">{errorText(error)}</p>
    {:else if !list}
      <p class="muted">{t('loading')}</p>
    {:else}
      {#if soon.length}
        <ul class="list">
          {#each soon.slice(0, 6) as x}
            <li class:crit={days(x.certificate.not_after) < 7}>
              <a href="/sites/{x.site_id}?tab=ssl" use:link>{x.domain}</a>
              <span class="small">{days(x.certificate.not_after) < 0 ? t('w.ssl_expired') : t('w.ssl_days', { n: days(x.certificate.not_after) })}</span>
            </li>
          {/each}
        </ul>
      {:else}
        <p>{t('w.ssl_ok')}</p>
      {/if}
      {#if missing}<p class="muted small">{t('w.ssl_missing', { n: missing })}</p>{/if}
    {/if}
    <a class="btn sm" href="/ssl" use:link>{t('w.open')} <ArrowRight size={15} aria-hidden="true" /></a>
  </div>
</section>
