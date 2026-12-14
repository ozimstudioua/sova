<script>
  import { Mail, Send } from '@lucide/svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { link } from '../lib/router.svelte.js';
  import { toast } from '../lib/toast.svelte.js';

  // The same notices as Telegram, by e-mail: for those who do not use it.
  let { cats = true } = $props();
  let me = $state(null);

  async function load() {
    try {
      me = await api.get('/profile/mail');
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }
  load();

  async function toggle(c, on) {
    const set = new Set(me.on);
    if (on) set.add(c);
    else set.delete(c);
    me.on = [...set];
    try {
      await api.put('/profile/mail', { on: me.on });
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }
  async function test() {
    try {
      await api.post('/profile/mail/test');
      toast(t('mailn.test_sent', { e: me.email }));
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }
</script>

<section class="panel">
  <div class="panel-head"><h2><Mail size={17} aria-hidden="true" /> {t('mailn.title')}</h2></div>
  <div class="panel-body body">
    {#if !me}
      <p class="muted">{t('loading')}</p>
    {:else if !me.available}
      <p class="muted">{t('mailn.no_sendmail')}</p>
    {:else if !me.email}
      <p class="muted">{t('mailn.no_email')} <a href="/profile" use:link>{t('setup.open.profile')}</a></p>
    {:else}
      <p class="muted small">{t('mailn.intro', { e: me.email })}</p>
      {#if cats}
      <fieldset class="cats">
        <legend>{t('tg.cats')}</legend>
        {#each me.cats as c}
          <label class="check">
            <input type="checkbox" checked={me.on.includes(c)} onchange={(e) => toggle(c, e.target.checked)} />
            <span><strong>{t('tg.cat.' + c)}</strong> <span class="muted small">{t('tg.cat_hint.' + c)}</span></span>
          </label>
        {/each}
      </fieldset>
      {/if}
      <div><button class="btn" onclick={test}><Send size={15} aria-hidden="true" />{t('tg.test')}</button></div>
    {/if}
  </div>
</section>

<style>
  .body {
    display: grid;
    gap: 0.9rem;
  }
  .body p {
    margin: 0;
  }
  .cats {
    border: 0;
    margin: 0;
    padding: 0;
    display: grid;
    gap: 0.5rem;
  }
  .cats legend {
    font-weight: 600;
    margin-bottom: 0.4rem;
  }
  .check {
    display: flex;
    gap: 0.6rem;
    align-items: flex-start;
  }
  .check input {
    margin-top: 0.2rem;
  }
</style>
