<script>
  import { t } from '../lib/i18n.svelte.js';

  // Who a user is: the same fields for the administrator and the user.
  let { form = $bindable(), own = false } = $props();
</script>

<div class="two">
  <label class="field">
    <span>{t('users.form.first')}</span>
    <input bind:value={form.first_name} maxlength="60" autocomplete={own ? 'given-name' : 'off'} />
  </label>
  <label class="field">
    <span>{t('users.form.last')}</span>
    <input bind:value={form.last_name} maxlength="60" autocomplete={own ? 'family-name' : 'off'} />
  </label>
</div>
<div class="two">
  <label class="field">
    <span>{t('users.form.phone')}</span>
    <input type="tel" bind:value={form.phone} maxlength="30" placeholder="+380 67 123 45 67" autocomplete={own ? 'tel' : 'off'} />
  </label>
  <label class="field">
    <span>{t('users.form.mail')}</span>
    <input type="email" bind:value={form.email} maxlength="254" autocomplete={own ? 'email' : 'off'} />
  </label>
</div>
<p class="hint">{own ? t('profile.info_hint') : t('users.form.info_hint')}</p>

<style>
  .two {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(100%, 11rem), 1fr));
    gap: 0.9rem;
  }
  .hint {
    margin: 0;
    color: var(--ink-3);
    font-size: 0.8125rem;
  }
</style>
