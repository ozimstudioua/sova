<script>
  import { t } from '../lib/i18n.svelte.js';
  import { session } from '../lib/session.svelte.js';
  import { siteModules } from '../lib/siteModules.js';
  let { account = $bindable(), plan } = $props();
</script>

{#each siteModules as m}
  {#if session.modules?.some((item) => item.name === m.name && item.clients)}
    <label class="field">
      <span>{m.title}</span>
      <select bind:value={account[m.name]}>
        <option value="">{t(plan ? 'access.by_plan' : 'access.by_default', { m: t(plan?.[m.name] ? 'ai.on' : 'ai.off') })}</option>
        <option value="on">{t('ai.on')}</option>
        <option value="off">{t('ai.off')}</option>
      </select>
    </label>
  {/if}
{/each}
