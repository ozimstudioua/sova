<script>
  import NoticeTable from '../components/NoticeTable.svelte';
  import { onDestroy, untrack } from 'svelte';
  import { Plus, Play, Pencil, Trash2, Download, RotateCcw, LoaderCircle, ChevronDown, Archive, ShieldCheck, ShieldAlert, Lock, FileLock2, Eye, EyeOff, Dices, MonitorCloud, Copy, Ruler, KeyRound, Plug, ScrollText, Undo2, X } from '@lucide/svelte';
  import Dialog from '../components/Dialog.svelte';
  import CloudLogo from '../components/CloudLogo.svelte';
  import StorageDialog from '../components/StorageDialog.svelte';
  import BackupLinks from '../components/BackupLinks.svelte';
  import BackupSpace from '../components/BackupSpace.svelte';
  import CloudApps from '../components/CloudApps.svelte';
  import { route, navigate, link } from '../lib/router.svelte.js';
  import { confirmAction } from '../components/Confirm.svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import { bytes, dateTime, relative } from '../lib/format.js';
  import { level as spaceLevel } from '../lib/space.js';
  import { session } from '../lib/session.svelte.js';

  let data = $state(null);
  let error = $state(null);
  let sites = $state([]);
  let dbs = $state([]);
  let mailDomains = $state([]);
  let dockerApps = $state(null); // null: no module
  async function load() {
    try {
      data = await api.get('/backups');
      error = null;
    } catch (e) {
      error = e;
    }
  }
  load();
  api.get('/sites').then((s) => (sites = s)).catch(() => {});
  api.get('/databases').then((d) => (dbs = d.databases)).catch(() => {});
  api.get('/mail').then((m) => (mailDomains = m.domains)).catch(() => {});
  if (session.modules?.some((m) => m.name === 'docker')) api.get('/docker').then((d) => (dockerApps = d.docker.apps.filter((a) => a.started).map((a) => a.name))).catch(() => {});
  const busy = $derived(!!data && ((data.busy?.length ?? 0) > 0 || data.backups.some((b) => b.status === 'running' || b.status === 'deleting') || [...data.asks, ...data.offers].some((x) => x.status === 'approved' || x.status === 'running')));
  // An answer from the other server may come at any time, but not every second.
  const waits = setInterval(() => !document.hidden && !busy && data?.offers.some((x) => x.status === 'waiting') && load(), 15000);
  const timer = setInterval(() => !document.hidden && busy && load(), 2500);
  onDestroy(() => (clearInterval(timer), clearInterval(waits)));

  const storageOf = (id) => data?.storages.find((s) => s.id === id);
  const weekdays = [1, 2, 3, 4, 5, 6, 0];
  function when(p) {
    if (p.frequency === 'manual') return t('bk.freq.manual');
    if (p.frequency === 'hourly') return p.every > 1 ? t('bk.every_n', { n: p.every }) : t('bk.freq.hourly');
    const h = String(p.hour).padStart(2, '0') + ':00';
    return p.frequency === 'daily' ? t('bk.daily_at', { h }) : t('bk.weekly_at', { d: t('bk.wd.' + p.weekday), h });
  }
  const sourceOf = (id) => data?.sources?.find((s) => s.id === id);
  // Another server with SOVA is copied by its key, others over SSH.
  const linkedKinds = ['ssite', 'sdb', 'smail', 'sdir'];
  const linkKinds = [['site', 'sites'], ['db', 'dbs'], ['mail', 'mail'], ['dir', 'dirs']];
  const isLinked = (x) => x?.config.type === 'sova';
  const linkedServers = $derived((data?.sources || []).filter(isLinked));
  function whatText(p) {
    if (p.source_id) {
      const parts = [];
      for (const [k, name] of linkKinds) {
        const n = p.remote_items.filter((x) => x.startsWith(k + ':')).length;
        if (n) parts.push(p.remote_items.includes(k + ':*') ? t('bk.all_' + name) : t('bk.n_' + name, { n }));
      }
      if (p.remote_paths.length) parts.push(t('bk.src.n_paths', { n: p.remote_paths.length }));
      if (p.remote_dbs.length) parts.push(p.remote_dbs[0] === 'all' ? t('bk.all_dbs') : t('bk.n_dbs', { n: p.remote_dbs.length }));
      return (sourceOf(p.source_id)?.name || '?') + ': ' + parts.join(', ');
    }
    return [selText(p.sites, 'sites'), selText(p.databases, 'dbs'), selText(p.mail, 'mail'), selText(p.docker, 'docker')].filter((x) => x !== '—').join(', ');
  }
  function selText(sel, kind) {
    if (sel === 'all') return t('bk.all_' + kind);
    if (sel === 'none') return '—';
    return t('bk.n_' + kind, { n: sel.split(',').length });
  }

  // ---- runs ----
  let openRun = $state(0);
  async function runPlan(p) {
    try {
      await api.post(`/backups/plans/${p.id}/run`);
      toast(t('bk.started'));
      load();
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }
  async function verifyPlan(p) {
    try {
      await api.post(`/backups/plans/${p.id}/verify`);
      toast(t('bk.inc.check_started'), 'info', 6000);
      load();
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }
  async function restore(b, it) {
    const what = it.kind === 'db' ? it.db : it.kind === 'docker' ? it.app : it.domain;
    const key = { site: 'bk.restore_site_confirm', db: 'bk.restore_db_confirm', mail: 'bk.restore_mail_confirm', docker: 'bk.restore_docker_confirm' }[it.kind];
    const text = t(key, { n: what, d: dateTime(b.created_at) });
    if (!(await confirmAction(text, t('bk.restore'), true))) return;
    try {
      await api.post(`/backups/${b.id}/restore?file=${encodeURIComponent(it.file)}`);
      toast(t('bk.restore_started', { n: what }));
      load();
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }
  let offer = $state(null);
  function openOffer(b, it) {
    const own = data.plans.find((p) => p.id === b.plan_id)?.source_id;
    offer = { b, it, name: it.db || it.domain, source_id: linkedServers.some((x) => x.id === own) ? own : linkedServers[0]?.id, error: '', busy: false };
  }
  async function sendOffer(e) {
    e.preventDefault();
    offer.busy = true;
    offer.error = '';
    try {
      await api.post(`/backups/${offer.b.id}/offer?file=${encodeURIComponent(offer.it.file)}`, { source_id: Number(offer.source_id) });
      offer = null;
      toast(t('bk.offer.sent'), 'info', 8000);
      load();
    } catch (err) {
      offer.error = errorText(err);
    } finally {
      if (offer) offer.busy = false;
    }
  }
  async function dropOffer(o) {
    try {
      await api.del('/backups/offers/' + o.id);
    } catch (e) {
      toast(errorText(e), 'error');
    }
    load();
  }
  function download(b, it, decrypt) {
    const a = document.createElement('a');
    a.href = `/api/backups/${b.id}/download?file=${encodeURIComponent(it.file)}` + (decrypt ? '&decrypt=1' : '');
    a.click();
  }
  async function removeRun(b) {
    if (!(await confirmAction(t('bk.delete_confirm', { d: dateTime(b.created_at) }), t('delete'), true))) return;
    try {
      await api.del('/backups/' + b.id);
      load();
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }

  // ---- plans ----
  let plan = $state(null);
  function openPlan(p) {
    const pick = (sel) => (sel === 'all' || sel === 'none' ? sel : 'some');
    const remote = p
      ? { origin: p.source_id ? 'remote' : 'local', source_id: p.source_id || data.sources?.[0]?.id || 0, paths: p.remote_paths.join('\n'), excludes: p.remote_excludes.join('\n'), rdbMode: !p.remote_dbs.length ? 'none' : p.remote_dbs[0] === 'all' ? 'all' : 'some', rdbs: p.remote_dbs.filter((x) => x !== 'all') }
      : { origin: 'local', source_id: data.sources?.[0]?.id || 0, paths: '', excludes: '', rdbMode: 'all', rdbs: [] };
    const items = p?.remote_items || [];
    Object.assign(remote, { linkMode: {}, linkItems: items.filter((x) => !x.endsWith(':*')) });
    for (const [k] of linkKinds) remote.linkMode[k] = !p || !items.length || items.includes(k + ':*') ? 'all' : items.some((x) => x.startsWith(k + ':')) ? 'some' : 'none';
    if (items.length) remote.paths = items.filter((x) => x.startsWith('dir:/')).map((x) => x.slice(4)).join('\n');
    probe = null;
    sizes = null;
    plan = p
      ? { ...remote, ...p, source_id: remote.source_id, sitesMode: pick(p.sites), dbMode: pick(p.databases), mailMode: pick(p.mail), siteIds: p.sites.split(',').map(Number), dbIds: p.databases.split(',').map(Number), mailIds: p.mail.split(',').map(Number), dockerMode: pick(p.docker), dockerIds: pick(p.docker) === 'some' ? p.docker.split(',') : [], password: '', hadPassword: p.encrypt, error: '' }
      : { ...remote, id: 0, name: '', storage_id: data.storages[0].id, incremental: false, every: 6, frequency: 'daily', hour: 3, weekday: 0, keep: 7, enabled: true, sitesMode: 'all', dbMode: 'all', mailMode: 'all', dockerMode: dockerApps?.length ? 'all' : 'none', siteIds: [], dbIds: [], mailIds: [], dockerIds: [], encrypt: false, password: '', hadPassword: false, error: '' };
    showPw = false;
  }
  // An incremental copy can lie only where its parts can be read back one by one.
  const incStores = ['local', 'sftp', 's3'];
  const planStores = $derived((data?.storages || []).filter((s) => !plan?.incremental || incStores.includes(s.type)));
  const planSources = $derived((data?.sources || []).filter((x) => plan?.incremental || !isLinked(x)));
  const planSpace = $derived(storageOf(Number(plan?.storage_id))?.space);
  const planLinked = $derived(plan?.origin === 'remote' && isLinked(sourceOf(Number(plan.source_id))));
  const linkOptions = $derived({ site: (probe?.sites || []).map((x) => ['site:' + x.name, x.name, x.owner]), db: (probe?.dbs || []).map((x) => ['db:' + x.engine + ':' + x.name, x.name, x.engine === 'mysql' ? 'MySQL' : 'PostgreSQL']), mail: (probe?.mail || []).map((x) => ['mail:' + x.name, x.name, '']), dir: (probe?.dirs || []).map((x) => ['dir:' + x.name, x.name, '']) });
  // The journal of the run that made a copy; of one still being made it grows.
  let journal = $state(null);
  $effect(() => {
    const id = journal?.id;
    if (!id) return;
    let stop = false, timer;
    const read = async () => {
      let text;
      try {
        text = (await api.get(`/backups/${id}/log`)).log || t('bk.log_none');
      } catch (e) {
        text = errorText(e);
      }
      if (stop) return;
      journal.text = text;
      if (data?.backups?.find((b) => b.id === id)?.status === 'running') timer = setTimeout(read, 3000);
    };
    untrack(read);
    return () => {
      stop = true;
      clearTimeout(timer);
    };
  });
  const linkItemsOf = (kinds) =>
    kinds.flatMap(([k]) => (plan.linkMode[k] === 'all' ? [k + ':*'] : plan.linkMode[k] !== 'some' ? [] : k === 'dir' ? lines(plan.paths).map((x) => 'dir:' + (x.replace(/\/+$/, '') || '/')) : plan.linkItems.filter((x) => x.startsWith(k + ':'))));
  // Databases and mail have no folders to measure.
  const measured = $derived(planLinked ? linkItemsOf([['site'], ['dir']]) : []);
  const notAllowed = $derived(planLinked && probe?.dirs && plan.linkMode.dir === 'some' ? lines(plan.paths).filter((x) => !probe.dirs.some((d) => (x.replace(/\/+$/, '') + '/').startsWith(d.name + '/'))) : []);
  function setKind(inc) {
    plan.incremental = inc;
    if (!planSources.some((x) => x.id === Number(plan.source_id))) {
      plan.source_id = planSources[0]?.id || 0;
      if (!plan.source_id) plan.origin = 'local';
    }
    if (inc) {
      Object.assign(plan, { dockerMode: 'none', encrypt: true, keep: Math.max(plan.keep, 30) });
      if (!incStores.includes(storageOf(Number(plan.storage_id))?.type)) plan.storage_id = planStores[0]?.id;
      if (!plan.password) genPassword();
    } else if (plan.frequency === 'hourly') plan.frequency = 'daily';
  }
  let showPw = $state(false);
  function genPassword() {
    const abc = 'ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789';
    const r = crypto.getRandomValues(new Uint32Array(24));
    plan.password = Array.from(r, (x) => abc[x % abc.length]).join('');
    showPw = true;
  }
  function toggleId(list, id) {
    return list.includes(id) ? list.filter((x) => x !== id) : [...list, id];
  }
  async function savePlan(e) {
    e.preventDefault();
    const sel = (mode, ids) => (mode === 'some' ? ids.filter(Boolean).join(',') || 'none' : mode);
    const body = {
      name: plan.name.trim(),
      storage_id: Number(plan.storage_id),
      frequency: plan.frequency,
      hour: Number(plan.hour),
      weekday: Number(plan.weekday),
      incremental: plan.incremental,
      every: Number(plan.every) || 1,
      keep: Number(plan.keep),
      sites: sel(plan.sitesMode, plan.siteIds),
      databases: sel(plan.dbMode, plan.dbIds),
      mail: sel(plan.mailMode, plan.mailIds),
      docker: sel(plan.dockerMode, plan.dockerIds),
      source_id: plan.origin === 'remote' ? Number(plan.source_id) : null,
      remote_items: planLinked ? linkItemsOf(linkKinds) : [],
      remote_paths: plan.origin === 'remote' && !planLinked ? lines(plan.paths) : [],
      remote_excludes: plan.origin === 'remote' ? lines(plan.excludes) : [],
      remote_dbs: plan.origin !== 'remote' || plan.rdbMode === 'none' ? [] : plan.rdbMode === 'all' ? ['all'] : plan.rdbs,
      enabled: plan.enabled,
      encrypt: plan.encrypt,
      password: plan.encrypt ? plan.password : '',
    };
    try {
      if (plan.id) await api.put('/backups/plans/' + plan.id, body);
      else await api.post('/backups/plans', body);
      plan = null;
      toast(t('saved'));
      load();
    } catch (err) {
      plan.error = errorText(err);
    }
  }
  const lines = (v) => v.split('\n').map((x) => x.trim()).filter(Boolean);

  // What the other server has, for the plan form.
  let probe = $state(null);
  let probing = $state(false);
  let sizes = $state(null);
  let sizing = $state(false);
  async function loadProbe() {
    if (!plan || plan.origin !== 'remote' || !plan.source_id) return;
    probing = true;
    probe = null;
    sizes = null;
    try {
      probe = await api.get(`/backups/sources/${plan.source_id}/probe`);
    } catch (e) {
      probe = { error: errorText(e), paths: [], dbs: [] };
    } finally {
      probing = false;
    }
  }
  $effect(() => {
    if (plan?.origin === 'remote' && plan.source_id) loadProbe();
  });
  function addPath(d) {
    const l = lines(plan.paths);
    if (!l.includes(d)) plan.paths = [...l, d].join('\n');
  }
  async function measure() {
    sizing = true;
    try {
      sizes = await api.post(`/backups/sources/${plan.source_id}/size`, planLinked ? { items: measured, excludes: lines(plan.excludes) } : { paths: lines(plan.paths), excludes: lines(plan.excludes) });
    } catch (e) {
      sizes = { error: errorText(e) };
    } finally {
      sizing = false;
    }
  }
  const dbKey = (d) => d.engine + ':' + d.name;

  async function removePlan(p) {
    if (!(await confirmAction(t('bk.plan_delete_confirm', { n: p.name }), t('delete'), true))) return;
    try {
      await api.del('/backups/plans/' + p.id);
      load();
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }

  // ---- storages ----
  let storageDialog = $state(), appsDialog = $state();
  const noClouds = $derived(!!data && !data.cloud?.gdrive && !data.cloud?.dropbox);
  // The quick search leads here with ?setup=cloud.
  $effect(() => {
    if (data && appsDialog && new URLSearchParams(route.search).get('setup') === 'cloud') {
      appsDialog.open(data.cloud_apps);
      navigate('/backups', true);
    }
  });
  let clients = $state(null);
  $effect(() => {
    if (data && !clients) clients = { ...data.clients };
  });
  async function saveClients() {
    const was = { ...data.clients };
    try {
      data.clients = await api.put('/backups/settings', { own: clients.own, see: clients.see, local: Math.min(30, Math.max(0, Math.trunc(Number(clients.local)) || 0)) });
      toast(t('saved'));
    } catch (e) {
      data.clients = was;
      toast(errorText(e), 'error');
    }
    clients = { ...data.clients };
  }
  // ---- source servers ----
  let srcEd = $state(null);
  function openSource(x) {
    srcEd = x
      ? { id: x.id, name: x.name, ...x.config, publicKey: x.public_key || '', auth: x.config.key ? 'key' : 'password', error: '', busy: false, hostKey: '' }
      : { id: 0, name: '', host: '', port: 22, user: 'root', password: '', key: '', sudo: false, db_user: '', db_password: '', db_host: '', db_port: '', publicKey: '', auth: 'generate', error: '', busy: false, hostKey: '' };
    if (!x) newKey();
  }
  async function newKey() {
    try {
      const k = await api.post('/backups/sources/key');
      srcEd.key = k.private_key;
      srcEd.publicKey = k.public_key;
    } catch (e) {
      srcEd.error = errorText(e);
    }
  }
  async function saveSource(e, trust = '') {
    e?.preventDefault();
    srcEd.busy = true;
    srcEd.error = '';
    const c = srcEd;
    const config = { host: c.host.trim(), port: Number(c.port) || 22, user: c.user.trim(), password: c.auth === 'password' ? c.password : '', key: c.auth === 'password' ? '' : c.key, sudo: c.sudo,
      db_user: (c.db_user || '').trim(), db_password: c.db_password || '', db_host: (c.db_host || '').trim(), db_port: Number(c.db_port) || 0 };
    const body = { name: c.name.trim(), config };
    if (trust) body.trust_host_key = trust;
    try {
      const res = c.id ? await api.put('/backups/sources/' + c.id, body) : await api.post('/backups/sources', body);
      srcEd = null;
      toast(t('bk.src.ok', { h: res.probe.hostname, n: res.probe.dbs?.length || 0 }));
      load();
    } catch (err) {
      if (err.code === 'host_key_unknown') srcEd.hostKey = err.message || '';
      else srcEd.error = errorText(err);
    } finally {
      if (srcEd) srcEd.busy = false;
    }
  }
  let linkEd = $state(null);
  function openLinked(x) {
    linkEd = x ? { id: x.id, name: x.name, key: '', address: x.config.host + ':' + x.config.port, max_gb: x.max_gb || '', error: '', busy: false } : { id: 0, name: '', key: '', address: '', max_gb: '', error: '', busy: false };
  }
  async function saveLinked(e) {
    e.preventDefault();
    const c = linkEd;
    c.busy = true;
    c.error = '';
    const body = { name: c.name.trim(), key: c.key.trim(), address: c.address.trim(), max_gb: Math.max(0, Math.trunc(Number(c.max_gb)) || 0) };
    try {
      const { list } = c.id ? await api.put('/backups/sources/link/' + c.id, body) : await api.post('/backups/sources/link', body);
      linkEd = null;
      toast(t('bk.link.ok', { h: list.host, s: list.sites.length, d: list.dbs.length, m: list.mail.length, f: list.dirs?.length || 0 }), 'info', 6000);
      load();
    } catch (err) {
      c.error = errorText(err);
    } finally {
      if (linkEd) linkEd.busy = false;
    }
  }
  async function removeSource(x) {
    if (!(await confirmAction(t('bk.src.delete_confirm', { n: x.name }), t('delete'), true))) return;
    try {
      await api.del('/backups/sources/' + x.id);
      load();
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }
  function copyText(v) {
    navigator.clipboard?.writeText(v);
    toast(t('copied'));
  }

  async function removeStorage(s) {
    if (!(await confirmAction(t('bk.storage_delete_confirm', { n: s.name }), t('delete'), true))) return;
    try {
      await api.del('/backups/storages/' + s.id);
      load();
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }
  const domain = $derived(new URLSearchParams(route.search).get('domain'));
  const matching = $derived((data?.backups || []).filter(b =>
    !domain || b.items?.some(it => it.kind === 'site' && it.domain === domain)));
</script>

<div class="page">
  <div class="page-head">
    <p>{t('bk.intro')}</p>
    {#if data}<button class="btn primary" onclick={() => openPlan(null)}><Plus size={17} aria-hidden="true" />{t('bk.plan_create')}</button>{/if}
  </div>
  {#if error}<div class="callout crit" role="alert">{errorText(error)}</div>{/if}

  {#if data}
    {#if domain}{@render copies()}{/if}
    <BackupLinks part="asks" asks={data.asks} reload={load} />
    {#if noClouds}
      <div class="callout clouds">
        <span class="logos"><CloudLogo type="gdrive" size={24} /><CloudLogo type="dropbox" size={24} /></span>
        <div class="ctext">
          <strong>{t('bk.apps.offer')}</strong>
          <span class="muted small block">{t('bk.apps.offer_text')}</span>
        </div>
        <button class="btn" onclick={() => appsDialog.open(data.cloud_apps)}>{t('bk.apps.set_up')}</button>
      </div>
    {/if}
    <BackupSpace storages={data.storages} />
    <section class="panel">
      <div class="panel-head"><h2>{t('bk.plans')}</h2></div>
      {#if !data.plans.length}
        <div class="panel-body empty"><Archive size={26} aria-hidden="true" /><p>{t('bk.no_plans')}</p></div>
      {:else}
        <table class="table">
          <thead>
            <tr><th>{t('bk.plan')}</th><th>{t('bk.schedule')}</th><th>{t('bk.what')}</th><th>{t('bk.storage')}</th><th>{t('bk.next')}</th><th><span class="sr-only">{t('edit')}</span></th></tr>
          </thead>
          <tbody>
            {#each data.plans as p (p.id)}
              {@const st = storageOf(p.storage_id)}
              <tr class:off={!p.enabled}>
                <td><strong>{p.name}</strong>{#if p.encrypt}<span class="lock" title={t('bk.encrypted')}><Lock size={13} aria-label={t('bk.encrypted')} /></span>{/if}<span class="muted small block">{p.incremental ? t('bk.inc.name') + ' · ' : ''}{t('bk.keep_n', { n: p.keep })}</span>
                  {#if p.check_error}<span class="bad small vfy" title={p.check_error}><ShieldAlert size={13} aria-hidden="true" />{t('bk.inc.bad', { d: dateTime(p.checked_at) })}</span>
                  {:else if p.tried_at}<span class="muted small vfy"><ShieldCheck size={13} aria-hidden="true" />{t('bk.inc.tried', { d: dateTime(p.tried_at) })}</span>
                  {:else if p.incremental}<span class="muted small block">{t('bk.inc.not_yet')}</span>{/if}</td>
                <td data-label={t('bk.schedule')}>{when(p)}</td>
                <td data-label={t('bk.what')}>{#if p.source_id}<span class="stor"><MonitorCloud size={15} aria-hidden="true" />{whatText(p)}</span>{:else}{whatText(p)}{/if}</td>
                <td data-label={t('bk.storage')}><span class="stor"><CloudLogo type={st?.type} size={15} />{st?.name}</span></td>
                <td data-label={t('bk.next')} class="small">{p.next_run_at ? dateTime(p.next_run_at) : '—'}</td>
                <td class="actions">
                  <button class="btn sm ghost icon" onclick={() => runPlan(p)} disabled={data.busy?.includes(p.name)} aria-label="{t('bk.run_now')}: {p.name}" title={t('bk.run_now')}>
                    {#if data.busy?.includes(p.name)}<LoaderCircle size={15} class="spin" aria-hidden="true" />{:else}<Play size={15} aria-hidden="true" />{/if}
                  </button>
                  {#if p.incremental}<button class="btn sm ghost icon" onclick={() => verifyPlan(p)} disabled={data.busy?.includes(p.name)} aria-label="{t('bk.inc.check')}: {p.name}" title={t('bk.inc.check')}><ShieldCheck size={15} aria-hidden="true" /></button>{/if}
                  <button class="btn sm ghost icon" onclick={() => openPlan(p)} aria-label="{t('edit')}: {p.name}" title={t('edit')}><Pencil size={15} aria-hidden="true" /></button>
                  <button class="btn sm ghost icon" onclick={() => removePlan(p)} aria-label="{t('delete')}: {p.name}" title={t('delete')}><Trash2 size={15} aria-hidden="true" /></button>
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      {/if}
    </section>

    {#snippet copies()}
    <section class="panel">
      <div class="panel-head">
        <h2>{t('bk.copies')}{domain ? ' · ' + domain : ''}</h2>
        {#if domain}<a class="btn sm" href="/backups" use:link>{t('ui.all_bk')}</a>{/if}
      </div>
      {#if !matching.length}
        <p class="panel-body muted">{t('bk.no_copies')}</p>
      {:else}
        <ul class="runs">
          {#each matching as b (b.id)}
            {@const st = storageOf(b.storage_id)}
            <li>
              <div class="run">
                <button class="runhead" onclick={() => (openRun = openRun === b.id ? 0 : b.id)} aria-expanded={openRun === b.id}>
                  <ChevronDown size={16} aria-hidden="true" class={openRun === b.id ? 'rot' : ''} />
                  <span class="rdate">{dateTime(b.created_at)}</span>
                  <span class="muted small">{b.plan_name || '—'}</span>
                  {#if b.encrypted}<span class="lock" title={t('bk.encrypted')}><Lock size={13} aria-label={t('bk.encrypted')} /></span>{/if}
                </button>
                <span class="stor small"><CloudLogo type={st?.type} size={14} />{b.storage}</span>
                <span class="small num">{bytes(domain ? b.items.find(it => it.kind === 'site' && it.domain === domain)?.size : b.size)}</span>
                <span class="bst {b.status}">
                  {#if b.status === 'running' || b.status === 'deleting'}<LoaderCircle size={14} class="spin" aria-hidden="true" />{/if}{t('bk.status.' + b.status)}
                </span>
                {#if !domain}<button class="btn sm ghost icon" onclick={() => removeRun(b)} disabled={b.status === 'running' || b.status === 'deleting'} aria-label="{t('delete')}: {dateTime(b.created_at)}" title={t('delete')}><Trash2 size={15} aria-hidden="true" /></button>{/if}
              </div>
              {#if b.error}<p class="rerr small">{b.error.includes('connect the account again') ? t('bk.c.reconnect') : b.error}</p>{/if}
              {#if openRun === b.id}
                {#if !domain && !b.by_admin}<div class="jr"><button class="btn sm ghost" onclick={() => (journal = { id: b.id, title: dateTime(b.created_at) })}><ScrollText size={14} aria-hidden="true" />{t('bk.log')}</button></div>{/if}
                <ul class="items">
                  {#each b.items.filter(it => !domain || (it.kind === 'site' && it.domain === domain)) as it}
                    <li>
                      <span class="iname">{it.kind === 'db' || it.kind === 'rdb' || it.kind === 'sdb' ? it.db : it.kind === 'docker' ? it.app : it.domain}<span class="muted small eng">{it.kind === 'site' || it.kind === 'ssite' ? t('bk.files') : it.kind === 'rdir' || it.kind === 'sdir' ? t('bk.src.folder') : it.kind === 'mail' || it.kind === 'smail' ? t('nav.mail') : it.kind === 'docker' ? 'Docker' : it.engine === 'mysql' ? 'MySQL' : 'PostgreSQL'}</span></span>
                      {#if it.error}
                        <span class="bad small">{it.error}</span>
                      {:else}
                        <span class="small num muted">{#if it.snap}{t('bk.inc.new', { n: bytes(it.size), all: bytes(it.full) })}{:else}{bytes(it.size)}{/if}</span>
                        <span class="iact">
                          {#if linkedKinds.includes(it.kind)}
                            {#if linkedServers.length}<button class="btn sm ghost" onclick={() => openOffer(b, it)} disabled={b.status === 'running'}><Undo2 size={14} aria-hidden="true" />{t('bk.offer.button')}</button>{/if}
                          {:else if it.kind !== 'rdir' && it.kind !== 'rdb'}
                            <button class="btn sm ghost" onclick={() => restore(b, it)} disabled={b.status === 'running'}><RotateCcw size={14} aria-hidden="true" />{t('bk.restore')}</button>
                          {/if}
                          {#if b.encrypted && !b.incremental}
                            <button class="btn sm ghost" onclick={() => download(b, it, false)} aria-label="{t('bk.download_enc')}: {it.file}" title={t('bk.download_enc')}><FileLock2 size={14} aria-hidden="true" />.age</button>
                            <button class="btn sm ghost" onclick={() => download(b, it, true)} aria-label="{t('bk.download_plain')}: {it.file}" title={t('bk.download_plain')}><Download size={14} aria-hidden="true" />{t('bk.dl_plain')}</button>
                          {:else}
                            <button class="btn sm ghost icon" onclick={() => download(b, it, b.incremental)} aria-label="{t('files.download')}: {it.file}" title={t('files.download')}><Download size={14} aria-hidden="true" /></button>
                          {/if}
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

    {#if data.offers.length}
      <section class="panel">
        <div class="panel-head"><h2>{t('bk.offer.title')}</h2></div>
        <ul class="stores">
          {#each data.offers as o (o.id)}
            <li>
              <Undo2 size={20} aria-hidden="true" />
              <div class="sinfo">
                <strong>{o.name}</strong> <span class="muted small">→ {o.server}</span>
                <span class="muted small block">{dateTime(o.created_at)} · {t('bk.offer.st.' + o.status)}</span>
                {#if o.error}<span class="bad small block">{o.error}</span>{/if}
              </div>
              {#if o.status !== 'approved' && o.status !== 'running'}<button class="btn sm ghost icon" onclick={() => dropOffer(o)} aria-label="{t(o.status === 'waiting' ? 'cancel' : 'delete')}: {o.name}" title={t(o.status === 'waiting' ? 'cancel' : 'delete')}><X size={15} aria-hidden="true" /></button>{/if}
            </li>
          {/each}
        </ul>
      </section>
    {/if}

    <section class="panel">
      <div class="panel-head">
        <h2>{t('bk.storages')}</h2>
        <div class="hbtns">
          <button class="btn sm" onclick={() => appsDialog.open(data.cloud_apps)}><Plug size={15} aria-hidden="true" />{t('bk.apps.button')}</button>
          <button class="btn sm" onclick={() => storageDialog.open(null)}><Plus size={15} aria-hidden="true" />{t('bk.storage_add')}</button>
        </div>
      </div>
      <ul class="stores">
        {#each data.storages as s (s.id)}
          <li>
            <CloudLogo type={s.type} size={20} />
            <div class="sinfo">
              <strong>{s.name}</strong>
              <span class="muted small block">
                {#if s.type === 'local'}/var/backups/sova{:else if s.type === 'sftp'}sftp://{s.config.user}@{s.config.host}{s.config.port && s.config.port !== 22 ? ':' + s.config.port : ''}/{s.config.path}{:else if s.type !== 's3'}{s.config.account} · {s.config.path}{:else}s3://{s.config.bucket}/{s.config.prefix}{s.config.endpoint ? ' · ' + s.config.endpoint : ''}{/if}
              </span>
            </div>
            {#if s.type !== 'local'}
              <button class="btn sm ghost icon" onclick={() => storageDialog.open(s)} aria-label="{t('edit')}: {s.name}" title={t('edit')}><Pencil size={15} aria-hidden="true" /></button>
              <button class="btn sm ghost icon" onclick={() => removeStorage(s)} aria-label="{t('delete')}: {s.name}" title={t('delete')}><Trash2 size={15} aria-hidden="true" /></button>
            {:else}
              <span class="muted small lhint">{t('bk.local_hint')}</span>
            {/if}
          </li>
        {/each}
      </ul>
    </section>
    {#if clients}
      <section class="panel">
        <div class="panel-head"><h2>{t('bk.clients.title')}</h2></div>
        <div class="panel-body clients">
          <label class="check"><input type="checkbox" bind:checked={clients.see} onchange={saveClients} /><span>{t('bk.clients.see')}<span class="muted small block">{t('bk.clients.see_hint')}</span></span></label>
          <label class="check"><input type="checkbox" bind:checked={clients.own} onchange={saveClients} /><span>{t('bk.clients.own')}<span class="muted small block">{t('bk.clients.own_hint')}</span></span></label>
          {#if clients.own}
            <label class="field local"><span>{t('bk.clients.local')}</span><input type="number" min="0" max="30" bind:value={clients.local} onchange={saveClients} /><span class="hint">{t('bk.clients.local_hint')}</span></label>
          {/if}
        </div>
        {#if data.clients_have?.length}
          <table class="table">
            <thead><tr><th>{t('bk.clients.who')}</th><th>{t('bk.plans')}</th><th>{t('bk.copies')}</th><th>{t('bk.clients.disk')}</th></tr></thead>
            <tbody>
              {#each data.clients_have as c (c.login)}
                <tr><td><strong>{c.login}</strong></td><td data-label={t('bk.plans')}>{c.plans}</td><td data-label={t('bk.copies')}>{c.copies}</td><td data-label={t('bk.clients.disk')}>{bytes(c.local)}</td></tr>
              {/each}
            </tbody>
          </table>
        {/if}
      </section>
    {/if}
    <section class="panel">
      <div class="panel-head">
        <h2>{t('bk.src.title')}</h2>
        <div class="hbtns">
          <button class="btn sm" onclick={() => openLinked(null)}><KeyRound size={15} aria-hidden="true" />{t('bk.link.add')}</button>
          <button class="btn sm" onclick={() => openSource(null)}><Plus size={15} aria-hidden="true" />{t('bk.link.add_ssh')}</button>
        </div>
      </div>
      {#if !data.sources?.length}
        <p class="panel-body muted">{t('bk.src.empty')}</p>
      {:else}
        <ul class="stores">
          {#each data.sources as x (x.id)}
            <li>
              <MonitorCloud size={20} aria-hidden="true" />
              <div class="sinfo">
                <strong>{x.name}</strong>
                <span class="muted small block">{#if isLinked(x)}SOVA · {x.config.host}:{x.config.port}{x.max_gb ? ' · ' + t('bk.link.max_n', { n: x.max_gb }) : ''}{:else}ssh://{x.config.user}@{x.config.host}{x.config.port && x.config.port !== 22 ? ':' + x.config.port : ''}{x.config.sudo ? ' (sudo)' : ''}{/if}</span>
              </div>
              <button class="btn sm ghost icon" onclick={() => (isLinked(x) ? openLinked(x) : openSource(x))} aria-label="{t('edit')}: {x.name}" title={t('edit')}><Pencil size={15} aria-hidden="true" /></button>
              <button class="btn sm ghost icon" onclick={() => removeSource(x)} aria-label="{t('delete')}: {x.name}" title={t('delete')}><Trash2 size={15} aria-hidden="true" /></button>
            </li>
          {/each}
        </ul>
      {/if}
    </section>
    <BackupLinks part="keys" keys={data.keys} reload={load} />
  {:else if !error}
    <p class="muted">{t('loading')}</p>
  {/if}
  <NoticeTable cats={['backups']} />
</div>

<Dialog open={!!journal} title="{t('bk.log')}: {journal?.title || ''}" wide onclose={() => (journal = null)}>
  <pre class="journal small">{journal?.text ?? t('loading')}</pre>
</Dialog>

{#snippet measuring(nothing)}
        <div class="measure">
          <button type="button" class="btn sm" onclick={measure} disabled={sizing || nothing}>
            {#if sizing}<LoaderCircle size={14} class="spin" aria-hidden="true" />{:else}<Ruler size={14} aria-hidden="true" />{/if}{t('bk.src.measure')}
          </button>
          {#if sizes?.error}<span class="error small">{sizes.error}</span>
          {:else if sizes}
            <span class="small">{#each Object.entries(sizes) as [d, n], i}{i ? ', ' : ''}<code>{d}</code> {bytes(n)}{/each} · {t('bk.src.total')} <strong>{bytes(Object.values(sizes).reduce((a, b) => a + b, 0))}</strong></span>
            <span class="muted small">{t('bk.src.size_hint')}</span>
          {/if}
        </div>
{/snippet}

<Dialog open={!!plan} onclose={() => (plan = null)} title={plan?.id ? t('bk.plan_edit') : t('bk.plan_create')}>
  {#if plan}
    <form id="plan-form" class="form" onsubmit={savePlan}>
      <label class="field"><span>{t('bk.plan_name')}</span><input bind:value={plan.name} required maxlength="80" placeholder={t('bk.plan_name_ph')} /></label>
      {#if plan.id}
        {#if plan.incremental}<p class="muted small nom">{t('bk.inc.name')}. {t('bk.inc.about')}</p>{/if}
      {:else}
        <fieldset class="sel">
          <legend>{t('bk.inc.kind')}</legend>
          <div class="seg">
            <label class:on={!plan.incremental}><input type="radio" name="bk-kind" checked={!plan.incremental} onchange={() => setKind(false)} />{t('bk.inc.full')}</label>
            <label class:on={plan.incremental}><input type="radio" name="bk-kind" checked={plan.incremental} onchange={() => setKind(true)} />{t('bk.inc.name')}</label>
          </div>
          <span class="muted small block">{t(plan.incremental ? 'bk.inc.about' : 'bk.inc.full_about')}</span>
        </fieldset>
      {/if}
      <div class="grid2">
        <label class="field">
          <span>{t('bk.schedule')}</span>
          <select bind:value={plan.frequency}>
            {#each plan.incremental ? ['hourly', 'daily', 'weekly', 'manual'] : ['daily', 'weekly', 'manual'] as f}<option value={f}>{t('bk.freq.' + f)}</option>{/each}
          </select>
        </label>
        {#if plan.frequency === 'hourly'}
          <label class="field">
            <span>{t('bk.inc.every')}</span>
            <select bind:value={plan.every}>{#each [1, 2, 3, 4, 6, 8, 12] as h}<option value={h}>{h}</option>{/each}</select>
          </label>
        {/if}
        {#if plan.frequency !== 'manual' && plan.frequency !== 'hourly'}
          <label class="field">
            <span>{t('bk.hour')}</span>
            <select bind:value={plan.hour}>{#each Array.from({ length: 24 }, (_, i) => i) as h}<option value={h}>{String(h).padStart(2, '0')}:00</option>{/each}</select>
          </label>
        {/if}
        {#if plan.frequency === 'weekly'}
          <label class="field">
            <span>{t('bk.weekday')}</span>
            <select bind:value={plan.weekday}>{#each weekdays as d}<option value={d}>{t('bk.wd.' + d)}</option>{/each}</select>
          </label>
        {/if}
        <label class="field"><span>{t('bk.keep')}</span><input type="number" min="1" max="365" bind:value={plan.keep} required /></label>
      </div>
      <label class="field">
        <span>{t('bk.storage')}</span>
        <select bind:value={plan.storage_id}>{#each planStores as s}<option value={s.id}>{s.name}</option>{/each}</select>
        {#if planSpace?.total}<span class="hint {spaceLevel(planSpace)}">{t('bk.space.free', { f: bytes(planSpace.free), t: bytes(planSpace.total) })}</span>{/if}
        {#if plan.incremental}<span class="hint">{t(storageOf(Number(plan.storage_id))?.type === 'local' ? 'bk.inc.local' : 'bk.inc.stores')}</span>{/if}
      </label>
      {#if planSources.length}
        <fieldset class="sel">
          <legend>{t('bk.src.origin')}</legend>
          <div class="seg">
            <label class:on={plan.origin === 'local'}><input type="radio" bind:group={plan.origin} value="local" />{t('bk.src.this')}</label>
            <label class:on={plan.origin === 'remote'}><input type="radio" bind:group={plan.origin} value="remote" />{t('bk.src.other')}</label>
          </div>
          {#if plan.incremental && plan.origin === 'remote'}<span class="muted small block">{t(planLinked ? 'bk.link.about' : 'bk.inc.remote')}</span>{/if}
        </fieldset>
      {/if}
      {#if plan.origin === 'remote'}
        <label class="field">
          <span>{t('bk.src.server')}</span>
          <select bind:value={plan.source_id}>{#each planSources as x}<option value={x.id}>{x.name}</option>{/each}</select>
        </label>
        {#if probing}<p class="muted small busy"><LoaderCircle size={14} class="spin" aria-hidden="true" />{t('bk.src.probing')}</p>{/if}
        {#if probe?.error}<p class="error">{probe.error}</p>{/if}
        {#if planLinked}
          {#each linkKinds as [k, name]}
            <fieldset class="sel">
              <legend>{t('bk.what_' + name)}</legend>
              <div class="seg">
                {#each ['all', 'some', 'none'] as m}<label class:on={plan.linkMode[k] === m}><input type="radio" bind:group={plan.linkMode[k]} value={m} />{t('bk.sel.' + m)}</label>{/each}
              </div>
              {#if plan.linkMode[k] === 'some' && k !== 'dir'}
                <div class="picks">
                  {#each [...linkOptions[k], ...plan.linkItems.filter((x) => x.startsWith(k + ':') && !linkOptions[k].some((o) => o[0] === x)).map((x) => [x, x.split(':').pop(), probing ? '' : t('bk.link.gone')])] as [id, label, note]}
                    <label class="check"><input type="checkbox" checked={plan.linkItems.includes(id)} onchange={() => (plan.linkItems = toggleId(plan.linkItems, id))} /><span>{label}{#if note}{' '}<span class="muted small">{note}</span>{/if}</span></label>
                  {/each}
                </div>
              {/if}
              {#if k === 'dir'}
                {#if probe && !probe.error && !linkOptions.dir.length}<p class="muted small nom">{t('bk.link.no_dirs')}</p>
                {:else if linkOptions.dir.length && plan.linkMode.dir !== 'some'}<p class="muted small nom">{t('bk.link.allowed')} {linkOptions.dir.map((x) => x[1]).join(', ')}</p>{/if}
                {#if plan.linkMode.dir === 'some'}
                  <textarea rows="4" bind:value={plan.paths} spellcheck="false" placeholder="/etc" aria-label={t('bk.what_dirs')}></textarea>
                  <span class="muted small">{t('bk.link.paths_hint')}</span>
                  {#if linkOptions.dir.length}<div class="chips picked">{#each linkOptions.dir as [, d]}<button type="button" class="btn sm" onclick={() => addPath(d)} disabled={lines(plan.paths).includes(d)}><Plus size={13} aria-hidden="true" />{d}</button>{/each}</div>{/if}
                  {#if notAllowed.length}<p class="error small nom">{t('bk.link.not_allowed', { d: notAllowed.join(', ') })}</p>{/if}
                {/if}
              {/if}
            </fieldset>
          {/each}
          <label class="field">
            <span>{t('bk.src.excludes')}</span>
            <textarea rows="4" bind:value={plan.excludes} spellcheck="false" placeholder={'*.log\n/var/www/site/data/cache'}></textarea>
            <span class="hint">{t('bk.link.excludes_hint')}</span>
            {#if probe?.excludes?.length}<span class="hint">{t('bk.link.key_excludes', { d: probe.excludes.join(', ') })}</span>{/if}
            {#if probe && !probe.error && !probe.excludes && lines(plan.excludes).length}<span class="hint warn">{t('bk.link.old_panel')}</span>{/if}
          </label>
          {@render measuring(!measured.length)}
        {:else}
        <label class="field">
          <span>{t('bk.src.paths')}</span>
          <textarea rows="4" bind:value={plan.paths} spellcheck="false" placeholder="/var/www"></textarea>
          <span class="hint">{t('bk.src.paths_hint')}</span>
        </label>
        {#if probe?.paths?.length}
          <div class="chips">{#each probe.paths as d}<button type="button" class="btn sm" onclick={() => addPath(d)} disabled={lines(plan.paths).includes(d)}><Plus size={13} aria-hidden="true" />{d}</button>{/each}</div>
        {/if}
        <label class="field">
          <span>{t('bk.src.excludes')}</span>
          <textarea rows="3" bind:value={plan.excludes} spellcheck="false" placeholder={'*.log\n/var/www/site/data/cache'}></textarea>
          <span class="hint">{t('bk.src.excludes_hint')}</span>
        </label>
        {@render measuring(!lines(plan.paths).length)}
        <fieldset class="sel">
          <legend>{t('bk.what_dbs')}</legend>
          <div class="seg">
            {#each ['all', 'some', 'none'] as m}<label class:on={plan.rdbMode === m}><input type="radio" bind:group={plan.rdbMode} value={m} />{t('bk.sel.' + m)}</label>{/each}
          </div>
          {#if probe?.db_error}<p class="muted small">{probe.db_error}</p>{/if}
          {#if plan.rdbMode === 'some'}
            <div class="picks">
              {#each probe?.dbs || [] as d}
                <label class="check"><input type="checkbox" checked={plan.rdbs.includes(dbKey(d))} onchange={() => (plan.rdbs = toggleId(plan.rdbs, dbKey(d)))} /><span>{d.name} <span class="muted small">{d.engine === 'mysql' ? 'MySQL' : 'PostgreSQL'}, {bytes(d.size_mb * 1048576)}</span></span></label>
              {/each}
            </div>
          {/if}
        </fieldset>
        {/if}
      {:else}
      {#each [['sites', 'sitesMode', 'siteIds', sites.map((s) => [s.id, s.domain])], ['dbs', 'dbMode', 'dbIds', dbs.map((d) => [d.id, d.name])], ['mail', 'mailMode', 'mailIds', mailDomains.map((d) => [d.id, d.name])], ...(!plan.incremental && (dockerApps || plan.dockerMode !== 'none') ? [['docker', 'dockerMode', 'dockerIds', [...new Set([...(dockerApps || []), ...plan.dockerIds])].map((n) => [n, n])]] : [])] as [kind, modeKey, idsKey, options]}
        <fieldset class="sel">
          <legend>{t('bk.what_' + kind)}</legend>
          <div class="seg">
            {#each ['all', 'some', 'none'] as m}
              <label class:on={plan[modeKey] === m}><input type="radio" bind:group={plan[modeKey]} value={m} />{t('bk.sel.' + m)}</label>
            {/each}
          </div>
          {#if plan[modeKey] === 'some'}
            <div class="picks">
              {#each options as [id, label]}
                <label class="check"><input type="checkbox" checked={plan[idsKey].includes(id)} onchange={() => (plan[idsKey] = toggleId(plan[idsKey], id))} /><span>{label}</span></label>
              {/each}
            </div>
          {/if}
          {#if kind === 'docker' && plan.dockerMode !== 'none'}<p class="muted small">{t('bk.docker_hint')}</p>{/if}
        </fieldset>
      {/each}
      {/if}
      {#if !plan.incremental}
      <label class="check">
        <input type="checkbox" bind:checked={plan.encrypt} />
        <span>{t('bk.encrypt')}<span class="muted small block">{t('bk.encrypt_hint')}</span></span>
      </label>
      {/if}
      {#if plan.encrypt}
        <label class="field">
          <span>{t(plan.incremental ? 'bk.inc.password_label' : 'bk.password')}</span>
          <div class="pwrow">
            <input
              type={showPw ? 'text' : 'password'}
              bind:value={plan.password}
              autocomplete="new-password"
              spellcheck="false"
              minlength="8"
              maxlength="200"
              required={!plan.hadPassword}
              placeholder={plan.hadPassword ? t('bk.password_keep') : ''}
            />
            <button type="button" class="btn ghost icon" onclick={() => (showPw = !showPw)} aria-label={showPw ? t('bk.password_hide') : t('bk.password_show')} title={showPw ? t('bk.password_hide') : t('bk.password_show')}>
              {#if showPw}<EyeOff size={16} aria-hidden="true" />{:else}<Eye size={16} aria-hidden="true" />{/if}
            </button>
            <button type="button" class="btn ghost icon" onclick={genPassword} aria-label={t('bk.password_gen')} title={t('bk.password_gen')}><Dices size={16} aria-hidden="true" /></button>
          </div>
          <span class="hint" class:warn={plan.incremental}>{t(plan.incremental ? 'bk.inc.password' : 'bk.password_hint')}</span>
        </label>
      {/if}
      <label class="check"><input type="checkbox" bind:checked={plan.enabled} /><span>{t('cron.enabled')}</span></label>
      {#if plan.error}<p class="error" role="alert">{plan.error}</p>{/if}
    </form>
  {/if}
  {#snippet actions()}
    <button class="btn" onclick={() => (plan = null)}>{t('cancel')}</button>
    <button class="btn primary" form="plan-form">{t('save')}</button>
  {/snippet}
</Dialog>

<StorageDialog bind:this={storageDialog} admin cloud={data?.cloud} onsaved={load} onapps={() => appsDialog.open(data.cloud_apps)} />
<CloudApps bind:this={appsDialog} onsaved={async (fresh) => { await load(); if (fresh) storageDialog.open(null); }} />

<Dialog open={!!linkEd} onclose={() => (linkEd = null)} title={t(linkEd?.id ? 'bk.src.edit' : 'bk.link.title')}>
  {#if linkEd}
    <form id="link-form" class="form" onsubmit={saveLinked}>
      <p class="muted small">{t('bk.link.intro')}</p>
      <label class="field"><span>{t('bk.storage_name')}</span><input bind:value={linkEd.name} required maxlength="80" /></label>
      <label class="field">
        <span>{t('bk.link.key')}</span>
        <textarea rows="3" bind:value={linkEd.key} required={!linkEd.id} spellcheck="false" autocapitalize="none" placeholder={linkEd.id ? t('bk.link.key_keep') : 'sova_backup.…'}></textarea>
      </label>
      <label class="field"><span>{t('bk.link.address')}</span><input bind:value={linkEd.address} spellcheck="false" autocapitalize="none" placeholder={t('bk.link.address_ph')} /><span class="hint">{t('bk.link.address_hint')}</span></label>
      <label class="field"><span>{t('bk.link.max')}</span><input type="number" min="0" max="1000000" bind:value={linkEd.max_gb} placeholder={t('bk.link.max_none')} /><span class="hint">{t('bk.link.max_hint')}</span></label>
      {#if linkEd.error}<p class="error" role="alert">{linkEd.error}</p>{/if}
    </form>
  {/if}
  {#snippet actions()}
    <button class="btn" onclick={() => (linkEd = null)}>{t('cancel')}</button>
    <button class="btn primary" form="link-form" disabled={linkEd?.busy}>{#if linkEd?.busy}<LoaderCircle size={15} class="spin" aria-hidden="true" />{/if}{t('bk.check_save')}</button>
  {/snippet}
</Dialog>

<Dialog open={!!offer} onclose={() => (offer = null)} title={t('bk.offer.dialog')}>
  {#if offer}
    <form id="offer-form" class="form" onsubmit={sendOffer}>
      <p>{t('bk.offer.text', { n: offer.name, d: dateTime(offer.b.created_at) })}</p>
      <label class="field"><span>{t('bk.src.server')}</span><select bind:value={offer.source_id}>{#each linkedServers as x}<option value={x.id}>{x.name}</option>{/each}</select><span class="hint">{t('bk.offer.new_server')}</span></label>
      {#if offer.error}<p class="error" role="alert">{offer.error}</p>{/if}
    </form>
  {/if}
  {#snippet actions()}
    <button class="btn" onclick={() => (offer = null)}>{t('cancel')}</button>
    <button class="btn primary" form="offer-form" disabled={offer?.busy}>{#if offer?.busy}<LoaderCircle size={15} class="spin" aria-hidden="true" />{/if}{t('bk.offer.send')}</button>
  {/snippet}
</Dialog>

<Dialog open={!!srcEd} onclose={() => (srcEd = null)} title={srcEd?.id ? t('bk.src.edit') : t('bk.src.add')}>
  {#if srcEd}
    {#if srcEd.hostKey}
      <div class="form">
        <p>{t('bk.host_key_text', { h: srcEd.host })}</p>
        <code class="hk">{srcEd.hostKey}</code>
        <p class="muted small">{t('bk.host_key_hint')}</p>
      </div>
    {:else}
      <form id="src-form" class="form" onsubmit={saveSource}>
        <p class="muted small">{t('bk.src.intro')}</p>
        <label class="field"><span>{t('bk.storage_name')}</span><input bind:value={srcEd.name} required maxlength="80" /></label>
        <div class="grid2">
          <label class="field"><span>{t('db.host')}</span><input bind:value={srcEd.host} required spellcheck="false" autocapitalize="none" placeholder="203.0.113.10" /></label>
          <label class="field"><span>{t('db.port')}</span><input type="number" min="1" max="65535" bind:value={srcEd.port} /></label>
          <label class="field"><span>{t('db.user')}</span><input bind:value={srcEd.user} required spellcheck="false" autocapitalize="none" /></label>
        </div>
        {#if srcEd.user.trim() !== 'root'}
          <label class="check"><input type="checkbox" bind:checked={srcEd.sudo} /><span>{t('bk.src.sudo')}<span class="muted small block">{t('bk.src.sudo_hint')}</span></span></label>
        {/if}
        <div class="seg">
          {#each ['generate', 'key', 'password'] as a}<label class:on={srcEd.auth === a}><input type="radio" bind:group={srcEd.auth} value={a} onchange={() => a === 'generate' && !srcEd.publicKey && newKey()} />{t('bk.src.auth.' + a)}</label>{/each}
        </div>
        {#if srcEd.auth === 'generate'}
          <div class="field">
            <span>{t('bk.src.pubkey')}</span>
            {#if srcEd.publicKey}
              <div class="pwrow"><code class="hk">{srcEd.publicKey}</code><button type="button" class="btn ghost icon" onclick={() => copyText(srcEd.publicKey)} aria-label={t('copy')} title={t('copy')}><Copy size={15} aria-hidden="true" /></button></div>
              <span class="hint">{t('bk.src.pubkey_hint', { u: srcEd.user || 'root' })}</span>
              <pre class="hk">echo '{srcEd.publicKey}' &gt;&gt; ~/.ssh/authorized_keys</pre>
            {:else}
              <button type="button" class="btn sm" onclick={newKey}><KeyRound size={14} aria-hidden="true" />{t('bk.src.gen')}</button>
            {/if}
          </div>
        {:else if srcEd.auth === 'key'}
          <label class="field">
            <span>{t('bk.private_key')}</span>
            <textarea rows="3" bind:value={srcEd.key} spellcheck="false" placeholder="-----BEGIN OPENSSH PRIVATE KEY-----"></textarea>
            <span class="hint">{t('bk.key_hint')}</span>
          </label>
        {:else}
          <label class="field"><span>{t('db.password')}</span><input type="password" bind:value={srcEd.password} autocomplete="new-password" /></label>
        {/if}
        <details class="dbl" open={!!srcEd.db_user}>
          <summary>{t('bk.src.db')}</summary>
          <p class="muted small">{t('bk.src.db_hint')}</p>
          <div class="grid2">
            <label class="field"><span>{t('db.user')}</span><input bind:value={srcEd.db_user} spellcheck="false" autocapitalize="none" autocomplete="off" /></label>
            <label class="field"><span>{t('db.password')}</span><input type="password" bind:value={srcEd.db_password} autocomplete="new-password" /></label>
            <label class="field"><span>{t('db.host')}</span><input bind:value={srcEd.db_host} spellcheck="false" autocapitalize="none" placeholder="localhost" /></label>
            <label class="field"><span>{t('db.port')}</span><input type="number" min="1" max="65535" bind:value={srcEd.db_port} placeholder="3306" /></label>
          </div>
        </details>
        <p class="muted small">{t('bk.src.note')}</p>
        {#if srcEd.error}<p class="error" role="alert">{srcEd.error}</p>{/if}
      </form>
    {/if}
  {/if}
  {#snippet actions()}
    {#if srcEd?.hostKey}
      <button class="btn" onclick={() => (srcEd.hostKey = '')}>{t('cancel')}</button>
      <button class="btn primary" disabled={srcEd.busy} onclick={() => saveSource(null, srcEd.hostKey)}>{t('bk.trust')}</button>
    {:else}
      <button class="btn" onclick={() => (srcEd = null)}>{t('cancel')}</button>
      <button class="btn primary" form="src-form" disabled={srcEd?.busy}>
        {#if srcEd?.busy}<LoaderCircle size={15} class="spin" aria-hidden="true" />{/if}{t('bk.check_save')}
      </button>
    {/if}
  {/snippet}
</Dialog>

<style>
  .hint.warn {
    color: var(--warn-text);
  }
  .hint.crit {
    color: var(--crit-text);
  }
  .clouds {
    align-items: center;
    flex-wrap: wrap;
  }
  .clouds .logos {
    display: inline-flex;
    gap: 0.5rem;
  }
  .clouds .ctext {
    flex: 1 1 16rem;
  }
  .hbtns {
    display: flex;
    flex-wrap: wrap;
    gap: 0.4rem;
  }
  .clients {
    display: grid;
    gap: 1rem;
  }
  .local input {
    max-width: 8rem;
  }
  .dbl summary {
    cursor: pointer;
    font-weight: 600;
  }
  .dbl .grid2 {
    margin-top: 0.5rem;
  }
  .jr {
    padding: 0.25rem 0 0.25rem 1.1rem;
  }
  .journal {
    margin: 0;
    max-height: 60vh;
    overflow: auto;
    white-space: pre-wrap;
    overflow-wrap: anywhere;
  }
  .chips.picked {
    margin-top: 0;
  }
  .chips {
    display: flex;
    flex-wrap: wrap;
    gap: 0.35rem;
    margin-top: -0.4rem;
  }
  .measure {
    display: flex;
    flex-wrap: wrap;
    gap: 0.6rem;
    align-items: center;
  }
  .busy {
    display: inline-flex;
    gap: 0.35rem;
    align-items: center;
    margin: 0;
  }
  pre.hk {
    white-space: pre-wrap;
    word-break: break-all;
    margin: 0.3rem 0 0;
  }
  .lock {
    display: inline-flex;
    margin-left: 0.35rem;
    color: var(--brand);
    vertical-align: -1px;
  }
  .pwrow {
    display: flex;
    gap: 0.3rem;
    align-items: center;
  }
  .pwrow input {
    flex: 1;
    min-width: 0;
  }
  .block {
    display: block;
  }
  .empty {
    display: flex;
    gap: 0.8rem;
    align-items: center;
    color: var(--ink-2);
  }
  tr.off td:not(.actions) {
    opacity: 0.55;
  }
  .stor {
    display: inline-flex;
    align-items: center;
    gap: 0.35rem;
    color: var(--ink-2);
  }
  .runs,
  .items,
  .stores {
    list-style: none;
    margin: 0;
    padding: 0;
  }
  .runs > li {
    border-top: 1px solid var(--line);
  }
  .runs > li:first-child {
    border-top: 0;
  }
  .run {
    display: grid;
    grid-template-columns: minmax(0, 1fr) auto auto 7rem auto;
    align-items: center;
    gap: 0.8rem;
    padding: 0.5rem 1rem;
  }
  .runhead {
    all: unset;
    cursor: pointer;
    display: inline-flex;
    align-items: center;
    gap: 0.5rem;
    flex-wrap: wrap;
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
  .rdate {
    font-weight: 600;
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
  .bst.failed {
    color: var(--crit-text);
  }
  .rerr {
    margin: 0;
    padding: 0 1rem 0.5rem 2.6rem;
    color: var(--crit-text);
  }
  .items {
    padding: 0 1rem 0.6rem 2.6rem;
    display: grid;
    gap: 0.15rem;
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
    overflow-wrap: anywhere;
  }
  .eng {
    margin-left: 0.4rem;
    white-space: nowrap;
  }
  .lhint {
    max-width: 22rem;
    text-align: right;
  }
  .iact {
    display: flex;
    gap: 0.2rem;
  }
  .bad {
    color: var(--crit-text);
    grid-column: span 2;
  }
  .stores li {
    display: flex;
    align-items: center;
    gap: 0.8rem;
    padding: 0.75rem 1.1rem;
    border-top: 1px solid var(--line);
    color: var(--ink-2);
  }
  .stores li:first-child {
    border-top: 0;
  }
  .sinfo {
    flex: 1;
    min-width: 0;
    color: var(--ink);
    overflow-wrap: anywhere;
  }
  .form {
    display: grid;
    gap: 1rem;
  }
  .grid2 {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 1rem;
  }
  .sel {
    border: 0;
    margin: 0;
    padding: 0;
    display: grid;
    gap: 0.5rem;
  }
  .sel legend {
    font-weight: 500;
    font-size: 0.875rem;
    margin-bottom: 0.4rem;
  }
  .vfy {
    display: flex;
    align-items: center;
    gap: 0.3rem;
  }
  .hint.warn {
    color: var(--warn-text);
  }
  .nom {
    margin: 0;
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
    padding: 0.35rem 0.8rem;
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
    outline: 2px solid var(--brand);
    outline-offset: 2px;
  }
  .seg input {
    position: absolute;
    opacity: 0;
    pointer-events: none;
  }
  .picks {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(12rem, 1fr));
    gap: 0.3rem 1rem;
    max-height: 12rem;
    overflow: auto;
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
  :global(.spin) {
    animation: spin 1s linear infinite;
  }
  @keyframes spin {
    to {
      transform: rotate(360deg);
    }
  }
  @media (max-width: 720px) {
    .run {
      grid-template-columns: minmax(0, 1fr) auto auto;
      grid-template-areas: 'head status del' 'stor size del';
      row-gap: 0.2rem;
    }
    .runhead {
      grid-area: head;
    }
    .run > .stor {
      grid-area: stor;
    }
    .run > .num {
      grid-area: size;
    }
    .bst {
      grid-area: status;
    }
    .run > .btn {
      grid-area: del;
    }
    .items {
      padding-left: 1rem;
    }
    /* Name and size on one line, the buttons under them. */
    .items li {
      grid-template-columns: minmax(0, 1fr) auto;
      row-gap: 0.3rem;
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
    .stores li {
      flex-wrap: wrap;
    }
    .lhint {
      flex-basis: 100%;
      max-width: none;
      text-align: left;
      padding-left: 2rem;
    }
  }
</style>
