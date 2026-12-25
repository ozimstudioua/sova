<script>
  import { ListChecks } from '@lucide/svelte';
  import { cached } from '../../lib/cache.js';
  import { t, errorText } from '../../lib/i18n.svelte.js';
  import { relative } from '../../lib/format.js';

  let list = $state(null);
  let error = $state(null);
  cached('/tasks?limit=8').then((x) => (list = x)).catch((e) => (error = e));
</script>

<section class="panel">
  <div class="panel-head"><h2><ListChecks size={18} aria-hidden="true" /> {t('w.tasks')}</h2></div>
  <div class="panel-body body">
    {#if error}
      <p class="muted">{errorText(error)}</p>
    {:else if !list}
      <p class="muted">{t('loading')}</p>
    {:else if !list.length}
      <p class="muted">{t('w.tasks_none')}</p>
    {:else}
      <ul class="list rows">
        {#each list as x}
          <li>
            <div class="grow">
              <strong>{x.target || t('task.kind.' + x.kind)}</strong>
              <div class="muted small">{t('task.kind.' + x.kind)} · {relative(x.created_at)}</div>
            </div>
            <span class="small" class:crit={x.status === 'failed'} title={x.error}>{t('task.status.' + x.status)}</span>
          </li>
        {/each}
      </ul>
    {/if}
  </div>
</section>
