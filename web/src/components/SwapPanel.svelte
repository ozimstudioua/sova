<script>
  import { HardDrive } from '@lucide/svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import { confirmAction } from './Confirm.svelte';

  let st = $state(null);
  let size = $state('0');
  let saving = $state(false);

  const choices = [0, 512, 1024, 2048, 4096, 8192, 16384];
  const label = (mb) => (mb === 0 ? t('swap.off') : mb < 1024 ? mb + ' ' + t('swap.mb') : mb / 1024 + ' ' + t('swap.gb'));
  // Only sizes the disk can hold (and the current one, whatever it is).
  let options = $derived(st ? choices.filter((mb) => mb === 0 || mb === st.file_mb || mb <= st.disk_free_mb - 2048) : []);

  async function load() {
    try {
      st = await api.get('/system/swap');
      size = String(st.file_mb);
    } catch (e) {
      st = null;
    }
  }
  load();

  async function save(e) {
    e.preventDefault();
    const mb = +size;
    if (mb === 0 && !(await confirmAction(t('swap.confirm_off'), t('swap.turn_off'), true))) return;
    saving = true;
    try {
      st = await api.put('/system/swap', { size_mb: mb });
      size = String(st.file_mb);
      toast(mb === 0 ? t('swap.done_off') : t('swap.done', { size: label(mb) }));
    } catch (err) {
      toast(errorText(err), 'error', 9000);
    } finally {
      saving = false;
    }
  }
</script>

{#if st}
  <section class="panel">
    <div class="panel-head">
      <h2><HardDrive size={17} aria-hidden="true" /> {t('swap.title')}</h2>
    </div>
    <div class="panel-body">
      <p class="muted">{t('swap.intro')}</p>
      <p>
        {t('swap.now', { mem: st.mem_mb, swap: st.swap_mb, used: st.swap_used_mb })}
      </p>
      {#if st.low && st.swap_mb === 0}
        <div class="callout warn">{t('swap.low_hint', { mem: st.mem_mb })}</div>
      {/if}
      {#if st.other_mb > 0}
        <p class="muted small">{t('swap.other', { mb: st.other_mb })}</p>
      {/if}
      <form class="row" onsubmit={save}>
        <label class="field">
          <span>{t('swap.size')}</span>
          <select bind:value={size} disabled={saving}>
            {#each options as mb}<option value={String(mb)}>{label(mb)}</option>{/each}
          </select>
        </label>
        <button class="btn" disabled={saving || +size === st.file_mb}>{saving ? t('swap.saving') : t('save')}</button>
      </form>
      <p class="muted small">{t('swap.disk', { free: Math.max(0, st.disk_free_mb - 2048) })}</p>
    </div>
  </section>
{/if}

<style>
  h2 {
    display: inline-flex;
    align-items: center;
    gap: 0.5rem;
  }
  .row {
    display: flex;
    align-items: flex-end;
    gap: 0.75rem;
    flex-wrap: wrap;
    margin-top: 0.75rem;
  }
  .row .field {
    min-width: 200px;
    margin: 0;
  }
</style>
