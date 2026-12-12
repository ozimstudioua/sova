<script>
  // Adding or changing a place for backups: the choice of what it is, a
  // sign-in for Dropbox and Google Drive, a form for the rest.
  import { onDestroy } from 'svelte';
  import { LoaderCircle, ExternalLink, Copy, ChevronRight, ArrowLeft } from '@lucide/svelte';
  import Dialog from './Dialog.svelte';
  import CloudLogo from './CloudLogo.svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { toast } from '../lib/toast.svelte.js';

  // cloud: which services are set up on this server. onapps: an
  // administrator may set them up (opens that form).
  let { cloud = {}, admin = false, onsaved, onapps } = $props();

  let store = $state(null);
  let flow = $state(null); // a sign-in under way
  let timer;
  onDestroy(() => clearTimeout(timer));

  const blank = { id: 0, name: '', type: '', host: '', port: 22, user: '', password: '', key: '', path: 'backups', endpoint: '', region: '', bucket: '', access_key: '', secret_key: '', prefix: '', path_style: false, error: '', busy: false, hostKey: '' };
  const isCloud = (ty) => ty === 'dropbox' || ty === 'gdrive';

  export function open(s, type = '') {
    store = s ? { ...blank, id: s.id, name: s.name, ...s.config, type: s.type } : { ...blank };
    flow = null;
    if (!s && type) pick(type);
  }
  function close() {
    clearTimeout(timer);
    store = null;
    flow = null;
  }

  function pick(type) {
    store.type = type;
    store.error = '';
    if (isCloud(type)) connect();
  }
  function back() {
    clearTimeout(timer);
    store = { ...blank };
    flow = null;
  }

  // ---- Dropbox and Google Drive
  async function connect() {
    clearTimeout(timer);
    flow = null;
    store.error = '';
    store.busy = true;
    const type = store.type;
    try {
      const f = await api.post('/backups/cloud/start', { type, storage_id: store.id || 0 });
      if (store?.type !== type) return;
      flow = { ...f, type, paste: '', opened: false };
      if (type === 'gdrive') timer = setTimeout(poll, f.interval * 1000);
    } catch (e) {
      if (store) store.error = errorText(e);
    } finally {
      if (store) store.busy = false;
    }
  }
  async function finish(code) {
    const f = flow;
    const res = await api.post('/backups/cloud/finish', { key: f.key, code });
    if (flow !== f) return true;
    if (res.pending) return false;
    close();
    toast(t('bk.cloud.connected', { a: res.account }));
    onsaved?.(res.id);
    return true;
  }
  async function poll() {
    const f = flow;
    try {
      if (!(await finish('')) && flow === f) timer = setTimeout(poll, f.interval * 1000);
    } catch (e) {
      if (flow !== f || !store) return;
      if (e.status === 0) {
        timer = setTimeout(poll, f.interval * 1000); // the network blinked
        return;
      }
      store.error = errorText(e);
      flow = null;
    }
  }
  async function paste(e) {
    e.preventDefault();
    store.busy = true;
    store.error = '';
    try {
      await finish(flow.paste.trim());
    } catch (err) {
      if (store) store.error = errorText(err);
      if (err.code !== 'cloud_code_wrong') flow = null;
    } finally {
      if (store) store.busy = false;
    }
  }
  function copyCode() {
    navigator.clipboard?.writeText(flow.code);
    toast(t('copied'));
  }

  // ---- the rest
  async function save(e, trust = '') {
    e?.preventDefault();
    store.busy = true;
    store.error = '';
    const c = store;
    const config = isCloud(c.type)
      ? { type: c.type }
      : c.type === 'sftp'
        ? { type: 'sftp', host: c.host.trim(), port: Number(c.port) || 22, user: c.user.trim(), password: c.password, key: c.key, path: (c.path || '').trim() }
        : { type: 's3', endpoint: c.endpoint.trim(), region: c.region.trim(), bucket: c.bucket.trim(), access_key: c.access_key.trim(), secret_key: c.secret_key, prefix: c.prefix.trim(), path_style: c.path_style };
    const body = { name: c.name.trim(), config };
    if (trust) body.trust_host_key = trust;
    try {
      const res = c.id ? await api.put('/backups/storages/' + c.id, body) : await api.post('/backups/storages', body);
      close();
      toast(t('bk.storage_ok'));
      onsaved?.(res.id);
    } catch (err) {
      if (!store) return;
      if (err.code === 'host_key_unknown') store.hostKey = err.message || '';
      else store.error = errorText(err);
    } finally {
      if (store) store.busy = false;
    }
  }

  const kinds = ['gdrive', 'dropbox', 's3', 'sftp'];
</script>

<Dialog open={!!store} onclose={close} title={store?.id ? t('bk.storage_edit') : t('bk.storage_add')}>
  {#if store}
    {#if !store.type}
      <ul class="kinds">
        {#each kinds as k}
          {@const off = isCloud(k) && !cloud[k]}
          <li>
            <button type="button" class="kind" disabled={off && !admin} onclick={() => (off ? (close(), onapps?.()) : pick(k))}>
              <CloudLogo type={k} size={26} />
              <span class="what">
                <strong>{t('bk.type.' + k)}</strong>
                <span class="muted small">{off ? t(admin ? 'bk.cloud.off_admin' : 'bk.cloud.off') : t('bk.about.' + k)}</span>
              </span>
              <ChevronRight size={18} aria-hidden="true" />
            </button>
          </li>
        {/each}
      </ul>
    {:else if store.hostKey}
      <div class="form">
        <p>{t('bk.host_key_text', { h: store.host })}</p>
        <code class="hk">{store.hostKey}</code>
        <p class="muted small">{t('bk.host_key_hint')}</p>
      </div>
    {:else if isCloud(store.type) && (flow || !store.id)}
      <div class="form">
        {#if store.busy && !flow}
          <p class="wait"><LoaderCircle size={16} class="spin" aria-hidden="true" />{t('loading')}</p>
        {:else if flow?.type === 'gdrive'}
          <ol class="steps">
            <li>
              <p>{t('bk.cloud.g1')}</p>
              <div class="code"><code>{flow.code}</code><button type="button" class="btn sm" onclick={copyCode}><Copy size={14} aria-hidden="true" />{t('copy')}</button></div>
            </li>
            <li>
              <p>{t('bk.cloud.g2')}</p>
              <a class="btn primary" href={flow.url} target="_blank" rel="noopener noreferrer"><ExternalLink size={16} aria-hidden="true" />{t('bk.cloud.open_google')}</a>
            </li>
            <li><p>{t('bk.cloud.g3')}</p></li>
          </ol>
          <p class="wait muted small" role="status"><LoaderCircle size={15} class="spin" aria-hidden="true" />{t('bk.cloud.waiting')}</p>
        {:else if flow?.type === 'dropbox'}
          <ol class="steps">
            <li>
              <p>{t('bk.cloud.d1')}</p>
              <a class="btn primary" href={flow.url} target="_blank" rel="noopener noreferrer"><ExternalLink size={16} aria-hidden="true" />{t('bk.cloud.open_dropbox')}</a>
            </li>
            <li>
              <form id="code-form" onsubmit={paste}>
                <label class="field"><span>{t('bk.cloud.d2')}</span><input bind:value={flow.paste} required autocomplete="off" spellcheck="false" autocapitalize="none" /></label>
              </form>
            </li>
          </ol>
        {/if}
        {#if store.error}<p class="error" role="alert">{store.error}</p>{/if}
        <p class="muted small">{t('bk.cloud.privacy')}</p>
      </div>
    {:else}
      <form id="store-form" class="form" onsubmit={save}>
        {#if !store.id}<p class="muted small">{t('bk.about.' + store.type)} {t('bk.need.' + store.type)}</p>{/if}
        <label class="field"><span>{t('bk.storage_name')}</span><input bind:value={store.name} required maxlength="80" /></label>
        {#if isCloud(store.type)}
          <div class="acct">
            <CloudLogo type={store.type} size={22} />
            <span>{store.account}</span>
            <button type="button" class="btn sm" onclick={connect} disabled={store.busy || !cloud[store.type]}>{t('bk.cloud.again')}</button>
          </div>
        {:else if store.type === 'sftp'}
          <div class="grid2">
            <label class="field"><span>{t('db.host')}</span><input bind:value={store.host} required spellcheck="false" autocapitalize="none" placeholder="backup.example.com" /></label>
            <label class="field"><span>{t('db.port')}</span><input type="number" min="1" max="65535" bind:value={store.port} /></label>
            <label class="field"><span>{t('db.user')}</span><input bind:value={store.user} required spellcheck="false" autocapitalize="none" /></label>
            <label class="field"><span>{t('bk.folder')}</span><input bind:value={store.path} spellcheck="false" autocapitalize="none" placeholder="backups" /></label>
          </div>
          <label class="field"><span>{t('db.password')}</span><input type="password" bind:value={store.password} autocomplete="new-password" /></label>
          <label class="field">
            <span>{t('bk.private_key')}</span>
            <textarea rows="3" bind:value={store.key} spellcheck="false" placeholder="-----BEGIN OPENSSH PRIVATE KEY-----"></textarea>
            <span class="hint">{t('bk.key_hint')}</span>
          </label>
        {:else}
          <label class="field">
            <span>{t('bk.s3.endpoint')}</span>
            <input bind:value={store.endpoint} spellcheck="false" autocapitalize="none" placeholder="https://s3.eu-central-003.backblazeb2.com" />
            <span class="hint">{t('bk.endpoint_hint')}</span>
            {#if store.endpoint.trim().toLowerCase().startsWith('http://')}<span class="warn small block">{t('bk.endpoint_http')}</span>{/if}
          </label>
          <div class="grid2">
            <label class="field"><span>{t('bk.s3.bucket')}</span><input bind:value={store.bucket} required spellcheck="false" autocapitalize="none" /></label>
            <label class="field"><span>{t('bk.region')}</span><input bind:value={store.region} spellcheck="false" autocapitalize="none" placeholder="us-east-1" /></label>
            <label class="field"><span>{t('bk.s3.access')}</span><input bind:value={store.access_key} required spellcheck="false" autocapitalize="none" /></label>
            <label class="field"><span>{t('bk.s3.secret')}</span><input type="password" bind:value={store.secret_key} required autocomplete="new-password" /></label>
          </div>
          <label class="field"><span>{t('bk.folder')}</span><input bind:value={store.prefix} spellcheck="false" autocapitalize="none" placeholder="server1" /></label>
          <label class="check"><input type="checkbox" bind:checked={store.path_style} /><span>{t('bk.path_style')}</span></label>
        {/if}
        {#if !isCloud(store.type)}<p class="muted small">{t('bk.secrets_note')}</p>{/if}
        {#if store.error}<p class="error" role="alert">{store.error}</p>{/if}
      </form>
    {/if}
  {/if}
  {#snippet actions()}
    {#if store?.hostKey}
      <button class="btn" onclick={() => (store.hostKey = '')}>{t('cancel')}</button>
      <button class="btn primary" disabled={store.busy} onclick={() => save(null, store.hostKey)}>{t('bk.trust')}</button>
    {:else}
      {#if store?.type && !store.id}
        <button class="btn ghost" onclick={back}><ArrowLeft size={15} aria-hidden="true" />{t('bk.other_kind')}</button>
      {/if}
      <button class="btn" onclick={close}>{t('cancel')}</button>
      {#if store?.type && isCloud(store.type) && (flow || !store.id)}
        {#if flow?.type === 'dropbox'}
          <button class="btn primary" form="code-form" disabled={store.busy}>{#if store.busy}<LoaderCircle size={15} class="spin" aria-hidden="true" />{/if}{t('bk.cloud.connect')}</button>
        {:else if !flow && !store.busy}
          <button class="btn primary" onclick={connect}>{t('bk.cloud.retry')}</button>
        {/if}
      {:else if store?.type}
        <button class="btn primary" form="store-form" disabled={store.busy}>{#if store.busy}<LoaderCircle size={15} class="spin" aria-hidden="true" />{/if}{t('bk.check_save')}</button>
      {/if}
    {/if}
  {/snippet}
</Dialog>

<style>
  .kinds {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: 0.5rem;
  }
  .kind {
    width: 100%;
    display: flex;
    align-items: center;
    gap: 0.9rem;
    padding: 0.8rem 0.9rem;
    border: 1px solid var(--line);
    border-radius: 12px;
    background: var(--surface);
    color: var(--ink);
    font: inherit;
    text-align: left;
    cursor: pointer;
  }
  .kind:hover:not(:disabled) {
    border-color: var(--brand);
  }
  .kind:disabled {
    cursor: default;
    opacity: 0.6;
  }
  .kind > :global(svg) {
    flex: none;
  }
  .what {
    flex: 1;
    min-width: 0;
    display: grid;
    gap: 0.15rem;
  }
  .form {
    display: grid;
    gap: 1rem;
  }
  .form p {
    margin: 0;
  }
  .steps {
    margin: 0;
    padding-left: 1.3rem;
    display: grid;
    gap: 1.1rem;
  }
  .steps p {
    margin: 0 0 0.5rem;
  }
  .steps li:last-child p {
    margin: 0;
  }
  .code {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.7rem;
  }
  .code code {
    font-size: 1.4rem;
    font-weight: 700;
    letter-spacing: 0.06em;
    padding: 0.4rem 0.8rem;
    border-radius: 8px;
    background: var(--surface-2);
    user-select: all;
  }
  .wait {
    display: flex;
    align-items: center;
    gap: 0.5rem;
  }
  .acct {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.7rem;
    overflow-wrap: anywhere;
  }
  .acct span {
    flex: 1;
    min-width: 8rem;
  }
  .grid2 {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 1rem;
  }
  .check {
    display: flex;
    gap: 0.6rem;
    align-items: center;
    cursor: pointer;
  }
  .check input {
    width: 18px;
    height: 18px;
    min-height: 18px;
    accent-color: var(--brand);
  }
  .warn {
    color: var(--warn-text);
  }
  .block {
    display: block;
  }
  .error {
    color: var(--crit-text);
    font-size: 0.875rem;
  }
  .hk {
    font-family: ui-monospace, 'SF Mono', Menlo, Consolas, monospace;
    font-size: 0.75rem;
    overflow-wrap: anywhere;
    padding: 0.6rem;
    background: var(--surface-2);
    border-radius: 8px;
  }
  @media (max-width: 720px) {
    .grid2 {
      grid-template-columns: minmax(0, 1fr);
    }
  }
</style>
