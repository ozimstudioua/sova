<script>
  import NoticeTable from '../components/NoticeTable.svelte';
  import { route, link } from '../lib/router.svelte.js';
  // Backups as a client has them: where to keep, when to make, and every
  // copy of what is theirs, the administrator's included.
  import { onDestroy } from 'svelte';
  import { Plus, Play, Pencil, Trash2, Download, RotateCcw, LoaderCircle, ChevronDown, Archive, Lock, ShieldCheck, Globe, Database, Mail } from '@lucide/svelte';
  import Dialog from '../components/Dialog.svelte';
  import CloudLogo from '../components/CloudLogo.svelte';
  import BackupProblems, { itemsOf, reason } from '../components/BackupProblems.svelte';
  import StorageDialog from '../components/StorageDialog.svelte';
  import { confirmAction } from '../components/Confirm.svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import { bytes, dateTime } from '../lib/format.js';

  let data = $state(null);
  let error = $state(null);
  let names = $state({ sites: [], dbs: [], mail: [] });
  async function load() {
    try {
      data = await api.get('/backups');
      error = null;
    } catch (e) {
      error = e;
    }
  }
  load();
  api.get('/sites').then((s) => (names.sites = s.map((x) => [x.id, x.domain]))).catch(() => {});
  api.get('/databases').then((d) => (names.dbs = d.databases.map((x) => [x.id, x.name]))).catch(() => {});
  api.get('/mail').then((m) => (names.mail = m.domains.map((x) => [x.id, x.name]))).catch(() => {});
  const busy = $derived(!!data && (data.busy.length > 0 || data.backups.some((b) => b.status === 'running' || b.status === 'deleting')));
  const timer = setInterval(() => !document.hidden && busy && load(), 2500);
  onDestroy(() => clearInterval(timer));

  const storageOf = (id) => data?.storages.find((s) => s.id === id);
  const storageName = (s) => (s?.type === 'local' ? t('bk.c.here') : s?.name || '—');
  const own = $derived(data?.clients.own);
  const copies = $derived([...(data?.backups || [])].sort((a, b) => b.created_at - a.created_at || b.id - a.id));
  const weekdays = [1, 2, 3, 4, 5, 6, 0];
  function when(p) {
    if (!p.enabled) return t('bk.c.off');
    if (p.frequency === 'manual') return t('bk.freq.manual');
    const h = String(p.hour).padStart(2, '0') + ':00';
    return p.frequency === 'daily' ? t('bk.daily_at', { h }) : t('bk.weekly_at', { d: t('bk.wd.' + p.weekday), h });
  }
  async function act(fn, ok) {
    try {
      await fn();
      if (ok) toast(ok);
      load();
    } catch (e) {
      toast(errorText(e), 'error', 8000);
    }
  }

  // ---- storages
  let storageDialog;
  async function removeStorage(s) {
    if (await confirmAction(t('bk.storage_delete_confirm', { n: s.name }), t('delete'), true)) act(() => api.del('/backups/storages/' + s.id));
  }
  async function storageSaved(id) {
    const fresh = !data.storages.some((s) => s.id === id);
    await load();
    // A place just connected is for making copies: go on to that.
    if (fresh && !data.plans.some((p) => p.storage_id === id)) openPlan(null, id);
  }

  // ---- plans
  let plan = $state(null);
  function openPlan(p, storage = 0) {
    const pick = (sel) => (sel === 'all' || sel === 'none' ? sel : 'some');
    const ids = (sel) => (sel === 'all' || sel === 'none' ? [] : sel.split(',').map(Number));
    const hasLocal = data.plans.some((x) => x.id !== p?.id && storageOf(x.storage_id)?.type === 'local');
    const first = storage || data.storages.find((s) => s.type !== 'local')?.id || (hasLocal ? 0 : data.storages[0]?.id) || 0;
    plan = p
      ? { ...p, mode: { sites: pick(p.sites), dbs: pick(p.databases), mail: pick(p.mail) }, ids: { sites: ids(p.sites), dbs: ids(p.databases), mail: ids(p.mail) }, had: p.encrypt, password: '', now: false, error: '', busy: false }
      : { id: 0, name: t('bk.c.plan_name'), storage_id: first, frequency: 'daily', hour: 3, weekday: 0, keep: 7, enabled: true, mode: { sites: 'all', dbs: 'all', mail: 'all' }, ids: { sites: [], dbs: [], mail: [] }, encrypt: false, had: false, password: '', now: true, error: '', busy: false };
  }
  const planLocal = $derived(plan && storageOf(Number(plan.storage_id))?.type === 'local');
  $effect(() => {
    if (planLocal && plan.keep > data.clients.local) plan.keep = data.clients.local;
  });
  const toggle = (list, id) => (list.includes(id) ? list.filter((x) => x !== id) : [...list, id]);
  async function savePlan(e) {
    e.preventDefault();
    const sel = (k) => (plan.mode[k] === 'some' ? plan.ids[k].join(',') || 'none' : plan.mode[k]);
    const max = planLocal ? data.clients.local : 60;
    const body = {
      name: plan.name.trim(), storage_id: Number(plan.storage_id), frequency: plan.frequency, hour: Number(plan.hour), weekday: Number(plan.weekday),
      keep: Math.min(max, Number(plan.keep)), sites: sel('sites'), databases: sel('dbs'), mail: sel('mail'), enabled: plan.enabled, encrypt: plan.encrypt, password: plan.encrypt ? plan.password : '',
    };
    plan.busy = true;
    plan.error = '';
    try {
      const res = plan.id ? await api.put('/backups/plans/' + plan.id, body) : await api.post('/backups/plans', body);
      const now = plan.now;
      plan = null;
      if (now) await act(() => api.post(`/backups/plans/${res.id}/run`), t('bk.started'));
      else {
        toast(t('saved'));
        load();
      }
    } catch (err) {
      plan.error = errorText(err);
      plan.busy = false;
    }
  }
  const runPlan = (p) => act(() => api.post(`/backups/plans/${p.id}/run`), t('bk.started'));
  async function removePlan(p) {
    if (await confirmAction(t('bk.plan_delete_confirm', { n: p.name }), t('delete'), true)) act(() => api.del('/backups/plans/' + p.id));
  }

  // ---- copies
  let openRun = $state(0);
  const kindIcon = { site: Globe, db: Database, mail: Mail };
  const nameOf = (it) => (it.kind === 'db' ? it.db : it.domain);
  const kindText = (it) => (it.kind === 'site' ? t('bk.files') : it.kind === 'mail' ? t('nav.mail') : it.engine === 'mysql' ? 'MySQL' : 'PostgreSQL');
  async function restore(b, it) {
    const key = { site: 'bk.restore_site_confirm', db: 'bk.restore_db_confirm', mail: 'bk.restore_mail_confirm' }[it.kind];
    if (!(await confirmAction(t(key, { n: nameOf(it), d: dateTime(b.created_at) }), t('bk.restore'), true))) return;
    act(() => api.post(`/backups/${b.id}/restore?file=${encodeURIComponent(it.file)}`), t('bk.restore_started', { n: nameOf(it) }));
  }
  function download(b, it) {
    const a = document.createElement('a');
    a.href = `/api/backups/${b.id}/download?file=${encodeURIComponent(it.file)}&decrypt=1`;
    a.click();
  }
  async function removeRun(b) {
    if (await confirmAction(t('bk.delete_confirm', { d: dateTime(b.created_at) }), t('delete'), true)) act(() => api.del('/backups/' + b.id));
  }
  const domain = $derived(new URLSearchParams(route.search).get('domain'));
  const matching = $derived((copies).filter(b =>
    !domain || b.items?.some(it => it.kind === 'site' && it.domain === domain)));
</script>

<div class="page">
  <div class="page-head">
    <p>{t('bk.c.intro')}</p>
    {#if own && data.plans.length}<button class="btn primary" onclick={() => openPlan(null)}><Plus size={17} aria-hidden="true" />{t('bk.c.create')}</button>{/if}
  </div>
  {#if error}<div class="callout crit" role="alert">{errorText(error)}</div>{/if}

  {#if data}
    {#if domain}{@render copies()}{/if}
    {#if own}
      {#if !data.plans.length}
        <section class="panel">
          <div class="panel-body start">
            <h2>{t('bk.c.start')}</h2>
            <p class="muted">{t('bk.c.start_text')}</p>
            <div class="picks3">
              {#each ['gdrive', 'dropbox'].filter((k) => data.cloud[k] && !data.storages.some((s) => s.type === k)) as k}
                <button class="pick" onclick={() => storageDialog.open(null, k)}><CloudLogo type={k} size={28} /><strong>{t('bk.type.' + k)}</strong><span class="muted small">{t('bk.about.' + k)}</span></button>
              {/each}
              {#each data.storages as s (s.id)}
                <button class="pick" onclick={() => openPlan(null, s.id)}><CloudLogo type={s.type} size={28} /><strong>{storageName(s)}</strong><span class="muted small">{s.type === 'local' ? t('bk.c.here_hint') : s.config.account || t('bk.type.' + s.type)}</span></button>
              {/each}
              <button class="pick" onclick={() => storageDialog.open(null)}><Plus size={28} aria-hidden="true" /><strong>{t('bk.c.other')}</strong><span class="muted small">{t('bk.c.other_hint')}</span></button>
            </div>
          </div>
        </section>
      {:else}
        <section class="panel">
          <div class="panel-head"><h2>{t('bk.c.plans')}</h2></div>
          <ul class="rows">
            {#each data.plans as p (p.id)}
              {@const st = storageOf(p.storage_id)}
              {@const going = data.busy.includes(p.name)}
              <li>
                <CloudLogo type={st?.type} size={22} />
                <div class="info">
                  <strong>{p.name}</strong>{#if p.encrypt}<span class="lock" title={t('bk.encrypted')}><Lock size={13} aria-label={t('bk.encrypted')} /></span>{/if}
                  <span class="muted small block">{storageName(st)} · {when(p)} · {t('bk.keep_n', { n: p.keep })}</span>
                  {#if p.next_run_at}<span class="muted small block">{t('bk.next')}: {dateTime(p.next_run_at)}</span>{/if}
                </div>
                <div class="acts">
                  <button class="btn sm" onclick={() => runPlan(p)} disabled={busy}>{#if going}<LoaderCircle size={15} class="spin" aria-hidden="true" />{:else}<Play size={15} aria-hidden="true" />{/if}{t('bk.run_now')}</button>
                  <button class="btn sm ghost icon" onclick={() => openPlan(p)} aria-label="{t('edit')}: {p.name}" title={t('edit')}><Pencil size={15} aria-hidden="true" /></button>
                  <button class="btn sm ghost icon" onclick={() => removePlan(p)} aria-label="{t('delete')}: {p.name}" title={t('delete')}><Trash2 size={15} aria-hidden="true" /></button>
                </div>
              </li>
            {/each}
          </ul>
        </section>
      {/if}
    {/if}

    {#snippet copies()}
    <section class="panel">
      <div class="panel-head">
        <h2>{t('bk.copies')}{domain ? ' · ' + domain : ''}</h2>
        {#if domain}<a class="btn sm" href="/backups" use:link>{t('ui.all_bk')}</a>{/if}
      </div>
      {#if !matching.length}
        <div class="panel-body empty"><Archive size={26} aria-hidden="true" /><p>{t(own ? 'bk.c.no_copies' : 'bk.c.no_copies_admin')}</p></div>
      {:else}
        <ul class="rows runs">
          {#each matching as b (b.id)}
            {@const st = storageOf(b.storage_id)}
            <li>
              <div class="run">
                <button class="runhead" onclick={() => (openRun = openRun === b.id ? 0 : b.id)} aria-expanded={openRun === b.id}>
                  <ChevronDown size={16} aria-hidden="true" class={openRun === b.id ? 'rot' : ''} />
                  <strong>{dateTime(b.created_at)}</strong>
                  {#if b.encrypted}<span class="lock" title={t('bk.encrypted')}><Lock size={13} aria-label={t('bk.encrypted')} /></span>{/if}
                </button>
                <span class="from small muted">{#if b.by_admin}<ShieldCheck size={15} aria-hidden="true" />{t('bk.c.by_admin')}{:else}<CloudLogo type={st?.type} size={15} />{st ? storageName(st) : b.storage}{/if}</span>
                <span class="small num">{bytes(domain ? b.items.find(it => it.kind === 'site' && it.domain === domain)?.size : b.size)}</span>
                <span class="bst {b.status}">{#if b.status === 'running' || b.status === 'deleting'}<LoaderCircle size={14} class="spin" aria-hidden="true" />{/if}{t('bk.status.' + b.status)}</span>
                {#if !domain && !b.by_admin}
                  <button class="btn sm ghost icon del" onclick={() => removeRun(b)} disabled={b.status === 'running' || b.status === 'deleting'} aria-label="{t('delete')}: {dateTime(b.created_at)}" title={t('delete')}><Trash2 size={15} aria-hidden="true" /></button>
                {:else}<span class="del"></span>{/if}
              </div>
              <BackupProblems {b} {domain} open={openRun === b.id} />
              {#if openRun === b.id}
                <ul class="items">
                  {#each itemsOf(b, domain) as it}
                    {@const Icon = kindIcon[it.kind] || Archive}
                    <li>
                      <span class="iname"><Icon size={15} aria-hidden="true" /><span>{nameOf(it)} <span class="muted small">{kindText(it)}</span></span></span>
                      {#if it.error}
                        <span class="bad small">{reason(it.error)}</span>
                      {:else if it.missing}
                        <span class="bad gone small">{t('bk.missing')}</span>
                      {:else}
                        <span class="small num muted">{bytes(it.size)}</span>
                        <span class="iact">
                          <button class="btn sm ghost" onclick={() => restore(b, it)} disabled={busy}><RotateCcw size={14} aria-hidden="true" />{t('bk.restore')}</button>
                          <button class="btn sm ghost" onclick={() => download(b, it)} disabled={b.status === 'running' || b.status === 'deleting'}><Download size={14} aria-hidden="true" />{t('bk.c.dl')}</button>
                        </span>
                      {/if}
                    </li>
                  {/each}
                </ul>
              {/if}
            </li>
          {/each}
        </ul>
      {/if}
    </section>
    {/snippet}
    {#if !domain}{@render copies()}{/if}

    {#if own}
      <section class="panel">
        <div class="panel-head">
          <h2>{t('bk.c.places')}</h2>
          <button class="btn sm" onclick={() => storageDialog.open(null)}><Plus size={15} aria-hidden="true" />{t('bk.storage_add')}</button>
        </div>
        <ul class="rows">
          {#each data.storages as s (s.id)}
            <li>
              <CloudLogo type={s.type} size={22} />
              <div class="info">
                <strong>{storageName(s)}</strong>
                <span class="muted small block">{s.type === 'local' ? t('bk.c.here_hint') : s.config.account || (s.type === 'sftp' ? s.config.host : s.config.bucket)}</span>
              </div>
              {#if s.type !== 'local'}
                <div class="acts">
                  <button class="btn sm ghost icon" onclick={() => storageDialog.open(s)} aria-label="{t('edit')}: {s.name}" title={t('edit')}><Pencil size={15} aria-hidden="true" /></button>
                  <button class="btn sm ghost icon" onclick={() => removeStorage(s)} aria-label="{t('delete')}: {s.name}" title={t('delete')}><Trash2 size={15} aria-hidden="true" /></button>
                </div>
              {/if}
            </li>
          {:else}
            <li class="muted">{t('bk.c.no_places')}</li>
          {/each}
        </ul>
      </section>
    {/if}
  {:else if !error}
    <p class="muted">{t('loading')}</p>
  {/if}
  <NoticeTable cats={['backups']} />
</div>

<StorageDialog bind:this={storageDialog} cloud={data?.cloud} onsaved={storageSaved} />

<Dialog open={!!plan} onclose={() => (plan = null)} title={plan?.id ? t('bk.c.edit') : t('bk.c.create')}>
  {#if plan}
    <form id="cplan-form" class="form" onsubmit={savePlan}>
      <label class="field"><span>{t('bk.plan_name')}</span><input bind:value={plan.name} required maxlength="80" /></label>
      <label class="field">
        <span>{t('bk.c.where')}</span>
        <select bind:value={plan.storage_id} required>{#each data.storages as s}<option value={s.id}>{storageName(s)}</option>{/each}</select>
        {#if planLocal}<span class="hint">{t('bk.local_hint')} {t('bk.c.counts')}</span>{/if}
      </label>
      <div class="grid2">
        <label class="field"><span>{t('bk.c.when')}</span><select bind:value={plan.frequency}>{#each ['daily', 'weekly', 'manual'] as f}<option value={f}>{t('bk.freq.' + f)}</option>{/each}</select></label>
        {#if plan.frequency === 'weekly'}
          <label class="field"><span>{t('bk.weekday')}</span><select bind:value={plan.weekday}>{#each weekdays as d}<option value={d}>{t('bk.wd.' + d)}</option>{/each}</select></label>
        {/if}
        {#if plan.frequency !== 'manual'}
          <label class="field"><span>{t('bk.hour')}</span><select bind:value={plan.hour}>{#each Array.from({ length: 24 }, (_, i) => i) as h}<option value={h}>{String(h).padStart(2, '0')}:00</option>{/each}</select></label>
        {/if}
        <label class="field"><span>{t('bk.keep')}</span><input type="number" min="1" max={planLocal ? data.clients.local : 60} bind:value={plan.keep} required /></label>
      </div>
      <details open={plan.id > 0 && Object.values(plan.mode).some((m) => m !== 'all')}>
        <summary>{t('bk.what')}</summary>
        <div class="form">
          {#each [['sites', 'sites'], ['dbs', 'dbs'], ['mail', 'mail']] as [k]}
            {#if names[k].length}
              <div class="field">
                <label for="sel-{k}">{t('bk.what_' + k)}</label>
                <select id="sel-{k}" bind:value={plan.mode[k]}>{#each ['all', 'some', 'none'] as m}<option value={m}>{t('bk.sel.' + m)}</option>{/each}</select>
                {#if plan.mode[k] === 'some'}
                  <div class="picks">{#each names[k] as [id, label]}<label class="check"><input type="checkbox" checked={plan.ids[k].includes(id)} onchange={() => (plan.ids[k] = toggle(plan.ids[k], id))} /><span>{label}</span></label>{/each}</div>
                {/if}
              </div>
            {/if}
          {/each}
        </div>
      </details>
      <label class="check"><input type="checkbox" bind:checked={plan.encrypt} /><span>{t('bk.encrypt')}<span class="muted small block">{t('bk.c.encrypt_hint')}</span></span></label>
      {#if plan.encrypt}
        <label class="field"><span>{t('bk.password')}</span><input type="password" bind:value={plan.password} autocomplete="new-password" minlength="8" maxlength="200" required={!plan.had} placeholder={plan.had ? t('bk.password_keep') : ''} /></label>
      {/if}
      {#if plan.id}<label class="check"><input type="checkbox" bind:checked={plan.enabled} /><span>{t('cron.enabled')}</span></label>
      {:else}<label class="check"><input type="checkbox" bind:checked={plan.now} /><span>{t('bk.c.now')}</span></label>{/if}
      {#if plan.error}<p class="error" role="alert">{plan.error}</p>{/if}
    </form>
  {/if}
  {#snippet actions()}
    <button class="btn" onclick={() => (plan = null)}>{t('cancel')}</button>
    <button class="btn primary" form="cplan-form" disabled={plan?.busy}>{t('save')}</button>
  {/snippet}
</Dialog>

<style>
  .start {
    display: grid;
    gap: 0.8rem;
  }
  .start h2,
  .start p {
    margin: 0;
  }
  .picks3 {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(13rem, 1fr));
    gap: 0.8rem;
  }
  .pick {
    display: grid;
    gap: 0.4rem;
    align-content: start;
    justify-items: start;
    padding: 1rem;
    border: 1px solid var(--line);
    border-radius: 14px;
    background: var(--surface);
    color: var(--ink);
    font: inherit;
    text-align: left;
    cursor: pointer;
  }
  .pick:hover {
    border-color: var(--brand);
  }
  .rows,
  .items {
    list-style: none;
    margin: 0;
    padding: 0;
  }
  .rows > li {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.8rem;
    padding: 0.75rem 1.1rem;
    border-top: 1px solid var(--line);
  }
  .rows > li:first-child {
    border-top: 0;
  }
  .rows.runs > li {
    display: block;
    padding: 0;
  }
  .info {
    flex: 1;
    min-width: 12rem;
    overflow-wrap: anywhere;
  }
  .acts {
    display: flex;
    align-items: center;
    gap: 0.3rem;
  }
  .block {
    display: block;
  }
  .lock {
    display: inline-flex;
    margin-left: 0.35rem;
    color: var(--brand);
    vertical-align: -1px;
  }
  .empty {
    display: flex;
    gap: 0.8rem;
    align-items: center;
    color: var(--ink-2);
  }
  .run {
    display: grid;
    grid-template-columns: minmax(0, 1fr) minmax(0, 14rem) 5rem 7rem 2.25rem;
    align-items: center;
    gap: 0.8rem;
    padding: 0.5rem 1.1rem;
  }
  .runhead {
    all: unset;
    cursor: pointer;
    display: inline-flex;
    align-items: center;
    gap: 0.5rem;
    min-width: 0;
  }
  .runhead:focus-visible {
    outline: 2px solid var(--brand);
    outline-offset: 2px;
    border-radius: 4px;
  }
  .runhead :global(.rot) {
    transform: rotate(180deg);
  }
  .from {
    display: inline-flex;
    align-items: center;
    gap: 0.35rem;
    overflow-wrap: anywhere;
  }
  .bst {
    display: inline-flex;
    align-items: center;
    gap: 0.3rem;
    font-size: 0.875rem;
    font-weight: 500;
  }
  .bst.done {
    color: var(--good-text);
  }
  .bst.partial {
    color: var(--warn-text);
  }
  .bst.failed,
  .bad,
  .error {
    color: var(--crit-text);
  }
  .items {
    padding: 0 1.1rem 0.6rem 2.6rem;
  }
  .items li {
    display: grid;
    grid-template-columns: minmax(0, 1fr) auto auto;
    align-items: center;
    gap: 0.8rem;
    padding: 0.25rem 0;
    border-top: 1px dashed var(--line);
  }
  .iname {
    display: inline-flex;
    align-items: center;
    gap: 0.5rem;
    overflow-wrap: anywhere;
  }
  .iname :global(svg) {
    flex: none;
    color: var(--ink-2);
  }
  .iact {
    display: flex;
    gap: 0.2rem;
  }
  .bad {
    grid-column: span 2;
  }
  .bad.gone {
    color: var(--ink-2);
  }
  .form {
    display: grid;
    gap: 1rem;
  }
  details summary {
    cursor: pointer;
    font-weight: 600;
  }
  details .form {
    margin-top: 0.8rem;
  }
  .grid2 {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 1rem;
  }
  .picks {
    display: grid;
    gap: 0.4rem;
    max-height: 12rem;
    overflow: auto;
    margin-top: 0.5rem;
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
    flex: none;
    accent-color: var(--brand);
  }
  .error {
    font-size: 0.875rem;
    margin: 0;
  }
  @media (max-width: 720px) {
    .run {
      grid-template-columns: minmax(0, 1fr) auto 2.25rem;
      grid-template-areas: 'head status del' 'from size del';
      row-gap: 0.2rem;
    }
    .runhead {
      grid-area: head;
    }
    .from {
      grid-area: from;
    }
    .run > .num {
      grid-area: size;
      text-align: right;
    }
    .bst {
      grid-area: status;
    }
    .del {
      grid-area: del;
    }
    .items {
      padding-left: 1.1rem;
    }
    .items li {
      grid-template-columns: minmax(0, 1fr) auto;
      row-gap: 0.2rem;
      padding: 0.5rem 0;
    }
    .iact {
      grid-column: 1 / -1;
      flex-wrap: wrap;
      margin-left: -0.5rem;
    }
    .grid2 {
      grid-template-columns: minmax(0, 1fr);
    }
  }
</style>
