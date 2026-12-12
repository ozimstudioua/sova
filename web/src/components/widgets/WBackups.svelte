<script>
  import { Archive, ArrowRight } from '@lucide/svelte';
  import { cached } from '../../lib/cache.js';
  import { t, errorText } from '../../lib/i18n.svelte.js';
  import { link } from '../../lib/router.svelte.js';
  import { bytes, dateTime } from '../../lib/format.js';

  let data = $state(null);
  let error = $state(null);
  cached('/backups').then((x) => (data = x)).catch((e) => (error = e));

  const total = $derived((data?.backups || []).filter((b) => b.status !== 'failed').reduce((n, b) => n + (b.size || 0), 0));
</script>

<section class="panel">
  <div class="panel-head"><h2><Archive size={18} aria-hidden="true" /> {t('w.backups')}</h2></div>
  <div class="panel-body body">
    {#if error}
      <p class="muted">{errorText(error)}</p>
    {:else if !data}
      <p class="muted">{t('loading')}</p>
    {:else if !data.backups?.length}
      <p class="muted">{t('w.backups_none')}</p>
    {:else}
      <p class="muted small">{t('w.backups_total', { n: data.backups.length, v: bytes(total) })}</p>
      <ul class="list rows">
        {#each data.backups.slice(0, 8) as b}
          <li>
            <div class="grow">
              <strong>{b.plan_name || t('w.manual')}</strong>
              <div class="muted small">{dateTime(b.created_at)} · {b.storage}{b.size ? ` · ${bytes(b.size)}` : ''}</div>
            </div>
            <span class="small" class:crit={b.status === 'failed'} class:warn={b.status === 'partial'}>{t('bk.status.' + b.status)}</span>
          </li>
        {/each}
      </ul>
    {/if}
    <a class="btn sm" href="/backups" use:link>{t('w.open')} <ArrowRight size={15} aria-hidden="true" /></a>
  </div>
</section>
