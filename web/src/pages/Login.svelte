<script>
  import BrandMark from '../components/BrandMark.svelte';
  import { brand } from '../lib/brand.svelte.js';
  import { api } from '../lib/api.js';
  import { t, errorText, i18n, setLang } from '../lib/i18n.svelte.js';
  import { session, signedIn } from '../lib/session.svelte.js';

  let login = $state('');
  let password = $state('');
  let code = $state('');
  let trust = $state(false);
  let error = $state('');
  let busy = $state(false);
  let step = $state(session.totpRequired ? 'totp' : 'password');

  async function submitPassword(e) {
    e.preventDefault();
    busy = true;
    error = '';
    try {
      const res = await api.post('/auth/login', { login, password });
      password = '';
      if (res.totp_required) {
        step = 'totp';
      } else {
        signedIn(res.user);
      }
    } catch (err) {
      error = errorText(err);
    } finally {
      busy = false;
    }
  }

  async function submitCode(e) {
    e.preventDefault();
    busy = true;
    error = '';
    try {
      const res = await api.post('/auth/totp', { code, trust });
      session.totpRequired = false;
      signedIn(res.user);
    } catch (err) {
      code = '';
      error = errorText(err);
      if (err.code === 'unauthorized') step = 'password';
    } finally {
      busy = false;
    }
  }

  async function back() {
    await api.post('/auth/logout').catch(() => {});
    step = 'password';
    error = '';
    code = '';
    trust = false;
  }

  function autofocus(node) {
    node.focus();
  }
</script>

<div class="login">
  <section class="hero" aria-hidden="true">
    <div class="mark"><BrandMark size={88} /></div>
    <div class="word" class:long={brand.name.length > 6} class:longer={brand.name.length > 14}>{brand.name}</div>
    <p class="tagline">{t('product_tagline')}</p>
  </section>

  <section class="form-side">
    <div class="lang">
      {#each ['uk', 'en'] as l}
        <button class:on={i18n.lang === l} aria-pressed={i18n.lang === l} onclick={() => setLang(l)}>{l.toUpperCase()}</button>
      {/each}
    </div>

    <div class="card">
      <div class="mobile-brand">
        <BrandMark size={40} />
        <span>{brand.name}</span>
      </div>

      {#if step === 'password'}
        <h1>{t('login.title')}</h1>
        <form onsubmit={submitPassword}>
          <label class="field">
            <span>{t('login.login')}</span>
            <input bind:value={login} autocomplete="username" autocapitalize="none" spellcheck="false" required use:autofocus />
          </label>
          <label class="field">
            <span>{t('login.password')}</span>
            <input type="password" bind:value={password} autocomplete="current-password" required />
          </label>
          {#if error}<p class="error" role="alert">{error}</p>{/if}
          <button class="btn primary big" disabled={busy}>{t('login.submit')}</button>
        </form>
        <p class="muted small hint">{t('login.forgot')}</p>
      {:else}
        <h1>{t('login.totp_title')}</h1>
        <p class="muted">{t('login.totp_hint')}</p>
        <form onsubmit={submitCode}>
          <label class="field">
            <span class="sr-only">{t('login.totp_title')}</span>
            <input
              class="code"
              bind:value={code}
              inputmode="numeric"
              autocomplete="one-time-code"
              pattern="[0-9 ]*"
              maxlength="7"
              required
              use:autofocus
            />
          </label>
          <label class="check"><input type="checkbox" bind:checked={trust} /><span>{t('login.trust')}<span class="muted small block">{t('login.trust_hint')}</span></span></label>
          {#if error}<p class="error" role="alert">{error}</p>{/if}
          <button class="btn primary big" disabled={busy}>{t('login.totp_submit')}</button>
          <button type="button" class="btn ghost" onclick={back}>{t('login.back')}</button>
        </form>
      {/if}
    </div>
  </section>
</div>

<style>
  .login {
    min-height: 100dvh;
    display: grid;
    grid-template-columns: minmax(0, 1.1fr) minmax(0, 1fr);
  }
  .hero {
    position: relative;
    overflow: hidden;
    display: flex;
    flex-direction: column;
    justify-content: flex-end;
    padding: clamp(2rem, 5vw, 4rem);
    background: var(--brand-deep, #262a63);
    color: #e7e8f6;
  }
  /* Night sky: a few quiet stars, drawn with gradients, no images. */
  .hero::before {
    content: '';
    position: absolute;
    inset: 0;
    background:
      radial-gradient(1.5px 1.5px at 18% 22%, #fff9 50%, transparent 51%),
      radial-gradient(1px 1px at 72% 14%, #fff8 50%, transparent 51%),
      radial-gradient(1.5px 1.5px at 84% 38%, #fff6 50%, transparent 51%),
      radial-gradient(1px 1px at 38% 9%, #fff7 50%, transparent 51%),
      radial-gradient(1px 1px at 58% 31%, #fff5 50%, transparent 51%),
      radial-gradient(1.5px 1.5px at 9% 47%, #fff5 50%, transparent 51%);
  }
  .mark {
    position: relative;
    margin-bottom: 1.5rem;
  }
  .mark :global(.head) {
    fill: #3a3f8f;
  }
  .word {
    position: relative;
    font-family: var(--font-display);
    font-weight: 800;
    font-size: clamp(4rem, 11vw, 9.5rem);
    line-height: 0.85;
    letter-spacing: 0.02em;
    color: #fff;
    overflow-wrap: anywhere;
  }
  .word.long {
    font-size: clamp(2.6rem, 6vw, 5.5rem);
    line-height: 0.95;
  }
  .word.longer {
    font-size: clamp(2rem, 3.6vw, 3.4rem);
    letter-spacing: 0;
  }
  .tagline {
    position: relative;
    margin-top: 1.25rem;
    font-size: 1.125rem;
    color: #c4c7ee;
  }
  .form-side {
    position: relative;
    display: grid;
    place-items: center;
    padding: 2rem 1.25rem;
  }
  .lang {
    position: absolute;
    top: 1rem;
    right: 1rem;
    display: flex;
    gap: 0.25rem;
  }
  .lang button {
    border: 1px solid transparent;
    background: none;
    color: var(--ink-3);
    font: inherit;
    font-size: 0.8125rem;
    font-weight: 600;
    padding: 0.3rem 0.5rem;
    border-radius: var(--r-sm);
    cursor: pointer;
  }
  .lang button.on {
    color: var(--ink);
    border-color: var(--line-strong);
  }
  .card {
    width: min(380px, 100%);
    display: grid;
    gap: 1.25rem;
  }
  form {
    display: grid;
    gap: 1rem;
  }
  .big {
    min-height: 46px;
    font-size: 1rem;
  }
  .code {
    font-size: 1.75rem;
    letter-spacing: 0.4em;
    text-align: center;
    font-variant-numeric: tabular-nums;
  }
  .error {
    color: var(--crit-text);
    font-size: 0.875rem;
  }
  .hint {
    word-break: break-word;
  }
  .mobile-brand {
    display: none;
  }

  @media (max-width: 860px) {
    .login {
      grid-template-columns: 1fr;
    }
    .hero {
      display: none;
    }
    .mobile-brand {
      display: flex;
      align-items: center;
      gap: 0.6rem;
      font-family: var(--font-display);
      font-weight: 700;
      font-size: 1.5rem;
      letter-spacing: 0.06em;
    }
    .form-side {
      align-items: start;
      padding-top: 4.5rem;
    }
  }
</style>
