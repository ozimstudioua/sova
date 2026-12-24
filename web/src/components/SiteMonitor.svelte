<script>
  // The site monitor's switch for one site.
  import { Activity } from '@lucide/svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { toast } from '../lib/toast.svelte.js';

  let { site, onchange } = $props();
  let busy = $state(false);

  async function set(e) {
    const el = e.currentTarget;
    const on = el.checked;
    busy = true;
    try {
      await api.put(`/sites/${site.id}/monitor`, { on });
      toast(t(on ? 'mon.site_on' : 'mon.site_off'));
      onchange?.();
    } catch (err) {
      el.checked = !on;
      toast(errorText(err), 'error');
    } finally {
      busy = false;
    }
  }
</script>

<section class="panel">
  <div class="panel-head">
    <h2><Activity size={18} aria-hidden="true" /> {t('mon.site_title')}</h2>
  </div>
  <div class="panel-body">
    <label class="check">
      <input type="checkbox" checked={site.monitor} onchange={set} disabled={busy} />
      <span>
        {t('mon.site')}
        <span class="muted small block">{t('mon.site_hint')}</span>
      </span>
    </label>
  </div>
</section>

<style>
  h2 {
    display: flex;
    align-items: center;
    gap: 0.5rem;
  }
  .check {
    display: flex;
    align-items: flex-start;
    gap: 0.6rem;
  }
  .check input {
    margin-top: 0.25rem;
    flex: none;
  }
  .block {
    display: block;
  }
</style>
