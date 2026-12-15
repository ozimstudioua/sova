<script>
  import {
    ChartPie, Folder, File, FileText, FileArchive, Link2, Upload, FolderPlus, FilePlus, Download, Pencil, Trash2, Copy,
    Scissors, ClipboardPaste, Archive, PackageOpen, KeyRound, ChevronRight, House, RefreshCw, Lock,
  } from '@lucide/svelte';
  import Dialog from '../components/Dialog.svelte';
  import Creds from '../components/Creds.svelte';
  import { confirmAction } from '../components/Confirm.svelte';
  import { api } from '../lib/api.js';
  import { begin } from '../lib/activity.svelte.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { route, navigate, link } from '../lib/router.svelte.js';
  import { session } from '../lib/session.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import { bytes, dateTime } from '../lib/format.js';
  import { keepText } from '../lib/trash.js';

  const isAdmin = $derived(session.user?.role === 'admin');

  let owners = $state(null);
  let owner = $state('');
  let cwd = $state('www');
  let entries = $state([]);
  let base = $state('');
  let loading = $state(false);
  let error = $state(null);
  let selected = $state(new Set());
  let clip = $state(null); // { owner, paths, cut }
  // What the table shows: actions work there, even if the URL moved on.
  let shown = $state({ owner: '', cwd: 'www' });
  let loadSeq = 0;

  const join = (a, b) => (a === '.' || a === '' ? b : `${a}/${b}`);
  const parent = (p) => (p.includes('/') ? p.slice(0, p.lastIndexOf('/')) : '.');

  // The folders of a site somebody shared; undefined: all of the owner's.
  const rootsOf = (o) => owners?.find((x) => x.name === o)?.roots;
  const home = (o) => rootsOf(o)?.[0] || 'www';
  const roots = $derived(rootsOf(owner));
  // State lives in the URL: /files?owner=x&path=www/site
  function syncFromURL() {
    const q = new URLSearchParams(location.search);
    owner = q.get('owner') || owner || owners?.[0]?.name || '';
    cwd = q.get('path') || home(owner);
  }
  function go(path, o = owner) {
    navigate(`/files?owner=${encodeURIComponent(o)}&path=${encodeURIComponent(path)}`);
  }

  api
    .get('/files')
    .then((o) => {
      owners = o;
      syncFromURL();
    })
    .catch((e) => (error = e));

  $effect(() => {
    route.path;
    route.search;
    if (owners) {
      syncFromURL();
      load();
    }
  });

  async function load() {
    if (!owner) return;
    const seq = ++loadSeq;
    const at = { owner, cwd };
    loading = true;
    try {
      const r = await api.get(`/files/${encodeURIComponent(at.owner)}/list?path=${encodeURIComponent(at.cwd)}`);
      if (seq !== loadSeq) return; // a later listing was asked for
      entries = r.entries;
      base = r.base;
      shown = at;
      error = null;
    } catch (e) {
      if (seq !== loadSeq) return;
      error = e;
      entries = [];
      shown = at;
    } finally {
      if (seq === loadSeq) {
        loading = false;
        selected = new Set();
      }
    }
  }

  const at = $derived(roots?.find((x) => cwd === x || cwd.startsWith(x + '/')));
  const crumbs = $derived(cwd === '.' ? [] : cwd.split('/').map((name, i, all) => ({ name, path: all.slice(0, i + 1).join('/') })).filter((c) => !at || c.path.length > at.length));
  const allChecked = $derived(entries.length > 0 && selected.size === entries.length);
  function toggleAll() {
    selected = allChecked ? new Set() : new Set(entries.map((e) => e.name));
  }
  function toggle(name) {
    const s = new Set(selected);
    s.has(name) ? s.delete(name) : s.add(name);
    selected = s;
  }
  const isArchive = (n) => /\.(zip|tar|tgz|tar\.gz|gz)$/i.test(n);
  const isText = (e) => e.type === 'file' && e.size <= 2 * 1024 * 1024 && !/\.(png|jpe?g|gif|webp|ico|zip|gz|tgz|tar|pdf|woff2?|ttf|mp4|mp3|bin|so|exe)$/i.test(e.name);
  function icon(e) {
    if (e.type === 'dir') return Folder;
    if (e.type === 'link') return Link2;
    if (isArchive(e.name)) return FileArchive;
    if (isText(e)) return FileText;
    return File;
  }

  async function op(body, okText, o = shown.owner) {
    try {
      const r = await api.post(`/files/${encodeURIComponent(o)}/op`, body);
      if (okText) toast(okText);
      await load();
      return r;
    } catch (e) {
      toast(errorText(e), 'error');
      return null;
    }
  }

  function open(e) {
    if (e.type === 'dir') go(join(shown.cwd, e.name), shown.owner);
    else if (isText(e)) edit(join(shown.cwd, e.name));
    else download(e);
  }
  function download(e) {
    const a = document.createElement('a');
    a.href = `/api/files/${encodeURIComponent(shown.owner)}/download?path=${encodeURIComponent(join(shown.cwd, e.name))}`;
    a.download = e.name;
    a.click();
  }

  // ---- name prompt: new folder, new file, rename, compress ----
  let ask = $state(null); // { kind, value, entry }
  let askError = $state('');
  function prompt(kind, value = '', entry = null) {
    ask = { at: shown, names: [...selected], kind, value, entry };
    askError = '';
  }
  async function submitAsk(ev) {
    ev.preventDefault();
    const name = ask.value.trim();
    if (!name || name.includes('/') || name === '.' || name === '..') {
      askError = t('files.bad_name');
      return;
    }
    const { owner: o, cwd: c } = ask.at;
    const p = join(c, name);
    const url = `/files/${encodeURIComponent(o)}`;
    try {
      if (ask.kind === 'folder') await api.post(`${url}/op`, { op: 'mkdir', path: p });
      else if (ask.kind === 'file') {
        await api.put(`${url}/write`, { path: p, content: '', create: true });
      } else if (ask.kind === 'rename') await api.post(`${url}/op`, { op: 'rename', path: join(c, ask.entry.name), to: p });
      else if (ask.kind === 'compress') await api.post(`${url}/op`, { op: 'compress', paths: ask.names.map((n) => join(c, n)), to: p });
      const kind = ask.kind;
      ask = null;
      await load();
      if (kind === 'file') edit(p, o);
    } catch (e) {
      askError = errorText(e);
    }
  }

  async function remove(names) {
    if (!names.length) return;
    const { owner: o, cwd: c } = shown;
    const text = names.length === 1 ? t('files.delete_one', { n: names[0] }) : t('files.delete_many', { n: names.length });
    del = { text, paths: names.map((n) => join(c, n)), owner: o, forever: false, hours: 0 };
    if (rootsOf(o)) return; // to the owner's trash
    try {
      const { hours } = await api.get('/trash');
      if (del) del.hours = hours;
    } catch {
      /* the server decides anyway */
    }
  }
  let del = $state(null); // what is about to be deleted
  async function removeNow() {
    const { paths, owner: o, forever } = del;
    del = null;
    const r = await op({ op: 'delete', paths, forever }, '', o);
    if (r) toast(t(r.purge_at ? 'files.trashed' : 'files.deleted'));
  }

  function copyCut(cut) {
    clip = { owner: shown.owner, paths: [...selected].map((n) => join(shown.cwd, n)), cut };
    toast(t(cut ? 'files.cut_done' : 'files.copy_done', { n: clip.paths.length }));
    selected = new Set();
  }
  async function paste() {
    const { owner: o, cwd: c } = shown;
    if (!clip || clip.owner !== o) return;
    for (const p of clip.paths) {
      const name = p.split('/').pop();
      let to = join(c, name);
      if (!clip.cut && entries.some((e) => e.name === name)) to = join(c, name.replace(/(\.[^.]*)?$/, ' copy$1'));
      if (clip.cut && parent(p) === c) continue;
      const r = await op({ op: clip.cut ? 'rename' : 'copy', path: p, to });
      if (!r) break;
    }
    if (clip.cut) clip = null;
  }

  async function extract(e) {
    const dest = join(shown.cwd, e.name.replace(/\.(zip|tar\.gz|tgz|tar|gz)$/i, ''));
    const r = await op({ op: 'extract', path: join(shown.cwd, e.name), to: dest });
    if (!r) return;
    if (r.skipped > 0) toast(t('files.extracted_skipped', { n: r.skipped }), 'warn', 8000);
    else toast(t('files.extracted'));
  }

  // ---- permissions ----
  let perm = $state(null);
  // One entry, or (e = null) everything selected.
  function openPerm(e) {
    const names = e ? [e.name] : [...selected];
    const first = e || entries.find((x) => x.name === names[0]);
    perm = { at: shown, names, bits: parseInt(first?.mode || '644', 8), recursive: false, dir: names.some((n) => entries.find((x) => x.name === n)?.type === 'dir') };
  }
  const bitsLabel = ['r', 'w', 'x'];
  async function savePerm(ev) {
    ev.preventDefault();
    const mode = '0' + perm.bits.toString(8).padStart(3, '0');
    const r = await op({ op: 'chmod', paths: perm.names.map((n) => join(perm.at.cwd, n)), mode, recursive: perm.recursive }, t('saved'), perm.at.owner);
    if (r) perm = null;
  }

  // ---- upload ----
  let uploads = $state([]); // { name, pct, error }
  let dragging = $state(false);
  let fileInput = $state();
  async function uploadFiles(list) {
    const { owner: o, cwd: c } = shown;
    for (const f of list) {
      uploads = [...uploads, { name: f.name, pct: 0, error: '' }];
      const item = uploads[uploads.length - 1]; // the reactive one, whatever the list becomes
      let overwrite = false;
      if (entries.some((e) => e.name === f.name)) {
        overwrite = await confirmAction(t('files.overwrite', { n: f.name }), t('files.replace'));
        if (!overwrite) {
          item.error = t('files.skipped');
          continue;
        }
      }
      const end = begin(t('now.upload', { n: f.name }));
      await new Promise((resolve) => {
        const xhr = new XMLHttpRequest();
        xhr.open('PUT', `/api/files/${encodeURIComponent(o)}/upload?path=${encodeURIComponent(join(c, f.name))}${overwrite ? '&overwrite=1' : ''}`);
        xhr.setRequestHeader('X-Sova', '1');
        xhr.upload.onprogress = (ev) => ev.lengthComputable && (item.pct = Math.round((ev.loaded / ev.total) * 100));
        xhr.onload = () => {
          if (xhr.status >= 300) {
            let code = 'file_error';
            try {
              const b = JSON.parse(xhr.responseText);
              item.error = errorText({ code: b.error, message: b.message });
            } catch {
              item.error = code;
            }
          } else item.pct = 100;
          resolve();
        };
        xhr.onerror = () => {
          item.error = t('err.network');
          resolve();
        };
        xhr.send(f);
      });
      end();
    }
    await load();
    setTimeout(() => (uploads = uploads.filter((u) => u.error || u.pct < 100)), 2500);
  }
  function onDrop(ev) {
    ev.preventDefault();
    dragging = false;
    if (ev.dataTransfer?.files?.length) uploadFiles([...ev.dataTransfer.files]);
  }

  // ---- editor ----
  let editor = $state(null); // { path, content, original, saving }
  async function edit(path, o = shown.owner) {
    try {
      const r = await api.get(`/files/${encodeURIComponent(o)}/read?path=${encodeURIComponent(path)}`);
      editor = { owner: o, path, content: r.content, original: r.content, saving: false };
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }
  async function save() {
    editor.saving = true;
    try {
      await api.put(`/files/${encodeURIComponent(editor.owner)}/write`, { path: editor.path, content: editor.content });
      editor.original = editor.content;
      toast(t('saved'));
      load();
    } catch (e) {
      toast(errorText(e), 'error');
    } finally {
      editor.saving = false;
    }
  }
  async function closeEditor() {
    if (editor && editor.content !== editor.original && !(await confirmAction(t('files.discard'), t('files.discard_btn'), true))) return;
    editor = null;
  }
  function editorKeys(ev) {
    if ((ev.ctrlKey || ev.metaKey) && ev.key === 's') {
      ev.preventDefault();
      save();
    } else if (ev.key === 'Tab' && !ev.shiftKey) {
      ev.preventDefault();
      const el = ev.target;
      const { selectionStart: a, selectionEnd: b } = el;
      editor.content = editor.content.slice(0, a) + '    ' + editor.content.slice(b);
      requestAnimationFrame(() => (el.selectionStart = el.selectionEnd = a + 4));
    }
  }
  const lineCount = $derived(editor ? editor.content.split('\n').length : 0);
  let gutter = $state();
  const syncScroll = (ev) => gutter && (gutter.scrollTop = ev.target.scrollTop);

  // ---- SSH / SFTP access ----
  let access = $state(null);
  let accessResult = $state(null);
  const ranks = ['none', 'sftp', 'shell'];
  const mayHave = (m) => isAdmin || ranks.indexOf(m) <= ranks.indexOf(access.allowed);
  async function openAccess() {
    try {
      const a = await api.get(`/owners/${encodeURIComponent(owner)}/access`);
      access = { ...a, keysText: a.keys.join('\n'), password: '', generate: !a.kept && !a.has_password && !a.keys.length, error: '', busy: false };
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }
  async function saveAccess(ev) {
    ev.preventDefault();
    access.busy = true;
    access.error = '';
    try {
      const body = { mode: access.mode, keys: access.keysText.split('\n').map((x) => x.trim()).filter(Boolean) };
      if (access.mode !== 'none') {
        if (access.generate) body.generate = true;
        else if (access.password) body.password = access.password;
      }
      const r = await api.put(`/owners/${encodeURIComponent(owner)}/access`, body);
      accessResult = { mode: access.mode, password: r.password, user: owner, ftp: r.ftp, port: r.port };
      access = null;
    } catch (e) {
      access.error = errorText(e);
    } finally {
      if (access) access.busy = false;
    }
  }
</script>

<Dialog open={!!del} onclose={() => (del = null)} title={t('delete')}>
  {#if del}
    <p>{del.text}</p>
    {#if del.hours}
      <p class="muted small">{t('trash.hint', { time: keepText(del.hours) })}</p>
      <label class="check">
        <input type="checkbox" bind:checked={del.forever} />
        <span>{t('files.delete_forever')}</span>
      </label>
    {/if}
  {/if}
  {#snippet actions()}
    <button class="btn" onclick={() => (del = null)}>{t('cancel')}</button>
    <button class="btn danger" onclick={removeNow}>{t('delete')}</button>
  {/snippet}
</Dialog>

<svelte:window onkeydown={(e) => e.key === 'Escape' && editor && (e.preventDefault(), closeEditor())} />

<div class="page" ondragover={(e) => (e.preventDefault(), (dragging = true))} ondragleave={(e) => e.target === e.currentTarget && (dragging = false)} ondrop={onDrop} role="region" aria-label={t('nav.files')}>
  {#if owners && owners.length === 0}
    <div class="panel panel-body muted">{t('files.no_owners')}</div>
  {:else if owners}
    <div class="bar">
      <label class="owner">
        <span class="sr-only">{t('files.owner')}</span>
        <select value={owner} onchange={(e) => go(home(e.target.value), e.target.value)}>
          {#each owners as o}<option value={o.name}>{o.name}{o.sites.length ? ` — ${o.sites.slice(0, 2).join(', ')}${o.sites.length > 2 ? '…' : ''}` : ''}</option>{/each}
        </select>
      </label>
      <div class="tools">
        <button class="btn sm" onclick={() => fileInput.click()} aria-label={t('files.upload')}><Upload size={15} aria-hidden="true" /><span class="hide-xs">{t('files.upload')}</span></button>
        <button class="btn sm" onclick={() => prompt('folder')} aria-label={t('files.new_folder')}><FolderPlus size={15} aria-hidden="true" /><span class="hide-sm">{t('files.new_folder')}</span></button>
        <button class="btn sm" onclick={() => prompt('file')} aria-label={t('files.new_file')}><FilePlus size={15} aria-hidden="true" /><span class="hide-sm">{t('files.new_file')}</span></button>
        {#if clip && clip.owner === owner}
          <button class="btn sm" onclick={paste}><ClipboardPaste size={15} aria-hidden="true" />{t('files.paste', { n: clip.paths.length })}</button>
        {/if}
        {#if session.modules?.some((m) => m.name === 'diskanalyzer')}
          <a class="btn sm ghost" href={`/diskanalyzer?owner=${encodeURIComponent(owner)}&path=${encodeURIComponent(cwd)}`} use:link title={t('nav.diskanalyzer')} aria-label={t('nav.diskanalyzer')}><ChartPie size={15} aria-hidden="true" /></a>
        {/if}
        <button class="btn sm ghost icon" onclick={load} aria-label={t('files.refresh')} title={t('files.refresh')}><RefreshCw size={15} aria-hidden="true" /></button>
        {#if !roots}<a class="btn sm ghost" href="/trash" use:link aria-label={t('nav.trash')}><Trash2 size={15} aria-hidden="true" /><span class="hide-sm">{t('nav.trash')}</span></a>
        <button class="btn sm ghost" onclick={openAccess} aria-label={t('files.access_title')}><KeyRound size={15} aria-hidden="true" /><span class="hide-sm">{t('files.access_title')}</span></button>{/if}
        {#if roots?.length > 1}
          <select value={at} onchange={(e) => go(e.target.value)} aria-label={t('share.folder')}>{#each roots as x}<option value={x}>{x.replace('www/', '')}</option>{/each}</select>
        {/if}
      </div>
      <input type="file" multiple bind:this={fileInput} hidden onchange={(e) => (uploadFiles([...e.target.files]), (e.target.value = ''))} />
    </div>

    <nav class="crumbs" aria-label={t('files.path')}>
      <button class="crumb" onclick={() => go(at || '.')} title={at || base}><House size={15} aria-hidden="true" /><span class="sr-only">{base}</span></button>
      {#each crumbs as c}
        <ChevronRight size={14} aria-hidden="true" class="sep" />
        <button class="crumb" onclick={() => go(c.path)}>{c.name}</button>
      {/each}
      <code class="abs muted small">{base}/{cwd === '.' ? '' : cwd}</code>
    </nav>

    {#if selected.size}
      <div class="selbar" role="toolbar" aria-label={t('files.selection')}>
        <span>{t('files.selected', { n: selected.size })}</span>
        <button class="btn sm ghost" onclick={() => copyCut(false)}><Copy size={15} aria-hidden="true" />{t('files.copy')}</button>
        <button class="btn sm ghost" onclick={() => copyCut(true)}><Scissors size={15} aria-hidden="true" />{t('files.cut')}</button>
        <button class="btn sm ghost" onclick={() => prompt('compress', selected.size === 1 ? [...selected][0] + '.zip' : 'archive.zip')}><Archive size={15} aria-hidden="true" />{t('files.compress')}</button>
        <button class="btn sm ghost" onclick={() => openPerm(null)}><Lock size={15} aria-hidden="true" />{t('files.perms')}</button>
        <button class="btn sm ghost danger-text" onclick={() => remove([...selected])}><Trash2 size={15} aria-hidden="true" />{t('delete')}</button>
      </div>
    {/if}

    {#if uploads.length}
      <ul class="uploads">
        {#each uploads as u}
          <li class:err={u.error}>
            <span class="uname">{u.name}</span>
            {#if u.error}<span class="small">{u.error}</span>{:else}<progress max="100" value={u.pct}></progress><span class="small num">{u.pct}%</span>{/if}
          </li>
        {/each}
      </ul>
    {/if}

    <div class="panel files" class:dragging>
      {#if error}
        <div class="panel-body"><div class="callout crit" role="alert">{errorText(error)}</div></div>
      {/if}
      <table class="table ftable">
        <thead>
          <tr>
            <th class="chk"><input type="checkbox" checked={allChecked} onchange={toggleAll} aria-label={t('files.select_all')} /></th>
            <th>{t('files.name')}</th>
            <th class="num">{t('db.col.size')}</th>
            <th>{t('files.modified')}</th>
            <th>{t('files.perms')}</th>
            <th><span class="sr-only">{t('edit')}</span></th>
          </tr>
        </thead>
        <tbody>
          {#if cwd !== '.' && cwd !== at}
            <tr class="up">
              <td class="chk"></td>
              <td colspan="5"><button class="fname" onclick={() => go(parent(cwd))}><Folder size={17} aria-hidden="true" />..</button></td>
            </tr>
          {/if}
          {#each entries as e (e.name)}
            {@const Icon = icon(e)}
            <tr class:sel={selected.has(e.name)}>
              <td class="chk"><input type="checkbox" checked={selected.has(e.name)} onchange={() => toggle(e.name)} aria-label={e.name} /></td>
              <td class="namecell">
                <button class="fname" class:dir={e.type === 'dir'} onclick={() => open(e)} title={e.target ? `→ ${e.target}` : e.name}>
                  <Icon size={17} aria-hidden="true" /><span>{#each e.name.split(/(?<=[._-])/) as part, i}{#if i}<wbr />{/if}{part}{/each}</span>
                </button>
              </td>
              <td class="num muted">{e.type === 'dir' ? '' : bytes(e.size)}</td>
              <td class="muted small nowrap">{dateTime(e.mtime)}</td>
              <td><button class="mode" onclick={() => openPerm(e)} aria-label="{t('files.perms')}: {e.name} {e.mode}">{e.mode}</button></td>
              <td class="actions">
                {#if isArchive(e.name)}
                  <button class="btn sm ghost icon" onclick={() => extract(e)} aria-label="{t('files.extract')}: {e.name}" title={t('files.extract')}><PackageOpen size={15} aria-hidden="true" /></button>
                {/if}
                {#if e.type === 'file'}
                  <button class="btn sm ghost icon" onclick={() => download(e)} aria-label="{t('files.download')}: {e.name}" title={t('files.download')}><Download size={15} aria-hidden="true" /></button>
                {/if}
                <button class="btn sm ghost icon" onclick={() => prompt('rename', e.name, e)} aria-label="{t('files.rename')}: {e.name}" title={t('files.rename')}><Pencil size={15} aria-hidden="true" /></button>
                <button class="btn sm ghost icon" onclick={() => remove([e.name])} aria-label="{t('delete')}: {e.name}" title={t('delete')}><Trash2 size={15} aria-hidden="true" /></button>
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
      {#if !loading && !error && entries.length === 0}
        <p class="empty muted">{t('files.empty')}</p>
      {/if}
      <p class="drop muted small">{t('files.drop_hint')}</p>
    </div>
  {:else if error}
    <div class="callout crit" role="alert">{errorText(error)}</div>
  {:else}
    <p class="muted">{t('loading')}</p>
  {/if}
</div>

<Dialog open={!!ask} onclose={() => (ask = null)} title={ask ? t('files.ask.' + ask.kind) : ''}>
  {#if ask}
    <form id="ask-form" class="form" onsubmit={submitAsk}>
      <label class="field">
        <span>{t('files.name')}</span>
        <!-- svelte-ignore a11y_autofocus -->
        <input bind:value={ask.value} required autofocus spellcheck="false" autocapitalize="none" />
      </label>
      {#if askError}<p class="error" role="alert">{askError}</p>{/if}
    </form>
  {/if}
  {#snippet actions()}
    <button class="btn" onclick={() => (ask = null)}>{t('cancel')}</button>
    <button class="btn primary" form="ask-form">{t('save')}</button>
  {/snippet}
</Dialog>

<Dialog open={!!perm} onclose={() => (perm = null)} title={t('files.perms')}>
  {#if perm}
    <form id="perm-form" class="form" onsubmit={savePerm}>
      <p class="muted small">{perm.names.join(', ')}</p>
      <table class="bits">
        <thead><tr><th></th>{#each bitsLabel as b}<th>{t('files.bit.' + b)}</th>{/each}</tr></thead>
        <tbody>
          {#each ['owner', 'group', 'other'] as who, wi}
            <tr>
              <th scope="row">{t('files.who.' + who)}</th>
              {#each [4, 2, 1] as bit, bi}
                {@const mask = bit << ((2 - wi) * 3)}
                <td><input type="checkbox" checked={(perm.bits & mask) !== 0} onchange={(e) => (perm.bits = e.target.checked ? perm.bits | mask : perm.bits & ~mask)} aria-label="{t('files.who.' + who)}: {t('files.bit.' + bitsLabel[bi])}" /></td>
              {/each}
            </tr>
          {/each}
        </tbody>
      </table>
      <code class="octal">{'0' + perm.bits.toString(8).padStart(3, '0')}</code>
      {#if perm.dir || perm.names.length > 1}
        <label class="check"><input type="checkbox" bind:checked={perm.recursive} /><span>{t('files.recursive')}</span></label>
      {/if}
    </form>
  {/if}
  {#snippet actions()}
    <button class="btn" onclick={() => (perm = null)}>{t('cancel')}</button>
    <button class="btn primary" form="perm-form">{t('save')}</button>
  {/snippet}
</Dialog>

<Dialog open={!!access} onclose={() => (access = null)} title="{t('files.access_title')}: {owner}">
  {#if access}
    <form id="access-form" class="form" onsubmit={saveAccess}>
      {#if access.kept}
        <p class="callout">{t(access.mode === 'none' ? 'files.kept_none' : 'files.kept')}</p>
        <dl class="kept">
          <dt>{t('files.kept_password')}</dt>
          <dd>{t(access.has_password ? 'files.kept_yes' : 'files.kept_no')}</dd>
          <dt>{t('files.kept_keys')}</dt>
          <dd>{access.keys.length}</dd>
        </dl>
      {:else}
      <fieldset class="modes">
        <legend class="sr-only">{t('files.access_mode')}</legend>
        {#each ['none', 'sftp', 'shell'] as m}
          <label class="mode-opt" class:on={access.mode === m} class:disabled={!mayHave(m)}>
            <input type="radio" bind:group={access.mode} value={m} disabled={!mayHave(m)} />
            <strong>{t('files.access.' + m)}</strong>
            <span class="muted small">{t('files.access_hint.' + m)}</span>
          </label>
        {/each}
      </fieldset>
      {/if}
      {#if access.client}<p class="muted small">{t('access.for_client', { u: access.client })}</p>{/if}
      {#if access.mode !== 'none' && (isAdmin || !access.kept)}
        {#if !access.kept && !access.has_password && !access.generate}<p class="muted small">{t('access.no_password')}</p>{/if}
        <label class="check"><input type="checkbox" bind:checked={access.generate} /><span>{t('files.gen_password')}</span></label>
        {#if !access.generate}
          <label class="field">
            <span>{t('files.new_password')}</span>
            <input bind:value={access.password} minlength="10" maxlength="128" autocomplete="new-password" placeholder={t('files.keep_password')} />
          </label>
        {/if}
        <label class="field">
          <span>{t('files.keys')}</span>
          <textarea rows="3" bind:value={access.keysText} spellcheck="false" placeholder="ssh-ed25519 AAAA… me@laptop"></textarea>
          <span class="hint">{t('files.keys_hint')}</span>
        </label>
      {/if}
      {#if access.error}<p class="error" role="alert">{access.error}</p>{/if}
    </form>
  {/if}
  {#snippet actions()}
    <button class="btn" onclick={() => (access = null)}>{t('cancel')}</button>
    {#if !access?.kept || (isAdmin && access.mode !== 'none')}<button class="btn primary" form="access-form" disabled={access?.busy}>{t('save')}</button>{/if}
  {/snippet}
</Dialog>

<Dialog open={!!accessResult} onclose={() => (accessResult = null)} title={t('files.access_saved')}>
  {#if accessResult}
    {#if accessResult.mode === 'none'}
      <p>{t('files.access_off')}</p>
    {:else}
      <Creds login={accessResult.user} password={accessResult.password} mode={accessResult.mode} port={accessResult.port} ftp={accessResult.ftp} />
    {/if}
  {/if}
  {#snippet actions()}
    <button class="btn primary" onclick={() => (accessResult = null)}>{t('close')}</button>
  {/snippet}
</Dialog>

{#if editor}
  <div class="editor" role="dialog" aria-modal="true" aria-label={editor.path}>
    <header>
      <code class="epath">{editor.path}</code>
      {#if editor.content !== editor.original}<span class="dot" title={t('files.unsaved')}>●</span>{/if}
      <span class="spacer"></span>
      <span class="muted small hide-sm">Ctrl+S</span>
      <button class="btn sm primary" onclick={save} disabled={editor.saving || editor.content === editor.original}>{t('save')}</button>
      <button class="btn sm" onclick={closeEditor}>{t('close')}</button>
    </header>
    <div class="ebody">
      <pre class="gutter" bind:this={gutter} aria-hidden="true">{Array.from({ length: lineCount }, (_, i) => i + 1).join('\n')}</pre>
      <!-- svelte-ignore a11y_autofocus -->
      <textarea bind:value={editor.content} onkeydown={editorKeys} onscroll={syncScroll} spellcheck="false" autocapitalize="none" autocomplete="off" wrap="off" autofocus aria-label={editor.path}></textarea>
    </div>
  </div>
{/if}

<style>
  .bar {
    display: flex;
    gap: 0.75rem;
    align-items: center;
    flex-wrap: wrap;
    justify-content: space-between;
  }
  .owner select {
    min-width: 14rem;
    max-width: 100%;
  }
  .tools {
    display: flex;
    gap: 0.4rem;
    flex-wrap: wrap;
  }
  .crumbs {
    display: flex;
    align-items: center;
    gap: 0.2rem;
    flex-wrap: wrap;
    min-width: 0;
  }
  .crumb {
    all: unset;
    cursor: pointer;
    padding: 0.2rem 0.4rem;
    border-radius: 6px;
    font-weight: 500;
    display: inline-flex;
    align-items: center;
    color: var(--ink-2);
  }
  .crumb:hover,
  .crumb:focus-visible {
    background: var(--surface-2);
    color: var(--brand);
  }
  .crumbs :global(.sep) {
    color: var(--ink-3);
  }
  .abs {
    margin-left: auto;
    overflow-wrap: anywhere;
  }
  .selbar {
    display: flex;
    align-items: center;
    gap: 0.3rem;
    flex-wrap: wrap;
    padding: 0.4rem 0.6rem;
    border-radius: 10px;
    background: var(--brand-soft, var(--surface-2));
    position: sticky;
    top: 4.2rem;
    z-index: 3;
  }
  .selbar > span {
    font-weight: 600;
    margin-right: 0.5rem;
  }
  .danger-text {
    color: var(--crit-text);
  }
  .uploads {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: 0.3rem;
  }
  .uploads li {
    display: flex;
    gap: 0.6rem;
    align-items: center;
    font-size: 0.875rem;
  }
  .uploads li.err {
    color: var(--crit-text);
  }
  .uname {
    max-width: 50%;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  progress {
    flex: 1;
    max-width: 18rem;
    accent-color: var(--brand);
  }
  .files {
    position: relative;
    outline: 2px dashed transparent;
    outline-offset: -6px;
    transition: outline-color 0.15s;
  }
  .files.dragging {
    outline-color: var(--brand);
  }
  .ftable td {
    padding-top: 0.35rem;
    padding-bottom: 0.35rem;
  }
  .chk {
    width: 2.2rem;
  }
  .chk input {
    width: 16px;
    height: 16px;
    min-height: 16px;
    accent-color: var(--brand);
  }
  tr.sel td,
  tr.sel {
    background: var(--brand-soft, var(--surface-2));
  }
  .fname {
    all: unset;
    cursor: pointer;
    display: inline-flex;
    align-items: center;
    gap: 0.5rem;
    min-width: 0;
    max-width: 100%;
  }
  .fname span {
    /* Long names break after a dot, dash or underscore first. */
    overflow-wrap: break-word;
    min-width: 0;
  }
  .fname :global(svg) {
    flex: none;
    color: var(--ink-3);
  }
  .fname.dir {
    font-weight: 600;
  }
  .fname.dir :global(svg) {
    color: var(--warn);
  }
  .fname:hover span,
  .fname:focus-visible span {
    color: var(--brand);
    text-decoration: underline;
  }
  .mode {
    all: unset;
    cursor: pointer;
    font-family: ui-monospace, 'SF Mono', Menlo, Consolas, monospace;
    font-size: 0.8125rem;
    color: var(--ink-2);
    padding: 0.1rem 0.3rem;
    border-radius: 5px;
  }
  .mode:hover,
  .mode:focus-visible {
    background: var(--surface-2);
  }
  .nowrap {
    white-space: nowrap;
  }
  .empty {
    padding: 1.5rem 1.1rem;
    margin: 0;
  }
  .drop {
    margin: 0;
    padding: 0.6rem 1.1rem 0.8rem;
    border-top: 1px solid var(--line);
  }
  .form {
    display: grid;
    gap: 1rem;
  }
  .error {
    color: var(--crit-text);
    font-size: 0.875rem;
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
  .bits {
    border-collapse: collapse;
  }
  .bits th,
  .bits td {
    padding: 0.35rem 0.8rem;
    text-align: center;
    font-weight: 500;
  }
  .bits th[scope='row'] {
    text-align: left;
  }
  .bits input {
    width: 18px;
    height: 18px;
    min-height: 18px;
    accent-color: var(--brand);
  }
  .octal {
    font-size: 1.1rem;
    font-weight: 600;
  }
  .modes {
    border: 0;
    margin: 0;
    padding: 0;
    display: grid;
    gap: 0.5rem;
  }
  .mode-opt {
    display: grid;
    grid-template-columns: auto 1fr;
    column-gap: 0.6rem;
    padding: 0.6rem 0.8rem;
    border: 1px solid var(--line);
    border-radius: 10px;
    cursor: pointer;
  }
  .mode-opt input {
    grid-row: span 2;
    accent-color: var(--brand);
    width: 18px;
    height: 18px;
    min-height: 18px;
    margin-top: 2px;
  }
  .mode-opt.on {
    border-color: var(--brand);
    background: var(--brand-soft, var(--surface-2));
  }
  .mode-opt.disabled {
    opacity: 0.55;
    cursor: not-allowed;
  }
  code {
    font-family: ui-monospace, 'SF Mono', Menlo, Consolas, monospace;
    font-size: 0.8125rem;
    overflow-wrap: anywhere;
  }
  /* Full-screen editor */
  .editor {
    position: fixed;
    inset: 0;
    z-index: 60;
    display: flex;
    flex-direction: column;
    background: var(--surface);
  }
  .editor header {
    display: flex;
    align-items: center;
    gap: 0.6rem;
    padding: 0.6rem 1rem;
    border-bottom: 1px solid var(--line);
  }
  .epath {
    font-weight: 600;
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .dot {
    color: var(--warn);
  }
  .spacer {
    flex: 1;
  }
  .ebody {
    flex: 1;
    display: flex;
    min-height: 0;
  }
  .gutter,
  .ebody textarea {
    font-family: ui-monospace, 'SF Mono', Menlo, Consolas, monospace;
    font-size: 0.8125rem;
    line-height: 1.5;
    padding: 0.8rem 0.6rem;
    margin: 0;
  }
  .gutter {
    overflow: hidden;
    text-align: right;
    color: var(--ink-3);
    background: var(--surface-2);
    user-select: none;
    min-width: 3.2rem;
    border-right: 1px solid var(--line);
  }
  .ebody textarea {
    flex: 1;
    border: 0;
    border-radius: 0;
    resize: none;
    outline: none;
    tab-size: 4;
    white-space: pre;
    background: var(--surface);
    color: var(--ink);
    min-height: 0;
  }
  @media (max-width: 440px) {
    .hide-xs {
      display: none;
    }
  }
  @media (max-width: 720px) {
    .hide-sm {
      display: none;
    }
    .owner,
    .owner select {
      width: 100%;
    }
    .abs {
      display: none;
    }
    .selbar {
      top: 0.5rem;
    }
    :global(.ftable thead) {
      display: none;
    }
    :global(.ftable tbody tr) {
      display: grid !important;
      grid-template-columns: auto minmax(0, 1fr) auto;
      grid-template-areas: 'chk name actions' 'chk meta actions';
      align-items: center;
      column-gap: 0.6rem;
      padding: 0.45rem 0.8rem !important;
    }
    :global(.ftable tbody td) {
      padding: 0 !important;
      display: block !important;
      background: none !important;
    }
    :global(.ftable td.chk) {
      grid-area: chk;
    }
    :global(.ftable td.namecell),
    :global(.ftable tr.up td:nth-child(2)) {
      grid-area: name;
    }
    :global(.ftable td.num) {
      grid-area: meta;
      font-size: 0.75rem;
    }
    :global(.ftable td:nth-child(4)),
    :global(.ftable td:nth-child(5)) {
      display: none !important;
    }
    :global(.ftable td.actions) {
      grid-area: actions;
      display: flex !important;
    }
  }
  .kept {
    display: grid;
    grid-template-columns: auto 1fr;
    gap: 0.3rem 1rem;
    margin: 0;
  }
  .kept dt {
    color: var(--muted);
  }
  .kept dd {
    margin: 0;
  }
</style>
