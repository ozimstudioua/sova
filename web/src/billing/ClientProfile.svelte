<script>
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { toast } from '../lib/toast.svelte.js';

  // A client's own details and password, without going to the panel.
  let { user, onchange } = $props();
  let f = $state({ first_name: user.first_name || '', last_name: user.last_name || '', email: user.email || '', phone: user.phone || '' });
  let pw = $state({ current: '', new: '' });
  let busy = $state(false);
  let error = $state('');

  async function save(e) {
    e.preventDefault();
    busy = true;
    try {
      onchange((await api.patch('/profile', { ...f })).user);
      toast(t('saved'));
    } catch (err) {
      toast(errorText(err), 'error');
    } finally {
      busy = false;
    }
  }
  async function changePassword(e) {
    e.preventDefault();
    error = '';
    try {
      await api.post('/profile/password', { current: pw.current, new: pw.new });
      pw = { current: '', new: '' };
      toast(t('profile.password_changed'));
    } catch (err) {
      error = errorText(err);
    }
  }
</script>

<section class="panel">
  <div class="panel-head"><h2>{t('portal.details')}</h2></div>
  <form class="panel-body grid" onsubmit={save}>
    <label class="field"><span>{t('portal.first_name')}</span><input bind:value={f.first_name} maxlength="60" autocomplete="given-name" /></label>
    <label class="field"><span>{t('portal.last_name')}</span><input bind:value={f.last_name} maxlength="60" autocomplete="family-name" /></label>
    <label class="field"><span>{t('portal.email')}</span><input type="email" bind:value={f.email} maxlength="200" autocomplete="email" /></label>
    <label class="field"><span>{t('portal.phone')}</span><input type="tel" bind:value={f.phone} maxlength="40" autocomplete="tel" /></label>
    <div class="act"><button class="btn primary" disabled={busy}>{t('save')}</button></div>
  </form>
</section>

<section class="panel">
  <div class="panel-head"><h2>{t('profile.password')}</h2></div>
  <form class="panel-body grid" onsubmit={changePassword}>
    <label class="field"><span>{t('profile.current')}</span><input type="password" bind:value={pw.current} autocomplete="current-password" required /></label>
    <label class="field"><span>{t('profile.new')}</span><input type="password" bind:value={pw.new} autocomplete="new-password" minlength="10" required /><span class="hint">{t('profile.new_hint')}</span></label>
    {#if error}<p class="error" role="alert">{error}</p>{/if}
    <div class="act"><button class="btn">{t('portal.change_password')}</button></div>
  </form>
</section>

<style>
  .grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(240px, 1fr));
    gap: 0.9rem 1.25rem;
    align-items: start;
  }
  .act,
  .error {
    grid-column: 1 / -1;
    margin: 0;
  }
  .error {
    color: var(--crit-text);
  }
</style>
