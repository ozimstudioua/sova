<script>
  import { t } from '../lib/i18n.svelte.js';
  import { session } from '../lib/session.svelte.js';

  // Whether a client may use SOVA AI; shown once the module is installed.
  let { value = $bindable(), plan } = $props();
</script>

{#if session.modules?.some((m) => m.name === 'ai')}
  <label class="field">
    <span>SOVA AI</span>
    <select bind:value>
      <option value="">{t(plan ? 'access.by_plan' : 'access.by_default', { m: t(plan?.ai ? 'ai.on' : 'ai.off') })}</option>
      <option value="on">{t('ai.on')}</option>
      <option value="off">{t('ai.off')}</option>
    </select>
    <span class="hint">{t('ai.hint')}</span>
  </label>
{/if}
