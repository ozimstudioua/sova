<script>
  // Opened by an invitation link: /#invite=TOKEN.
  import BrandMark from '../components/BrandMark.svelte';
  import { api } from '../lib/api.js';
  import { unlock } from '../lib/lock.svelte.js';
  import { t, errorText, i18n, setLang } from '../lib/i18n.svelte.js';

  let { token, onclose } = $props();
  let info = $state(null);
  let error = $state('');
  let gone = $state('');
  let mine = $state(false);
  let login = $state('');
  let password = $state('');
  let busy = $state(false);

  api
    .post('/invite', { token })
    .then((r) => {
      info = r;
      mine = !!r.login;
    })
    .catch((e) => (gone = errorText(e)));

  async function accept(e) {
    e.preventDefault();
    busy = true;
    error = '';
    try {
      await api.post('/invite/accept', mine ? { token, mine: true } : { token, login, password, lang: i18n.lang });
      unlock(); // an account was just made here: no accident
      location.replace('/sites'); // a fresh page, without the token
    } catch (err) {
      error = errorText(err);
      busy = false;
    }
  }
</script>

<div class="wrap">
  <div class="lang">
    {#each ['uk', 'en'] as l}
      <button class:on={i18n.lang === l} aria-pressed={i18n.lang === l} onclick={() => setLang(l)}>{l.toUpperCase()}</button>
    {/each}
  </div>
  <div class="panel panel-body card">
    <BrandMark size={44} />
    {#if gone}
      <h1>{t('invite.title')}</h1>
      <p role="alert">{gone}</p>
      <button class="btn" onclick={onclose}>{t('invite.to_panel')}</button>
    {:else if info}
      <h1>{t('invite.to', { d: info.domain })}</h1>
      <p class="muted">{t('invite.can')} {[t('invite.view'), info.files && t('share.files'), info.databases && t('share.databases')].filter(Boolean).join(', ').toLowerCase()}.</p>
      <form onsubmit={accept}>
        {#if mine}
          <p>{t('invite.as', { u: info.login })}</p>
        {:else}
          <label class="field">
            <span>{t('login.login')}</span>
            <input bind:value={login} required autocomplete="username" autocapitalize="none" spellcheck="false" pattern="[a-zA-Z][a-zA-Z0-9_\-]{'{1,31}'}" />
            <span class="hint">{t('invite.login_hint')}</span>
          </label>
          <label class="field">
            <span>{t('login.password')}</span>
            <input type="password" bind:value={password} required minlength="10" autocomplete="new-password" />
            <span class="hint">{t('invite.password_hint')}</span>
          </label>
        {/if}
        {#if error}<p class="error" role="alert">{error}</p>{/if}
        <button class="btn primary" disabled={busy}>{t('invite.accept')}</button>
      </form>
      {#if info.login}
        <button class="btn ghost sm" onclick={() => (mine = !mine)}>{t(mine ? 'invite.other' : 'invite.mine', { u: info.login })}</button>
      {:else}
        <p class="muted small">{t('invite.have')}</p>
      {/if}
    {:else}
      <p class="muted">{t('loading')}</p>
    {/if}
  </div>
</div>

<style>
  .wrap {
    min-height: 100dvh;
    display: grid;
    place-content: center;
    justify-items: center;
    gap: 1rem;
    padding: 1rem;
  }
  .card {
    display: grid;
    gap: 0.9rem;
    justify-items: start;
    width: min(26rem, calc(100vw - 2rem));
  }
  h1 {
    margin: 0;
    font-size: 1.35rem;
    overflow-wrap: anywhere;
  }
  p {
    margin: 0;
  }
  form {
    display: grid;
    gap: 0.9rem;
    width: 100%;
  }
  .lang {
    display: flex;
    gap: 0.3rem;
  }
  .lang button {
    background: none;
    border: 0;
    padding: 0.3rem 0.5rem;
    color: var(--ink-3);
    cursor: pointer;
  }
  .lang .on {
    color: var(--ink);
    font-weight: 700;
  }
</style>
