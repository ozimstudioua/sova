<script>
  import { CalendarClock, ArrowRight, Play } from '@lucide/svelte';
  import { api } from '../../lib/api.js';
  import { cached } from '../../lib/cache.js';
  import { t, errorText } from '../../lib/i18n.svelte.js';
  import { link } from '../../lib/router.svelte.js';
  import { relative, dateTime } from '../../lib/format.js';
  import { toast } from '../../lib/toast.svelte.js';

  let data = $state(null);
  let error = $state(null);
  cached('/backups').then((x) => (data = x)).catch((e) => (error = e));

  // The last run of each plan, to show how it went.
  const lastOf = (id) => data?.backups?.find((b) => b.plan_id === id);

  async function run(p) {
    try {
      await api.post(`/backups/plans/${p.id}/run`);
      toast(t('w.backup_started', { n: p.name }));
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }
</script>

<section class="panel">
  <div class="panel-head"><h2><CalendarClock size={18} aria-hidden="true" /> {t('w.backup_plans')}</h2></div>
  <div class="panel-body body">
    {#if error}
      <p class="muted">{errorText(error)}</p>
    {:else if !data}
      <p class="muted">{t('loading')}</p>
    {:else if !data.plans?.length}
      <p class="muted">{t('w.backup_plans_none')}</p>
    {:else}
      <ul class="list rows">
        {#each data.plans as p}
          {@const b = lastOf(p.id)}
          <li>
            <div class="grow">
              <strong>{p.name}</strong>
              <div class="muted small">
                {#if !p.enabled}{t('w.off')}{:else if p.next_run_at}{t('w.next', { v: dateTime(p.next_run_at) })}{/if}
                {#if b}{#if !p.enabled || p.next_run_at} · {/if}<span class:crit={b.status === 'failed'} class:warn={b.status === 'partial'}>{t('w.last', { v: relative(b.created_at) })}: {t('bk.status.' + b.status)}</span>{/if}
              </div>
            </div>
            <button class="btn sm icon" onclick={() => run(p)} disabled={data.busy?.includes(p.name)} aria-label="{t('w.run_now')}: {p.name}" title={t('w.run_now')}><Play size={15} aria-hidden="true" /></button>
          </li>
        {/each}
      </ul>
    {/if}
    <a class="btn sm" href="/backups" use:link>{t('w.open')} <ArrowRight size={15} aria-hidden="true" /></a>
  </div>
</section>
