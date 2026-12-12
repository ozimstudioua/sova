<script>
  import { History, ArrowRight } from '@lucide/svelte';
  import { cached } from '../../lib/cache.js';
  import { t, errorText } from '../../lib/i18n.svelte.js';
  import { link } from '../../lib/router.svelte.js';
  import { relative } from '../../lib/format.js';

  let list = $state(null);
  let error = $state(null);
  function label(a) {
    const k = 'act.' + a;
    const v = t(k);
    return v === k ? a : v;
  }
  cached('/audit?limit=8').then((x) => (list = x)).catch((e) => (error = e));
</script>

<section class="panel">
  <div class="panel-head"><h2><History size={18} aria-hidden="true" /> {t('w.activity')}</h2></div>
  <div class="panel-body body">
    {#if error}
      <p class="muted">{errorText(error)}</p>
    {:else if !list}
      <p class="muted">{t('loading')}</p>
    {:else}
      <ul class="list rows">
        {#each list as e}
          <li>
            <div class="grow">
              <strong class:crit={!e.ok}>{label(e.action)}</strong> <span class="small">{e.target}</span>
              <div class="muted small">{e.login} · {relative(e.ts)}</div>
            </div>
          </li>
        {/each}
      </ul>
    {/if}
    <a class="btn sm" href="/activity" use:link>{t('w.open')} <ArrowRight size={15} aria-hidden="true" /></a>
  </div>
</section>
