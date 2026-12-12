<script module>
  // One shared confirmation dialog: `await confirmAction(text, label, danger)`.
  let state = $state({ open: false, text: '', label: '', danger: false, resolve: null });

  export function confirmAction(text, label, danger = false) {
    return new Promise((resolve) => {
      state.resolve?.(false); // a dialog still open is answered "no"
      state.text = text;
      state.label = label;
      state.danger = danger;
      state.resolve = resolve;
      state.open = true;
    });
  }
</script>

<script>
  import Dialog from './Dialog.svelte';
  import { t } from '../lib/i18n.svelte.js';

  function finish(ok) {
    const r = state.resolve;
    state.resolve = null;
    state.open = false;
    r?.(ok);
  }
</script>

<Dialog bind:open={state.open} title={state.label} onclose={() => state.resolve && finish(false)}>
  <p>{state.text}</p>
  {#snippet actions()}
    <button class="btn" onclick={() => finish(false)}>{t('cancel')}</button>
    <button class="btn {state.danger ? 'danger' : 'primary'}" onclick={() => finish(true)}>{state.label}</button>
  {/snippet}
</Dialog>
