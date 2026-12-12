<script>
  import { t } from '../lib/i18n.svelte.js';
  import { session } from '../lib/session.svelte.js';
  let { value = $bindable('php_fpm'), apache = true } = $props();
  // The panel on a site of its own: administrators only.
  const modes = $derived(['php_fpm', 'apache', 'static', 'proxy', 'redirect', 'panel', 'billing'].filter((m) => (m !== 'apache' || apache) && ((m !== 'panel' && m !== 'billing') || session.user?.role === 'admin' || value === m)));
</script>

<fieldset class="modes">
  <legend>{t('site.mode')}</legend>
  {#each modes as m}
    <label class="mode" class:on={value === m}>
      <input type="radio" name="mode" value={m} bind:group={value} />
      <span class="name">
        {t('site.mode.' + m)}
        {#if m === 'php_fpm'}<span class="rec">{t('site.recommended')}</span>{/if}
      </span>
      <span class="hint">{t('site.mode.' + m + '.hint')}</span>
    </label>
  {/each}
</fieldset>

<style>
  .modes {
    border: 0;
    margin: 0;
    padding: 0;
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 0.6rem;
  }
  legend {
    padding: 0;
    margin-bottom: 0.35rem;
    font-size: 0.875rem;
    font-weight: 500;
    color: var(--ink-2);
  }
  .mode {
    position: relative;
    display: grid;
    gap: 0.2rem;
    padding: 0.7rem 0.8rem;
    border: 1px solid var(--line-strong);
    border-radius: var(--r-md);
    cursor: pointer;
  }
  .mode.on {
    border-color: var(--brand);
    box-shadow: inset 0 0 0 1px var(--brand);
    background: var(--brand-soft);
  }
  .mode:has(input:focus-visible) {
    outline: 2px solid var(--focus);
    outline-offset: 2px;
  }
  input {
    position: absolute;
    opacity: 0;
    width: 1px;
    height: 1px;
    min-height: 0;
  }
  .name {
    font-weight: 600;
    display: flex;
    gap: 0.4rem;
    align-items: baseline;
    flex-wrap: wrap;
  }
  .rec {
    font-size: 0.75rem;
    font-weight: 500;
    color: var(--good-text);
  }
  .hint {
    font-size: 0.8125rem;
    color: var(--ink-3);
    line-height: 1.4;
  }
  @media (max-width: 600px) {
    .modes {
      grid-template-columns: minmax(0, 1fr);
    }
  }
</style>
