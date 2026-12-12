<script>
  import { t } from '../lib/i18n.svelte.js';

  // What a client may use over SSH. With plan given (null: no plan) there is
  // also "as in the plan".
  let { value = $bindable(), plan } = $props();
  const level = $derived(plan ? plan.ssh : 'sftp');
</script>

<label class="field">
  <span>{t('access.title')}</span>
  <select bind:value>
    {#if plan !== undefined}<option value="">{t(plan ? 'access.by_plan' : 'access.by_default', { m: t('access.' + level) })}</option>{/if}
    {#each ['none', 'sftp', 'shell'] as m}<option value={m}>{t('access.' + m)}</option>{/each}
  </select>
  <span class="hint">{t('access.hint')}</span>
</label>
