<script>
  import { LockKeyhole } from '@lucide/svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { toast } from '../lib/toast.svelte.js';

  let { site, onchange } = $props();

  let editing = $state(false);
  let user = $state('test');
  let password = $state('');
  let error = $state('');
  let busy = $state(false);

  async function save(e) {
    e.preventDefault();
    busy = true;
    error = '';
    try {
      await api.put(`/sites/${site.id}/auth`, { user, password });
      toast(t('auth.saved'));
      editing = false;
      password = '';
      onchange?.();
    } catch (err) {
      error = errorText(err);
    } finally {
      busy = false;
    }
  }
  async function off() {
    busy = true;
    try {
      await api.put(`/sites/${site.id}/auth`, { off: true });
      toast(t('auth.removed'));
      onchange?.();
    } catch (err) {
      toast(errorText(err), 'error');
    } finally {
      busy = false;
    }
  }
</script>

<section class="panel">
  <div class="panel-head">
    <h2><LockKeyhole size={18} aria-hidden="true" /> {t('auth.title')}</h2>
  </div>
  <div class="panel-body">
    {#if !editing}
      <p class="muted small">{site.auth_user ? t('auth.on', { u: site.auth_user }) : t('auth.off')}</p>
      <div class="actions">
        <button class="btn" onclick={() => ((editing = true), (user = site.auth_user || 'test'))}>{site.auth_user ? t('auth.change') : t('auth.enable')}</button>
        {#if site.auth_user}<button class="btn ghost" onclick={off} disabled={busy}>{t('auth.disable')}</button>{/if}
      </div>
    {:else}
      <form class="form" onsubmit={save}>
        <div class="row">
          <label class="field">
            <span>{t('auth.user')}</span>
            <input bind:value={user} required maxlength="32" pattern="[A-Za-z0-9_.\-]+" autocomplete="off" spellcheck="false" />
          </label>
          <label class="field">
            <span>{t('auth.password')}</span>
            <input type="text" bind:value={password} required minlength="6" maxlength="72" autocomplete="new-password" spellcheck="false" />
          </label>
        </div>
        {#if error}<p class="error" role="alert">{error}</p>{/if}
        <div class="actions">
          <button class="btn primary" disabled={busy}>{t('save')}</button>
          <button type="button" class="btn ghost" onclick={() => (editing = false)}>{t('cancel')}</button>
        </div>
      </form>
    {/if}
  </div>
</section>

<style>
  h2 {
    display: flex;
    align-items: center;
    gap: 0.5rem;
  }
  .form {
    display: grid;
    gap: 1rem;
    max-width: 560px;
  }
  .row {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(200px, 1fr));
    gap: 1rem;
  }
  .actions {
    display: flex;
    gap: 0.5rem;
    flex-wrap: wrap;
    margin-top: 0.5rem;
  }
</style>
