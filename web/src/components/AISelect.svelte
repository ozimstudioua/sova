<script>
  import { t } from '../lib/i18n.svelte.js';
  import { session } from '../lib/session.svelte.js';

  // Whether a client may use SOVA AI; shown once the module is installed.
  let { value = $bindable(), plan } = $props();
  const ai = $derived(session.modules?.find((m) => m.name === 'ai'));
</script>

{#if ai}
  <label class="field">
    <span>SOVA AI</span>
    <select bind:value disabled={!ai.clients}>
      <option value="">{t(plan ? 'access.by_plan' : 'access.by_default', { m: t(plan?.ai ? 'ai.on' : 'ai.off') })}</option>
      <option value="on">{t('ai.on')}</option>
      <option value="off">{t('ai.off')}</option>
    </select>
    <span class="hint">{t(ai.clients ? 'ai.hint' : 'ai.old', { v: ai.version })}</span>
  </label>
{/if}
