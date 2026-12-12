<script>
  // The administrator registers one app at Dropbox and one at Google;
  // everyone on this server then connects their own account through it.
  import { LoaderCircle, ExternalLink } from '@lucide/svelte';
  import Dialog from './Dialog.svelte';
  import CloudLogo from './CloudLogo.svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { toast } from '../lib/toast.svelte.js';

  let { onsaved } = $props();
  let form = $state(null);
  export function open(apps) {
    form = { ...apps, had: { dropbox: !!apps.dropbox_key, gdrive: !!apps.google_id }, error: '', busy: false };
  }
  async function save(e) {
    e.preventDefault();
    form.busy = true;
    form.error = '';
    try {
      await api.put('/backups/cloud/apps', { dropbox_key: form.dropbox_key.trim(), google_id: form.google_id.trim(), google_secret: form.google_secret.trim() });
      // A service turned on just now: the next step is to connect an account.
      const fresh = (!form.had.dropbox && !!form.dropbox_key.trim()) || (!form.had.gdrive && !!form.google_id.trim());
      form = null;
      toast(fresh ? t('bk.apps.saved_next') : t('saved'), 'ok', fresh ? 7000 : undefined);
      onsaved?.(fresh);
    } catch (err) {
      form.error = errorText(err);
    } finally {
      if (form) form.busy = false;
    }
  }
</script>

<Dialog open={!!form} onclose={() => (form = null)} title={t('bk.apps.title')} wide>
  {#if form}
    <form id="apps-form" onsubmit={save}>
      <p class="muted">{t('bk.apps.intro')}</p>
      <section>
        <h3><CloudLogo type="gdrive" size={20} />Google Drive</h3>
        <ol>
          <li>{t('bk.apps.g1')} <a href="https://console.cloud.google.com/projectcreate" target="_blank" rel="noopener noreferrer">console.cloud.google.com<ExternalLink size={13} aria-hidden="true" /></a></li>
          <li>{t('bk.apps.g2')} <a href="https://console.cloud.google.com/apis/library/drive.googleapis.com" target="_blank" rel="noopener noreferrer">Google Drive API<ExternalLink size={13} aria-hidden="true" /></a></li>
          <li>{t('bk.apps.g3')}</li>
          <li><strong>{t('bk.apps.g4')}</strong></li>
          <li>{t('bk.apps.g5')}</li>
        </ol>
        <div class="two">
          <label class="field"><span>Client ID</span><input bind:value={form.google_id} spellcheck="false" autocapitalize="none" autocomplete="off" placeholder="….apps.googleusercontent.com" /></label>
          <label class="field"><span>Client secret</span><input type="password" bind:value={form.google_secret} autocomplete="new-password" /></label>
        </div>
      </section>
      <section>
        <h3><CloudLogo type="dropbox" size={20} />Dropbox</h3>
        <ol>
          <li>{t('bk.apps.d1')} <a href="https://www.dropbox.com/developers/apps/create" target="_blank" rel="noopener noreferrer">dropbox.com/developers<ExternalLink size={13} aria-hidden="true" /></a></li>
          <li>{t('bk.apps.d2')}</li>
          <li>{t('bk.apps.d3')}</li>
          <li>{t('bk.apps.d4')}</li>
        </ol>
        <label class="field"><span>App key</span><input bind:value={form.dropbox_key} spellcheck="false" autocapitalize="none" autocomplete="off" /></label>
      </section>
      {#if form.error}<p class="error" role="alert">{form.error}</p>{/if}
    </form>
  {/if}
  {#snippet actions()}
    <button class="btn" onclick={() => (form = null)}>{t('cancel')}</button>
    <button class="btn primary" form="apps-form" disabled={form?.busy}>{#if form?.busy}<LoaderCircle size={15} class="spin" aria-hidden="true" />{/if}{t('save')}</button>
  {/snippet}
</Dialog>

<style>
  form,
  section {
    display: grid;
    gap: 1rem;
  }
  p {
    margin: 0;
  }
  section {
    border-top: 1px solid var(--line);
    padding-top: 1rem;
  }
  h3 {
    display: flex;
    align-items: center;
    gap: 0.6rem;
    margin: 0;
    font-size: 1rem;
  }
  ol {
    margin: 0;
    padding-left: 1.3rem;
    display: grid;
    gap: 0.4rem;
    overflow-wrap: anywhere;
  }
  a :global(svg) {
    margin-left: 0.2rem;
    vertical-align: -1px;
  }
  .two {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 1rem;
  }
  .error {
    color: var(--crit-text);
  }
  @media (max-width: 720px) {
    .two {
      grid-template-columns: minmax(0, 1fr);
    }
  }
</style>
