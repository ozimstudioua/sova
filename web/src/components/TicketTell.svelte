<script>
  // Where to write about the answer: only what is connected can be ticked.
  import { t } from '../lib/i18n.svelte.js';
  import { link } from '../lib/router.svelte.js';

  let { channels, tg = $bindable(false), mail = $bindable(false), onchange } = $props();
</script>

<fieldset>
  <legend>{t('sup.tell')}</legend>
  {#if channels.telegram}
    <label class="check"><input type="checkbox" bind:checked={tg} onchange={() => onchange?.()} /><span>{t('sup.tell_tg', { n: channels.telegram })}</span></label>
  {:else}
    <p class="muted small">{t('sup.tg_off')} <a href="/notices?go=telegram" use:link>{t('sup.connect')}</a></p>
  {/if}
  {#if channels.mail}
    <label class="check"><input type="checkbox" bind:checked={mail} onchange={() => onchange?.()} /><span>{t('sup.tell_mail', { n: channels.mail })}</span></label>
  {:else}
    <p class="muted small">{t('sup.mail_off')}</p>
  {/if}
</fieldset>

<style>
  fieldset {
    margin: 0;
    padding: 0;
    border: 0;
    min-width: 0;
    display: grid;
    gap: 0.5rem;
  }
  legend {
    padding: 0;
    margin-bottom: 0.5rem;
    font-size: 0.875rem;
    font-weight: 500;
    color: var(--ink-2);
  }
  p {
    margin: 0;
  }
  span {
    overflow-wrap: anywhere;
  }
</style>
