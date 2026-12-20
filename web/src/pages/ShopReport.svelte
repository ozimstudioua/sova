<script>
  // Billing Pro → Reports: the money of reseller shops. An administrator
  // picks a shop; a reseller sees their own.
  import BillingReport from '../components/BillingReport.svelte';
  import { api } from '../lib/api.js';
  import { t } from '../lib/i18n.svelte.js';
  import { navigate } from '../lib/router.svelte.js';
  import { session } from '../lib/session.svelte.js';

  const admin = session.user?.role === 'admin';
  let shops = $state(admin ? null : []);
  let shop = $state('all');
  if (admin)
    api
      .get('/billingpro')
      .then((d) => (shops = (d.shops || []).map((s) => ({ id: s.shop_id, title: s.title }))))
      .catch(() => (shops = []));
</script>

<div class="page">
  <button class="btn ghost back" onclick={() => navigate('/billingpro')}>← Billing Pro</button>
  <div class="page-head"><p>{t(admin ? 'rep.shop_note' : 'rep.shop_note_reseller')}</p></div>
  {#if !admin}
    <BillingReport endpoint="/billingpro/report" />
  {:else if shops}
    <BillingReport endpoint="/billingpro/report" {shops} bind:shop />
  {/if}
</div>

<style>
  .back { justify-self: start; }
</style>
