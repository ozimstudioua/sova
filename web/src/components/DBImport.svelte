<script>
  // Importing an SQL dump into one database: from this computer or from a
  // file on the server, with its progress and how it ended.
  import { untrack } from 'svelte';
  import { ArrowUp, FileText, Folder, LoaderCircle, Upload } from '@lucide/svelte';
  import Dialog from './Dialog.svelte';
  import { confirmAction } from './Confirm.svelte';
  import { api } from '../lib/api.js';
  import { bytes, dateTime } from '../lib/format.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { uploads, start, resume, stop } from '../lib/dbimport.svelte.js';

  let { db, onclose, onchange } = $props();

  const id = $derived(db?.id);
  const up = $derived(id && uploads[id]);
  let last = $state(null);
  let loaded = $state(false);
  const going = $derived(last?.status === 'queued' || last?.status === 'running');

  let from = $state('computer');
  let file = $state(null);
  let empty = $state(false);
  let error = $state('');
  let busy = $state(false);
  let dragging = $state(false);
  let input = $state();

  async function refresh(of = id) {
    try {
      const was = going;
      const x = (await api.get(`/databases/${of}/import`)).import;
      if (of !== id) return;
      last = x;
      loaded = true;
      if (was && !going) onchange?.();
    } catch {
      // The panel may be restarting: the next time tells.
    }
  }
  $effect(() => {
    if (!id) return;
    last = file = null;
    loaded = empty = false;
    error = '';
    from = 'computer';
    untrack(() => refresh());
  });
  $effect(() => {
    if (!id || !(going || up)) return;
    const timer = setInterval(() => !document.hidden && refresh(), 1500);
    return () => clearInterval(timer);
  });
  // The upload has ended and the import is in the queue.
  let had = false;
  $effect(() => {
    if (had && !up && id) untrack(() => refresh()).then(() => onchange?.());
    had = !!up;
  });

  // ---- a file on the server ----
  let owners = $state(null);
  let owner = $state('');
  let cwd = $state('.');
  let list = $state([]);
  let picked = $state('');
  const join = (a, b) => (a === '.' ? b : a + '/' + b);
  const dumps = /\.(sql|dump|backup|gz|bz2|zip)$/i;
  async function openServer() {
    from = 'server';
    if (owners) return;
    try {
      owners = await api.get('/files');
      owner = owners[0]?.name || '';
      if (owner) browse('.');
    } catch (e) {
      error = errorText(e);
    }
  }
  async function browse(path) {
    picked = error = '';
    try {
      const r = await api.get(`/files/${encodeURIComponent(owner)}/list?path=${encodeURIComponent(path)}`);
      cwd = r.path;
      list = (r.entries || [])
        .filter((e) => (e.type === 'dir' && e.name !== '.trash') || (e.type === 'file' && dumps.test(e.name)))
        .sort((a, b) => (a.type === b.type ? a.name.localeCompare(b.name) : a.type === 'dir' ? -1 : 1));
    } catch (e) {
      error = errorText(e);
    }
  }

  // ---- go ----
  async function sure() {
    return !empty || !db.size || confirmAction(t('dbi.empty_confirm', { n: db.name }), t('dbi.start'), true);
  }
  async function go(body) {
    if (busy || !(await sure())) return;
    busy = true;
    error = '';
    try {
      if (body) await api.post(`/databases/${id}/import`, { ...body, empty });
      else if (from === 'computer') await start(id, file, empty);
      else await api.post(`/databases/${id}/import`, { owner, path: picked, empty });
      file = null;
      await refresh();
      onchange?.();
    } catch (e) {
      error = errorText(e);
    } finally {
      busy = false;
    }
  }
  async function cancel() {
    if (!(await confirmAction(t('dbi.cancel_confirm', { n: db.name }), t('dbi.cancel'), true))) return;
    try {
      await api.del(`/databases/${id}/import`);
      refresh();
    } catch (e) {
      error = errorText(e);
    }
  }
  const pct = (a, b) => (b > 0 ? Math.min(100, Math.floor((a / b) * 100)) : null);
  const bar = $derived(
    up
      ? { title: up.waiting ? t('dbi.waiting') : t('dbi.uploading'), done: up.sent, total: up.size }
      : going
        ? { title: t('dbi.phase.' + (last.status === 'queued' ? 'queued' : last.phase || 'check')), done: last.done, total: last.total }
        : null
  );
  const ready = $derived(from === 'computer' ? !!file : !!picked);
  const reason = $derived(last?.code ? t('err.dbimport_' + last.code) : last?.error);
</script>

<Dialog open={!!db} onclose={onclose} title={t('dbi.title', { n: db?.name || '' })}>
  {#if db && bar}
    <div class="go" aria-live="polite">
      <p class="now">{#if !up?.paused}<LoaderCircle size={16} class="spin" aria-hidden="true" />{/if}{up?.paused ? t('dbi.paused') : bar.title}</p>
      <p class="muted small fname">{up?.name || last?.file}</p>
      <progress max="100" value={pct(bar.done, bar.total) ?? undefined} aria-label={bar.title}></progress>
      {#if bar.total > 0}<p class="muted small num">{bytes(Math.min(bar.done, bar.total))} / {bytes(bar.total)} · {pct(bar.done, bar.total)}%</p>{/if}
      {#if up?.error}<p class="error" role="alert">{errorText(up.error)}</p>{/if}
      <p class="muted small">{up ? t('dbi.keep_tab') : t('dbi.may_close')}</p>
    </div>
    {#if error}<p class="error" role="alert">{error}</p>{/if}
  {:else if db && loaded}
    {#if last?.status === 'failed'}
      <div class="callout crit" role="alert">
        <div>
          <strong>{t('dbi.failed')}</strong> {reason}
          {#if last.code === 'exists'}<code class="raw">{last.error}</code>{/if}
        </div>
      </div>
    {:else if last?.status === 'done'}
      <div class="callout">{t('dbi.done', { f: last.file, d: dateTime(last.at) })}</div>
    {/if}

    <div class="seg" role="radiogroup" aria-label={t('dbi.from')}>
      <label class:on={from === 'computer'}><input type="radio" name="dbi-from" checked={from === 'computer'} onchange={() => (from = 'computer')} />{t('dbi.computer')}</label>
      <label class:on={from === 'server'}><input type="radio" name="dbi-from" checked={from === 'server'} onchange={openServer} />{t('dbi.server')}</label>
    </div>

    {#if from === 'computer'}
      <button
        type="button"
        class="drop"
        class:dragging
        onclick={() => input.click()}
        ondragover={(e) => (e.preventDefault(), (dragging = true))}
        ondragleave={() => (dragging = false)}
        ondrop={(e) => (e.preventDefault(), (dragging = false), (file = e.dataTransfer.files[0] || file))}
      >
        <Upload size={20} aria-hidden="true" />
        {#if file}<span class="fname">{file.name} · {bytes(file.size)}</span>{:else}<span>{t('dbi.choose')}</span>{/if}
      </button>
      <input type="file" accept=".sql,.gz,.bz2,.zip,.dump,.backup" bind:this={input} hidden onchange={(e) => ((file = e.target.files[0] || file), (e.target.value = ''))} />
    {:else if owners && !owners.length}
      <p class="muted">{t('dbi.no_files')}</p>
    {:else if owners}
      {#if owners.length > 1}
        <label class="field">
          <span>{t('files.owner')}</span>
          <select bind:value={owner} onchange={() => browse('.')}>
            {#each owners as o}<option value={o.name}>{o.name}{o.sites.length ? ` (${o.sites.join(', ')})` : ''}</option>{/each}
          </select>
        </label>
      {/if}
      <div class="files">
        <p class="small path">
          {#if cwd !== '.'}<button type="button" class="btn sm ghost icon" onclick={() => browse(cwd.split('/').slice(0, -1).join('/') || '.')} aria-label={t('dbi.up')} title={t('dbi.up')}><ArrowUp size={15} aria-hidden="true" /></button>{/if}
          <code>/{cwd === '.' ? '' : cwd}</code>
        </p>
        <ul>
          {#each list as e (e.name)}
            <li>
              {#if e.type === 'dir'}
                <button type="button" onclick={() => browse(join(cwd, e.name))}><Folder size={15} aria-hidden="true" /><span>{e.name}</span></button>
              {:else}
                <button type="button" class:on={picked === join(cwd, e.name)} aria-pressed={picked === join(cwd, e.name)} onclick={() => (picked = join(cwd, e.name))}><FileText size={15} aria-hidden="true" /><span>{e.name}</span><span class="muted small num">{bytes(e.size)}</span></button>
              {/if}
            </li>
          {:else}
            <li class="muted small none">{t('dbi.none')}</li>
          {/each}
        </ul>
      </div>
    {/if}

    <label class="check"><input type="checkbox" bind:checked={empty} /><span>{t('dbi.empty')}<span class="hint">{t('dbi.empty_hint')}</span></span></label>
    <p class="muted small">{t('dbi.formats')} {t('dbi.safe')}</p>
    {#if error}<p class="error" role="alert">{error}</p>{/if}
  {:else if db}
    <p class="muted">{t('loading')}</p>
  {/if}
  {#snippet actions()}
    {#if up}
      <button class="btn danger" onclick={() => stop(id)}>{t('dbi.stop')}</button>
      {#if up.paused}<button class="btn primary" onclick={() => resume(id)}>{t('dbi.resume')}</button>{/if}
    {:else if going}
      <button class="btn danger" onclick={cancel} disabled={last.phase === 'undo'}>{t('dbi.cancel')}</button>
    {/if}
    <button class="btn" onclick={onclose}>{t('close')}</button>
    {#if loaded && !bar}
      {#if last?.token && !ready}
        <button class="btn primary" onclick={() => go({ token: last.token, size: last.received, name: last.file })} disabled={busy}>{t('dbi.again')}</button>
      {:else}
        <button class="btn primary" onclick={() => go()} disabled={busy || !ready}>{t('dbi.start')}</button>
      {/if}
    {/if}
  {/snippet}
</Dialog>

<style>
  .go {
    display: grid;
    gap: 0.5rem;
  }
  .go p {
    margin: 0;
  }
  .now {
    display: flex;
    gap: 0.5rem;
    align-items: center;
    font-weight: 600;
  }
  .now :global(.spin) {
    animation: spin 1s linear infinite;
  }
  @keyframes spin {
    to {
      transform: rotate(360deg);
    }
  }
  progress {
    width: 100%;
    accent-color: var(--brand);
  }
  .fname,
  .raw {
    overflow-wrap: anywhere;
  }
  .raw {
    display: block;
    margin-top: 0.4rem;
    font-size: 0.8125rem;
  }
  .drop {
    display: flex;
    gap: 0.7rem;
    align-items: center;
    justify-content: center;
    width: 100%;
    padding: 1.4rem 1rem;
    border: 2px dashed var(--line);
    border-radius: 10px;
    background: var(--surface-2);
    color: var(--ink-2);
    font: inherit;
    cursor: pointer;
  }
  .drop:hover,
  .drop.dragging {
    border-color: var(--brand);
    color: var(--ink);
  }
  .files {
    border: 1px solid var(--line);
    border-radius: 10px;
  }
  .path {
    display: flex;
    align-items: center;
    gap: 0.4rem;
    margin: 0;
    padding: 0.4rem 0.7rem;
    border-bottom: 1px solid var(--line);
    overflow-wrap: anywhere;
  }
  .files ul {
    list-style: none;
    margin: 0;
    padding: 0.3rem;
    max-height: 14rem;
    overflow-y: auto;
  }
  .files li button {
    display: flex;
    gap: 0.5rem;
    align-items: center;
    width: 100%;
    padding: 0.4rem 0.5rem;
    border: 0;
    border-radius: 7px;
    background: none;
    color: var(--ink);
    font: inherit;
    text-align: left;
    cursor: pointer;
  }
  .files li button span:first-of-type {
    flex: 1;
    min-width: 0;
    overflow-wrap: anywhere;
  }
  .files li button:hover {
    background: var(--surface-2);
  }
  .files li button.on {
    background: var(--brand);
    color: #fff;
  }
  .files li button.on .muted {
    color: inherit;
  }
  .none {
    padding: 0.5rem;
  }
  .check {
    display: flex;
    gap: 0.6rem;
    align-items: flex-start;
  }
  .check .hint {
    display: block;
    color: var(--ink-2);
    font-size: 0.8125rem;
  }
  .seg {
    display: inline-flex;
    border: 1px solid var(--line);
    border-radius: 10px;
    padding: 3px;
    gap: 3px;
    justify-self: start;
  }
  .seg label {
    padding: 0.4rem 0.9rem;
    border-radius: 7px;
    cursor: pointer;
    font-weight: 500;
    color: var(--ink-2);
  }
  .seg label.on {
    background: var(--brand);
    color: #fff;
  }
  .seg label:has(input:focus-visible) {
    outline: 2px solid var(--focus, var(--brand));
    outline-offset: 2px;
  }
  .seg input {
    position: absolute;
    opacity: 0;
    pointer-events: none;
  }
  .error {
    color: var(--crit-text);
    font-size: 0.875rem;
    margin: 0;
  }
</style>
