<script>
  import { Server } from '@lucide/svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import { dateTime } from '../lib/format.js';

  let { onsaved } = $props();
  let st = $state(null);
  let zone = $state('');
  let host = $state('');
  let ntp = $state(true);
  let saving = $state(false);

  async function load() {
    try {
      st = await api.get('/system/settings');
      zone = st.timezone;
      host = st.hostname;
      ntp = st.ntp;
    } catch (e) {
      st = null;
    }
  }
  load();

  const changed = $derived(st && (zone !== st.timezone || host.trim().toLowerCase() !== st.hostname || ntp !== st.ntp));

  async function save(e) {
    e.preventDefault();
    const body = {};
    if (zone !== st.timezone) body.timezone = zone;
    if (host.trim().toLowerCase() !== st.hostname) body.hostname = host.trim();
    if (ntp !== st.ntp) body.ntp = ntp;
    saving = true;
    try {
      const out = await api.put('/system/settings', body);
      st = { ...st, ...out, zones: st.zones };
      zone = st.timezone;
      host = st.hostname;
      ntp = st.ntp;
      if (out.warnings?.length) toast(t('sys.partly', { e: out.warnings.join('; ') }), 'error', 15000);
      else toast(t('sys.saved'));
      onsaved?.();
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
      <h2><Server size={17} aria-hidden="true" /> {t('sys.title')}</h2>
    </div>
    <form class="panel-body form" onsubmit={save}>
      <p class="muted">{t('sys.now', { t: dateTime(st.now), z: st.timezone })}</p>
      <div class="grid2">
        <label class="field">
          <span>{t('sys.zone')}</span>
          <select bind:value={zone} disabled={saving}>
            {#if !st.zones?.includes(st.timezone)}<option value={st.timezone}>{st.timezone}</option>{/if}
            {#each st.zones || [] as z}<option value={z}>{z}</option>{/each}
          </select>
          <span class="muted small">{t('sys.zone_hint')}</span>
        </label>
        <label class="field">
          <span>{t('sys.hostname')}</span>
          <input bind:value={host} maxlength="253" spellcheck="false" autocomplete="off" disabled={saving} />
          <span class="muted small">{t('sys.hostname_hint')}</span>
        </label>
      </div>
      <label class="check">
        <input type="checkbox" bind:checked={ntp} disabled={saving} />
        <span>{t('sys.ntp')}{#if st.ntp} · <span class="muted">{st.synced ? t('sys.synced') : t('sys.not_synced')}</span>{/if}</span>
      </label>
      <div>
        <button class="btn" disabled={saving || !changed}>{saving ? t('sys.saving') : t('save')}</button>
      </div>
    </form>
  </section>
{/if}

<style>
  h2 {
    display: inline-flex;
    align-items: center;
    gap: 0.5rem;
  }
</style>
