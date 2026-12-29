<script>
  import VirusScan from '../components/VirusScan.svelte';
  import NoticeTable from '../components/NoticeTable.svelte';
  import { ShieldCheck, Check, FolderOpen, Trash2, RefreshCw, Settings2, FileCode, Cpu, ScrollText, FileCog, Image, File, Pencil, History, Timer, KeyRound, Syringe, SquareTerminal, UserRoundPlus, Server } from '@lucide/svelte';
  import Dialog from '../components/Dialog.svelte';
  import { confirmAction } from '../components/Confirm.svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';

  // Who reviewed a file: a person, or the panel action that wrote it.
  function seenBy(e) {
    const [kind, arg] = (e.seen_by || '').split(':');
    const by = { git: 'git', cms: 'cms', files: 'files', staging: 'staging', restore: 'restore', move: 'move', official: 'official', wp: 'wp', mine: 'mine', data: 'data' }[kind];
    if (by) return t('watch.by.' + by, { a: by === 'cms' ? { wordpress: 'WordPress', joomla: 'Joomla', opencart: 'OpenCart', drupal: 'Drupal' }[arg] || arg : arg || '', t: dateTime(e.seen_at) });
    return t('watch.seen_by', { u: e.seen_by, t: dateTime(e.seen_at) });
  }
  import { bytes, dateTime, relative } from '../lib/format.js';
  import { session } from '../lib/session.svelte.js';
  import { refreshSystem } from '../lib/health.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import { link } from '../lib/router.svelte.js';

  const isAdmin = $derived(session.user?.role === 'admin');
  const icons = { php: FileCode, binary: Cpu, script: ScrollText, webconf: FileCog, phpconf: FileCog, php_in_image: Image, other: File, autostart: Timer, access: KeyRound, preload: Syringe, startup: SquareTerminal, account: UserRoundPlus };
  // The server's own files have no owner.
  const isSys = (e) => !e.owner_id;
  const kindText = (e) => t((isSys(e) ? 'watch.sys_kind.' : 'watch.kind.') + e.kind);

  let data = $state(null);
  let error = $state(null);
  let picked = $state(new Set());
  let showSeen = $state(false);

  async function load() {
    try {
      data = await api.get('/watch');
      error = null;
      const ids = new Set(data.events.map((e) => e.id));
      picked = new Set([...picked].filter((id) => ids.has(id)));
    } catch (e) {
      error = e;
    }
  }
  load();

  // Grouped by site, or by owner for files outside sites.
  const groups = $derived.by(() => {
    const m = new Map();
    for (const e of data?.events || []) {
      const k = isSys(e) ? t('watch.sys_group') : e.site || e.owner;
      if (!m.has(k)) m.set(k, { key: k, owner: e.owner, site: e.site, sys: isSys(e), items: [] });
      m.get(k).items.push(e);
    }
    return [...m.values()];
  });

  // Inside a site's group the path starts at the site's folder.
  const shortPath = (e) => (e.site ? e.path.slice(('www/' + e.site + '/').length) : e.path);
  const dir = (p) => (p.includes('/') ? p.slice(0, p.lastIndexOf('/')) : '.');
  const filesHref = (e) => `/files?owner=${encodeURIComponent(e.owner)}&path=${encodeURIComponent(dir(e.path))}`;

  function toggle(id) {
    const s = new Set(picked);
    s.has(id) ? s.delete(id) : s.add(id);
    picked = s;
  }
  function toggleGroup(g, on) {
    const s = new Set(picked);
    for (const e of g.items) on ? s.add(e.id) : s.delete(e.id);
    picked = s;
  }

  async function ack(ids) {
    try {
      const r = await api.post('/watch/ack', { ids }); // only what is on the page: nothing that came after
      toast(t('watch.acked', { n: r.acknowledged }));
      picked = new Set();
      load();
      refreshSystem(); // the number in the menu
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }
  async function ackAll() {
    if (!(await confirmAction(t('watch.ack_all_confirm', { n: data.events.length }), t('watch.ack_all')))) return;
    ack(data.events.map((e) => e.id));
  }
  async function remove(e) {
    if (!(await confirmAction(t('watch.delete_confirm', { p: e.path }), t('delete'), true))) return;
    try {
      await api.post(`/files/${encodeURIComponent(e.owner)}/op`, { op: 'delete', paths: [e.path] });
      await api.post('/watch/ack', { ids: [e.id] });
      toast(t('files.deleted'));
      load();
      refreshSystem();
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }
  async function setOwner(o, on) {
    try {
      await api.put(`/watch/owners/${o.id}`, { watch: on });
      o.watch = on;
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }
  async function setSystem(on) {
    try {
      await api.put('/watch/system', { watch: on });
      data.system = on;
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }
  async function scanNow() {
    await api.post('/watch/scan');
    toast(t('watch.scan_started'));
    setTimeout(load, 15000);
  }

  // ---- exclusions ----
  let ex = $state(null);
  function openExclusions() {
    ex = {
      mine: data.mine.join('\n'),
      enabled: data.settings.enabled,
      ext: data.settings.exclude_ext.join(' '),
      paths: data.settings.exclude_path.join('\n'),
      error: '',
    };
  }
  async function saveExclusions(e) {
    e.preventDefault();
    try {
      await api.put('/watch/mine', { exclude_path: ex.mine.split('\n') });
      if (isAdmin) {
        await api.put('/watch/settings', { enabled: ex.enabled, exclude_ext: ex.ext.split(/[\s,]+/), exclude_path: ex.paths.split('\n') });
      }
      ex = null;
      toast(t('saved'));
      load();
    } catch (err) {
      ex.error = errorText(err);
    }
  }
</script>

<div class="page">
  <div class="page-head">
    <p>{t('watch.intro')}</p>
    <div class="head-acts">
      <button class="btn" onclick={openExclusions} disabled={!data}><Settings2 size={16} aria-hidden="true" />{t('watch.exclusions')}</button>
      {#if isAdmin}<button class="btn" onclick={scanNow}><RefreshCw size={16} aria-hidden="true" />{t('watch.scan')}</button>{/if}
    </div>
  </div>
  {#if error}<div class="callout crit" role="alert">{errorText(error)}</div>{/if}

  {#if data}
    {#if !data.enabled}
      <div class="callout warn">{t('watch.off')}</div>
    {/if}
    <p class="muted small">
      {data.last_scan ? t('watch.last_scan', { t: relative(data.last_scan) }) : t('watch.never')}
      · {t('watch.every', { m: Math.round(data.every / 60) })}
    </p>

    {#if !data.events.length}
      <div class="panel panel-body empty">
        <ShieldCheck size={28} aria-hidden="true" />
        <div>
          <p><strong>{t('watch.clean')}</strong></p>
          <p class="muted small">{t('watch.clean_hint')}</p>
        </div>
      </div>
    {:else}
      <div class="bulk">
        <span>{t('watch.count', { n: data.events.length })}</span>
        {#if picked.size}
          <button class="btn sm primary" onclick={() => ack([...picked])}><Check size={15} aria-hidden="true" />{t('watch.ack_picked', { n: picked.size })}</button>
        {/if}
        <button class="btn sm" onclick={ackAll}><Check size={15} aria-hidden="true" />{t('watch.ack_all')}</button>
      </div>
      {#each groups as g (g.key)}
        {@const all = g.items.every((e) => picked.has(e.id))}
        <section class="panel">
          <div class="panel-head">
            <label class="ghead">
              <input type="checkbox" checked={all} onchange={(ev) => toggleGroup(g, ev.target.checked)} aria-label={t('watch.pick_group', { g: g.key })} />
              <h2>{#if g.sys}<Server size={16} aria-hidden="true" /> {/if}{g.key}</h2>
              {#if g.site && isAdmin}<span class="muted small">{g.owner}</span>{/if}
            </label>
            <span class="muted small">{g.items.length}</span>
          </div>
          <ul class="list">
            {#each g.items as e (e.id)}
              {@const Icon = icons[e.kind] || File}
              <li class:sel={picked.has(e.id)}>
                <input type="checkbox" checked={picked.has(e.id)} onchange={() => toggle(e.id)} aria-label={e.path} />
                <span class="kind k-{e.kind}" title={kindText(e)}><Icon size={17} aria-hidden="true" /></span>
                <span class="what">
                  <code class="path" title={e.path}>{shortPath(e)}</code>
                  <span class="meta muted small">
                    {#if e.change === 'modified'}<span class="tag mod"><Pencil size={11} aria-hidden="true" />{t('watch.modified')}</span>{:else}<span class="tag new">{t('watch.new')}</span>{/if}
                    {kindText(e)}{#if e.kind !== 'account'} · {bytes(e.size)}{/if} · {dateTime(e.time)}
                  </span>
                </span>
                <span class="acts">
                  {#if !isSys(e)}<a class="btn sm ghost icon" href={filesHref(e)} use:link title={t('watch.open_dir')} aria-label="{t('watch.open_dir')}: {e.path}"><FolderOpen size={15} aria-hidden="true" /></a>{/if}
                  <button class="btn sm ghost icon" onclick={() => ack([e.id])} title={t('watch.ack')} aria-label="{t('watch.ack')}: {e.path}"><Check size={15} aria-hidden="true" /></button>
                  {#if !isSys(e)}<button class="btn sm ghost icon danger-text" onclick={() => remove(e)} title={t('delete')} aria-label="{t('delete')}: {e.path}"><Trash2 size={15} aria-hidden="true" /></button>{/if}
                </span>
              </li>
            {/each}
          </ul>
        </section>
      {/each}
    {/if}

  <VirusScan />
  <NoticeTable cats={isAdmin ? ['files', 'security'] : ['files']} />
    {#if isAdmin && data.owners}
      <section class="panel">
        <div class="panel-head"><h2>{t('watch.owners')}</h2></div>
        <div class="panel-body owners">
          <p class="muted small">{t('watch.owners_hint')}</p>
          <label class="check sys">
            <input type="checkbox" checked={data.system} onchange={(ev) => setSystem(ev.target.checked)} />
            <span><strong>{t('watch.sys_group')}</strong> <span class="muted small">{t('watch.sys_hint')}</span></span>
          </label>
          {#each data.owners as o (o.id)}
            <label class="check">
              <input type="checkbox" checked={o.watch} onchange={(ev) => setOwner(o, ev.target.checked)} />
              <span><strong>{o.name}</strong>{#if o.login && o.login !== o.name} <span class="muted small">({o.login})</span>{/if}</span>
            </label>
          {/each}
        </div>
      </section>
    {/if}

    {#if data.seen.length}
      <button class="btn ghost seen-toggle" onclick={() => (showSeen = !showSeen)} aria-expanded={showSeen}><History size={16} aria-hidden="true" />{t('watch.history')}</button>
      {#if showSeen}
        <section class="panel">
          <ul class="list seen">
            {#each data.seen as e (e.id)}
              {@const Icon = icons[e.kind] || File}
              <li>
                <span class="kind k-{e.kind}"><Icon size={15} aria-hidden="true" /></span>
                <span class="what">
                  <code class="path">{isSys(e) ? e.path : `${e.owner}: ${e.path}`}</code>
                  <span class="meta muted small">{seenBy(e)}</span>
                </span>
              </li>
            {/each}
          </ul>
        </section>
      {/if}
    {/if}
  {:else if !error}
    <p class="muted">{t('loading')}</p>
  {/if}
</div>

<Dialog open={!!ex} onclose={() => (ex = null)} title={t('watch.exclusions')}>
  {#if ex}
    <form id="watch-ex" class="form" onsubmit={saveExclusions}>
      <label class="field">
        <span>{t('watch.mine')}</span>
        <textarea rows="4" bind:value={ex.mine} placeholder={'www/example.com/var/generated\nuploads-tmp'} spellcheck="false"></textarea>
        <span class="hint">{t('watch.pattern_hint')}</span>
      </label>
      {#if isAdmin}
        <fieldset class="adm">
          <legend>{t('watch.server')}</legend>
          <label class="check"><input type="checkbox" bind:checked={ex.enabled} />{t('watch.enabled')}</label>
          <label class="field">
            <span>{t('watch.ext')}</span>
            <textarea rows="4" bind:value={ex.ext} spellcheck="false"></textarea>
            <span class="hint">{t('watch.ext_hint')}</span>
          </label>
          <label class="field">
            <span>{t('watch.paths')}</span>
            <textarea rows="5" bind:value={ex.paths} spellcheck="false"></textarea>
          </label>
        </fieldset>
      {/if}
      {#if ex.error}<p class="error" role="alert">{ex.error}</p>{/if}
    </form>
  {/if}
  {#snippet actions()}
    <button class="btn" onclick={() => (ex = null)}>{t('cancel')}</button>
    <button class="btn primary" form="watch-ex">{t('save')}</button>
  {/snippet}
</Dialog>

<style>
  .head-acts {
    display: flex;
    gap: 0.5rem;
    flex-wrap: wrap;
  }
  .empty {
    display: flex;
    gap: 1rem;
    align-items: center;
    color: var(--good-text);
  }
  .empty p {
    margin: 0;
  }
  .empty .muted {
    color: var(--ink-3);
  }
  .bulk {
    display: flex;
    align-items: center;
    gap: 0.6rem;
    flex-wrap: wrap;
  }
  .bulk span {
    font-weight: 600;
    margin-right: auto;
  }
  .ghead {
    display: flex;
    align-items: center;
    gap: 0.6rem;
    min-width: 0;
  }
  .owners .sys {
    align-items: flex-start;
  }
  .owners .sys input {
    margin-top: 0.2rem;
  }
  .ghead h2 {
    overflow-wrap: anywhere;
  }
  input[type='checkbox'] {
    width: 16px;
    height: 16px;
    min-height: 16px;
    flex: none;
    accent-color: var(--brand);
  }
  .list {
    list-style: none;
    margin: 0;
    padding: 0;
  }
  .list li {
    display: flex;
    align-items: center;
    gap: 0.7rem;
    padding: 0.55rem 1.1rem;
    border-top: 1px solid var(--line);
  }
  .list li:first-child {
    border-top: 0;
  }
  .list li.sel {
    background: var(--brand-soft, var(--surface-2));
  }
  .kind {
    flex: none;
    display: inline-flex;
    color: var(--ink-3);
  }
  .k-php,
  .k-binary,
  .k-php_in_image,
  .k-script {
    color: var(--crit-text);
  }
  .k-webconf,
  .k-phpconf {
    color: var(--warn-text, var(--ink-2));
  }
  .what {
    display: grid;
    gap: 0.15rem;
    min-width: 0;
    flex: 1;
  }
  .path {
    overflow-wrap: anywhere;
    font-size: 0.85rem;
  }
  .meta {
    display: flex;
    gap: 0.4rem;
    align-items: center;
    flex-wrap: wrap;
  }
  .tag {
    display: inline-flex;
    align-items: center;
    gap: 0.2rem;
    padding: 0 0.4rem;
    border-radius: 999px;
    font-size: 0.72rem;
    background: var(--surface-2);
  }
  .tag.new {
    color: var(--brand);
  }
  .tag.mod {
    color: var(--warn-text, var(--ink-2));
  }
  .acts {
    display: flex;
    gap: 0.15rem;
    flex: none;
  }
  .owners {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(12rem, 1fr));
    gap: 0.5rem 1rem;
  }
  .owners p,
  .owners .sys {
    grid-column: 1 / -1;
    margin: 0;
  }
  .ghead h2 {
    display: inline-flex;
    align-items: center;
    gap: 0.4rem;
  }
  .seen-toggle {
    justify-self: start;
  }
  .form {
    display: grid;
    gap: 1rem;
  }
  .adm {
    border: 0;
    padding: 0;
    margin: 0;
    display: grid;
    gap: 0.8rem;
  }
  .adm legend {
    font-weight: 600;
    margin-bottom: 0.5rem;
  }
  .check {
    display: flex;
    gap: 0.5rem;
    align-items: center;
  }
  textarea {
    font-family: var(--font-mono, monospace);
    font-size: 0.85rem;
  }
  .error {
    color: var(--crit-text);
  }
  @media (max-width: 560px) {
    .list li {
      flex-wrap: wrap;
      padding: 0.6rem 0.8rem;
    }
    .what {
      flex-basis: calc(100% - 5rem);
    }
    .acts {
      margin-left: auto;
    }
  }
</style>
