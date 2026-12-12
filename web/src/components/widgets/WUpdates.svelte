<script>
  import { PackageCheck, ArrowRight } from '@lucide/svelte';
  import { cached } from '../../lib/cache.js';
  import { t, errorText } from '../../lib/i18n.svelte.js';
  import { link } from '../../lib/router.svelte.js';
  import { relative } from '../../lib/format.js';

  let data = $state(null);
  let error = $state(null);
  cached('/system/updates').then((x) => (data = x.updates || { packages: [] })).catch((e) => (error = e));
  const sec = $derived(data?.security || 0);
</script>

<section class="panel">
  <div class="panel-head"><h2><PackageCheck size={18} aria-hidden="true" /> {t('w.updates')}</h2></div>
  <div class="panel-body body">
    {#if error}
      <p class="muted">{errorText(error)}</p>
    {:else if !data}
      <p class="muted">{t('loading')}</p>
    {:else}
      {#if sec}<p class="crit">{t('w.updates_security', { n: sec })}</p>{/if}
      <p>{(data.packages || []).length ? t('w.updates_n', { n: (data.packages || []).length }) : t('w.updates_none')}</p>
      {#if data.reboot_required}<p class="warn">{t('w.reboot')}</p>{/if}
      <p class="muted small">{t('w.updates_checked', { v: relative(data.checked_at) })}</p>
    {/if}
    <a class="btn sm" href="/update" use:link>{t('w.open')} <ArrowRight size={15} aria-hidden="true" /></a>
  </div>
</section>
