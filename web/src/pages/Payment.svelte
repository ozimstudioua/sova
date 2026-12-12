<script>
  import BillingAccount from '../components/BillingAccount.svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';

  let data = $state(null);
  let error = $state(null);

  async function load() {
    try {
      data = await api.get('/billing/me');
    } catch (e) {
      error = e;
    }
  }
  load();
</script>

<div class="page">
  {#if error}
    <div class="callout warn">{errorText(error)}</div>
  {:else if !data}
    <p class="muted">{t('loading')}</p>
  {:else}
    <BillingAccount {data} reload={load} />
  {/if}
</div>
