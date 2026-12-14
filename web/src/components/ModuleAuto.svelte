<script>
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { toast } from '../lib/toast.svelte.js';

  let { on = $bindable(false) } = $props();

  async function set(e) {
    const want = e.target.checked;
    try {
      on = (await api.put('/update/settings', { modules: want })).modules;
      toast(t(on ? 'modules.auto_on' : 'modules.auto_off'));
    } catch (err) {
      e.target.checked = !want;
      toast(errorText(err), 'error');
    }
  }
</script>

<label class="check">
  <input type="checkbox" checked={on} onchange={set} />
  <span>
    <strong>{t('modules.auto')}</strong>
    <span class="muted small block">{t('modules.auto_hint')}</span>
  </span>
</label>

<style>
  .check {
    display: flex;
    gap: 0.7rem;
    align-items: flex-start;
  }
  .check input {
    margin-top: 0.2rem;
    flex: none;
  }
  .block {
    display: block;
  }
</style>
