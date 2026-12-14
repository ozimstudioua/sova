<script>
  import Dialog from './Dialog.svelte';
  import { t, i18n } from '../lib/i18n.svelte.js';

  // The terms of a module: to agree to before it is put in, or only to read.
  let terms = $state({ open: false, ask: false, yes: false, m: null });
  let answer = null;
  const sections = $derived(terms.m?.terms.text?.[i18n.lang] || terms.m?.terms.text?.uk || []);
  const title = (m) => m.title?.[i18n.lang] || m.title?.uk || m.name;
  const day = (d) => d.split('-').reverse().join('.');

  export const read = (m) => (terms = { open: true, ask: false, yes: false, m });
  // Resolves to the version agreed to, or null.
  export function ask(m) {
    terms = { open: true, ask: true, yes: false, m };
    return new Promise((r) => (answer = r));
  }
  function close(version = null) {
    terms.open = false;
    const r = answer;
    answer = null;
    r?.(version);
  }
</script>

<Dialog bind:open={terms.open} wide onclose={() => !terms.open && close()} title={terms.m ? t('modules.terms_title', { n: title(terms.m) }) : ''}>
  {#if terms.m}
    {#if terms.ask && terms.m.installed}<p class="callout warn">{t('modules.terms_changed')}</p>{/if}
    <!-- svelte-ignore a11y_no_noninteractive_tabindex (a scrolled text has to be reachable by keyboard) -->
    <div class="terms" tabindex="0" role="region" aria-label={t('modules.terms')}>
      <p class="muted small">{t('modules.terms_from', { d: day(terms.m.terms.version.slice(0, 10)) })}</p>
      {#each sections as s, i (i)}
        <h3>{s.title}</h3>
        <p>{s.text}</p>
      {/each}
    </div>
    {#if terms.ask}<label class="agree"><input type="checkbox" bind:checked={terms.yes} /><span>{t('modules.agree')}</span></label>{/if}
  {/if}
  {#snippet actions()}
    <button class="btn" onclick={() => close()}>{terms.ask ? t('cancel') : t('close')}</button>
    {#if terms.ask}<button class="btn primary" disabled={!terms.yes} onclick={() => close(terms.m.terms.version)}>{t(terms.m?.installed ? 'modules.agree_update' : 'modules.agree_install')}</button>{/if}
  {/snippet}
</Dialog>

<style>
  .terms {
    max-height: min(24rem, 45vh);
    overflow-y: auto;
    padding: 0.9rem 1rem;
    border: 1px solid var(--line);
    border-radius: var(--r-md, 8px);
    font-size: 0.9rem;
    line-height: 1.5;
  }
  .terms h3 {
    font-size: 0.95rem;
    margin: 0.9rem 0 0.2rem;
  }
  .terms p {
    margin: 0;
    white-space: pre-line;
  }
  .agree {
    display: flex;
    gap: 0.6rem;
    align-items: flex-start;
  }
  .agree input {
    margin-top: 0.2rem;
    flex: none;
  }
</style>
