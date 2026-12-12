<script>
  import { Upload, Trash2, Send, Copy } from '@lucide/svelte';
  import OwlMark from '../components/OwlMark.svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import { brand, applyBrand, brandStyle } from '../lib/brand.svelte.js';
  import { theme } from '../lib/theme.svelte.js';

  const DEFAULT = '#3a3f8f';
  let form = $state(null);
  let error = $state(null);
  let saving = $state(false);
  let logo = $state(undefined); // undefined: keep; '': remove; data URL: new
  let preview = $derived(logo === undefined ? brand.logo : logo);

  async function load() {
    try {
      const b = await api.get('/branding');
      form = { name: b.name, color: b.color || DEFAULT, custom: !!b.color };
      error = null;
    } catch (e) {
      error = e;
    }
  }
  load();

  // ---- how e-mails look, with what is saved
  let mailPv = $state(null);
  let sending = $state(false);
  async function loadLetter() {
    try {
      mailPv = await api.get('/branding/letter');
    } catch {
      mailPv = null;
    }
  }
  loadLetter();
  async function sendTest() {
    sending = true;
    try {
      await api.post('/profile/mail/test');
      toast(t('mailn.test_sent', { e: mailPv.email }));
    } catch (e) {
      toast(errorText(e), 'error', 7000);
    } finally {
      sending = false;
    }
  }

  // ---- the support code: takes "runs on SOVA" out of the footer
  let sup = $state(null);
  let code = $state('');
  let codeError = $state('');
  let codeBusy = $state(false);
  async function loadCode() {
    try {
      sup = await api.get('/support-code');
    } catch {
      sup = null;
    }
  }
  loadCode();
  async function putCode(value) {
    codeBusy = true;
    codeError = '';
    try {
      sup = await api.put('/support-code', { code: value });
      brand.clean = sup.active;
      code = '';
      toast(t('saved'));
    } catch (e) {
      codeError = errorText(e);
    } finally {
      codeBusy = false;
    }
  }
  async function copyID() {
    try {
      await navigator.clipboard.writeText(sup.panel);
      toast(t('copied'));
    } catch {
      /* the number can be selected by hand */
    }
  }
  const day = (d) => d.split('-').reverse().join('.');

  function pick(e) {
    const f = e.currentTarget.files?.[0];
    e.currentTarget.value = '';
    if (!f) return;
    if (!['image/png', 'image/jpeg', 'image/webp'].includes(f.type)) return toast(t('brand.logo_type'), 'error');
    if (f.size > 256 * 1024) return toast(t('brand.logo_size'), 'error');
    const r = new FileReader();
    r.onload = () => (logo = r.result);
    r.readAsDataURL(f);
  }

  async function save(e) {
    e.preventDefault();
    saving = true;
    try {
      const body = { name: form.name.trim(), color: form.custom ? form.color : '' };
      if (logo !== undefined) body.logo = logo;
      const pub = await api.put('/branding', body);
      applyBrand(pub);
      logo = undefined;
      loadLetter();
      toast(t('saved'));
    } catch (err) {
      toast(errorText(err), 'error', 7000);
    } finally {
      saving = false;
    }
  }

  function reset() {
    form = { name: '', color: DEFAULT, custom: false };
    logo = '';
  }
</script>

<div class="page">
  <div class="page-head"><p>{t('brand.intro')}</p></div>
  {#if error}<div class="callout crit" role="alert">{errorText(error)}</div>{/if}
  {#if form}
    <div class="cols">
      <form class="panel panel-body form" onsubmit={save}>
        <label class="field">
          <span>{t('brand.name')}</span>
          <input bind:value={form.name} maxlength="40" placeholder="SOVA" />
          <span class="hint">{t('brand.name_hint')}</span>
        </label>

        <div class="field">
          <span>{t('brand.logo')}</span>
          <div class="row">
            <label class="btn sm"><Upload size={14} aria-hidden="true" />{t('brand.logo_pick')}<input type="file" accept="image/png,image/jpeg,image/webp" onchange={pick} hidden /></label>
            {#if preview}<button type="button" class="btn sm" onclick={() => (logo = '')}><Trash2 size={14} aria-hidden="true" />{t('brand.logo_remove')}</button>{/if}
          </div>
          <span class="hint">{t('brand.logo_hint')}</span>
        </div>

        <label class="check">
          <input type="checkbox" bind:checked={form.custom} />
          <span>{t('brand.color_on')}</span>
        </label>
        {#if form.custom}
          <label class="field narrow">
            <span>{t('brand.color')}</span>
            <span class="color-row"><input type="color" bind:value={form.color} /><code>{form.color}</code></span>
          </label>
        {/if}

        <p class="muted small">{t('brand.agpl')}</p>
        <div class="row">
          <button class="btn primary" disabled={saving}>{t('save')}</button>
          <button type="button" class="btn" onclick={reset}>{t('brand.reset')}</button>
        </div>
      </form>

      <section class="panel panel-body">
        <h2 class="small muted">{t('brand.preview')}</h2>
        <div class="pv" style={form.custom ? brandStyle(form.color, theme.resolved === 'dark') : ''}>
          <div class="pv-side">
            {#if preview}<img src={preview} alt="" class="pv-logo" />{:else}<OwlMark size={30} />{/if}
            <strong>{form.name.trim() || 'SOVA'}</strong>
          </div>
          <button type="button" class="btn primary" tabindex="-1">{t('save')}</button>
          <a href="#top" onclick={(e) => e.preventDefault()}>{t('brand.preview_link')}</a>
        </div>
      </section>
    </div>
    {#if sup}
      <section class="panel">
        <div class="panel-head"><h2>{t('brand.code.title')}</h2></div>
        <div class="panel-body code">
          <p class="muted small">{t('brand.code.hint')} <a href="https://sovacp.pp.ua/services" target="_blank" rel="noopener noreferrer">{t('brand.code.services')}</a></p>
          <div class="row">
            <span>{t('brand.code.panel')}</span><code>{sup.panel}</code>
            <button type="button" class="btn sm" onclick={copyID}><Copy size={14} aria-hidden="true" />{t('copy')}</button>
          </div>
          {#if sup.active}
            <div class="row">
              <strong>{t('brand.code.active', { d: day(sup.until) })}</strong>
              <button type="button" class="btn sm" onclick={() => putCode('')} disabled={codeBusy}><Trash2 size={14} aria-hidden="true" />{t('brand.code.remove')}</button>
            </div>
          {:else if sup.problem}
            <div class="callout warn">{t('brand.code.err.' + sup.problem)}</div>
          {/if}
          <form class="row" onsubmit={(e) => { e.preventDefault(); putCode(code); }}>
            <input bind:value={code} aria-label={t('brand.code.enter')} placeholder={t('brand.code.enter')} autocomplete="off" spellcheck="false" required />
            <button class="btn" disabled={codeBusy || !code.trim()}>{t('brand.code.apply')}</button>
          </form>
          {#if codeError}<p class="error" role="alert">{codeError}</p>{/if}
        </div>
      </section>
    {/if}
    {#if mailPv}
      <section class="panel">
        <div class="panel-head">
          <h2>{t('brand.letters')}</h2>
          {#if mailPv.can_send}<button type="button" class="btn sm" onclick={sendTest} disabled={sending}><Send size={14} aria-hidden="true" />{t('brand.letter_send')}</button>{/if}
        </div>
        <div class="panel-body letter">
          <p class="muted small">{t('brand.letters_hint')}</p>
          <iframe sandbox="" srcdoc={mailPv.html} title={t('brand.letters')}></iframe>
        </div>
      </section>
    {/if}
  {/if}
</div>

<style>
  .code {
    display: grid;
    gap: 0.75rem;
  }
  .code p {
    margin: 0;
  }
  .code form.row {
    display: flex;
  }
  .code input {
    flex: 1 1 18rem;
    min-width: 0;
  }
  .letter p {
    margin: 0 0 0.75rem;
  }
  .letter iframe {
    display: block;
    width: 100%;
    height: 620px;
    border: 1px solid var(--line);
    border-radius: var(--r-md);
    background: #eef1f5;
  }
  .cols {
    display: grid;
    grid-template-columns: minmax(0, 1.3fr) minmax(0, 1fr);
    gap: 1rem;
    align-items: start;
  }
  @media (max-width: 860px) {
    .cols {
      grid-template-columns: 1fr;
    }
  }
  form {
    display: grid;
    gap: 1rem;
  }
  .color-row {
    display: flex;
    align-items: center;
    gap: 0.6rem;
  }
  .color-row input {
    width: 4rem;
    height: 2.4rem;
    padding: 0.15rem;
  }
  .row {
    display: flex;
    gap: 0.5rem;
    flex-wrap: wrap;
    align-items: center;
  }
  .pv {
    display: grid;
    gap: 1rem;
    justify-items: start;
    padding: 1rem;
    border: 1px solid var(--line);
    border-radius: var(--r-md);
    background: var(--surface-2);
  }
  .pv-side {
    display: flex;
    align-items: center;
    gap: 0.6rem;
    font-size: 1.1rem;
  }
  .pv-logo {
    height: 30px;
    max-width: 120px;
    object-fit: contain;
  }
  .pv a {
    color: var(--brand);
  }
</style>
