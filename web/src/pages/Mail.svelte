<script>
  import { relays, relayOf } from '../lib/relays.js';
  import { onDestroy } from 'svelte';
  import { Plus, Mail, LoaderCircle, ExternalLink, RefreshCw, Trash2, Send, CircleAlert, CircleCheck } from '@lucide/svelte';
  import Dialog from '../components/Dialog.svelte';
  import { confirmAction } from '../components/Confirm.svelte';
  import MailDomain from './MailDomain.svelte';
  import SendingCard from '../components/SendingCard.svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { route, link, navigate } from '../lib/router.svelte.js';
  import { session } from '../lib/session.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import { toAsciiHost } from '../lib/idn.js';
  import { bytes, dateTime } from '../lib/format.js';
  import { issueText } from '../lib/health.svelte.js';

  const domainId = $derived(Number((route.path.match(/^\/mail\/(\d+)/) || [])[1]) || null);
  const isAdmin = $derived(session.user?.role === 'admin');

  let data = $state(null);
  let error = $state(null);
  let tasks = $state([]);
  let failed = $state(null);

  async function load() {
    try {
      data = await api.get('/mail');
      const active = await api.get('/tasks?active=1&limit=20');
      tasks = active.filter((x) => x.kind.startsWith('mail.'));
      if (isAdmin) {
        const recent = await api.get('/tasks?limit=10');
        failed = recent.find((x) => x.kind.startsWith('mail.') && x.status === 'failed' && x.finished_at > Date.now() / 1000 - 3600) || null;
      }
      error = null;
    } catch (e) {
      error = e;
    }
  }
  $effect(() => {
    if (!domainId) load();
  });
  const timer = setInterval(() => {
    if (!document.hidden && !domainId && tasks.length) load();
  }, 3000);
  onDestroy(() => clearInterval(timer));

  const installing = $derived(tasks.some((x) => x.kind === 'mail.install'));
  const webmailBusy = $derived(tasks.some((x) => x.kind === 'mail.webmail'));
  const applying = $derived(tasks.some((x) => x.kind === 'mail.apply'));

  // ---- install ----
  let host = $state('');
  let withWebmail = $state(true);
  $effect(() => {
    if (data && !host) host = data.status?.hostname ? (data.status.hostname.startsWith('mail.') ? data.status.hostname : 'mail.' + data.status.hostname.split('.').slice(-2).join('.')) : '';
  });
  async function install(e) {
    e.preventDefault();
    if (data.other_mta && !(await confirmAction(t('mail.other_mta', { n: data.other_mta }), t('mail.install'), true))) return;
    try {
      await api.post('/mail/install', { hostname: toAsciiHost(host.trim()), webmail: withWebmail });
      toast(t('mail.installing'));
      load();
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }
  async function installWebmail() {
    try {
      await api.post('/mail/webmail');
      toast(t('mail.webmail_installing'));
      load();
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }

  // ---- new domain ----
  let open = $state(false);
  let name = $state('');
  let formError = $state('');
  let busy = $state(false);
  async function create(e) {
    e.preventDefault();
    busy = true;
    formError = '';
    try {
      const res = await api.post('/mail/domains', { name: toAsciiHost(name.trim()) });
      open = false;
      navigate('/mail/' + res.id);
    } catch (err) {
      formError = errorText(err);
    } finally {
      busy = false;
    }
  }

  // ---- settings ----
  const relay = $derived(set ? relays.find((r) => r.id === set.service) : null);
  function pickService() {
    const r = relays.find((x) => x.id === set.service);
    if (!r) return;
    set.rhost = r.host;
    set.rport = r.port;
    if (r.user) set.ruser = r.user;
    else if (set.ruser === 'apikey') set.ruser = '';
  }
  let set = $state(null);
  let setError = $state('');
  function editSettings() {
    const s = data.settings;
    const r = s.relay || {};
    set = { hostname: s.hostname, cert_site_id: s.cert_site_id, max_size_mb: s.max_size_mb, relayOn: !!s.relay, rhost: r.host || '', rport: r.port || 2525, ruser: r.user || '', rpass: r.password || '', service: relayOf(r.host) };
    if (!s.relay) pickService();
    setError = '';
  }
  // Straight to the sending service, the part people look for.
  function editRelay() {
    editSettings();
    if (!set.relayOn) {
      set.relayOn = true;
      pickService();
    }
    setTimeout(() => document.getElementById('relay-service')?.focus(), 50);
  }
  async function saveSettings(e) {
    e.preventDefault();
    setError = '';
    try {
      const relay = set.relayOn && set.rhost.trim() ? { host: set.rhost.trim(), port: Number(set.rport) || 587, user: set.ruser.trim(), password: set.ruser.trim() ? set.rpass : '' } : null;
      await api.put('/mail/settings', { hostname: toAsciiHost(set.hostname.trim()), cert_site_id: Number(set.cert_site_id), max_size_mb: Number(set.max_size_mb), relay });
      toast(t('saved'));
      set = null;
      load();
    } catch (err) {
      setError = errorText(err);
    }
  }
  const certName = $derived(data?.certificates?.find((c) => c.site_id === data.settings?.cert_site_id)?.domain);

  // ---- delivery ----
  const watchStale = $derived(data?.watch?.at > 0 && Date.now() / 1000 - data.watch.at > 600);
  const watchBad = $derived(watchStale || data?.watch?.last?.ok === false);
  function watchLine(w) {
    if (!w.at) return t('mail.watch_soon');
    const checked = t(watchStale ? 'mail.watch_stale' : 'mail.watch_ok', { d: dateTime(w.at) });
    if (!w.relay) return checked;
    const l = w.last;
    return checked + ' ' + (l ? t(l.ok ? 'mail.watch_took' : 'mail.watch_refused', { h: w.relay, d: dateTime(l.at), r: l.reason }) : t('mail.watch_none', { h: w.relay }));
  }

  // ---- queue ----
  let queue = $state(null);
  async function loadQueue() {
    try {
      queue = await api.get('/mail/queue');
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }
  async function queueAction(action, id = '') {
    if (action !== 'flush' && !(await confirmAction(action === 'delete_all' ? t('mail.queue_delete_all_confirm') : t('mail.queue_delete_confirm'), t('delete'), true))) return;
    try {
      await api.post('/mail/queue', { action, id });
      toast(action === 'flush' ? t('mail.queue_flushed') : t('deleted'));
      setTimeout(loadQueue, action === 'flush' ? 2000 : 0);
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }
</script>

{#if domainId}
  {#key domainId}
    <MailDomain id={domainId} />
  {/key}
{:else}
  <div class="page">
    <div class="page-head">
      <p>{t('mail.intro')}</p>
      {#if data?.installed}
        <button class="btn primary" onclick={() => ((name = ''), (formError = ''), (open = true))}>
          <Plus size={17} aria-hidden="true" />{t('mail.add_domain')}
        </button>
      {/if}
    </div>
    {#if error}<div class="callout crit" role="alert">{errorText(error)}</div>{/if}
    {#if failed}
      <div class="callout crit" role="alert">
        <CircleAlert size={18} aria-hidden="true" />
        <div><strong>{t('task.kind.' + failed.kind)}</strong><pre>{failed.error}</pre></div>
      </div>
    {/if}

    {#if data && !data.installed}
      {#if isAdmin}<SendingCard {data} onsaved={load} />{/if}
      <section class="panel panel-body enable">
        <Mail size={28} aria-hidden="true" />
        <div class="stack">
          <h2>{t('mail.off_title')}</h2>
          <p class="muted">{t('mail.off_text')}</p>
          {#if isAdmin}<p class="muted">{t('mail.off_when')}</p>{/if}
          {#if data.other_mta}<div class="callout warn">{t('mail.other_mta', { n: data.other_mta })}</div>{/if}
          {#if installing}
            <span class="muted busy"><LoaderCircle size={16} class="spin" aria-hidden="true" />{t('mail.installing')}</span>
          {:else if isAdmin}
            <form class="form" onsubmit={install}>
              <label class="field">
                <span>{t('mail.hostname')}</span>
                <input bind:value={host} required placeholder="mail.example.com" autocapitalize="none" spellcheck="false" inputmode="url" />
                <span class="hint">{t('mail.hostname_hint')}</span>
              </label>
              <label class="check">
                <input type="checkbox" bind:checked={withWebmail} />
                <span>{t('mail.with_webmail')}<span class="muted small block">{t('mail.with_webmail_hint')}</span></span>
              </label>
              <div><button class="btn primary" disabled={!host.trim()}>{t('mail.install')}</button></div>
            </form>
          {:else}
            <p class="small muted">{t('mail.ask_admin')}</p>
          {/if}
        </div>
      </section>
    {:else if data}
      {#if isAdmin && data.status && Object.entries(data.status.units).some(([, v]) => v !== 'active')}
        <div class="callout crit" role="alert">
          {t('mail.down')}: {Object.entries(data.status.units).filter(([, v]) => v !== 'active').map(([k]) => k).join(', ')}
        </div>
      {/if}
      {#if data.watch}
        <p class="watch small" class:bad={watchBad}>
          {#if watchBad}<CircleAlert size={15} aria-hidden="true" />{:else}<CircleCheck size={15} aria-hidden="true" />{/if}
          <span class="trouble">{watchLine(data.watch)}</span>
        </p>
      {/if}
      {#each data.issues || [] as i (i.code + i.target)}
        <div class="callout {i.level === 'critical' ? 'crit' : 'warn'}" role="alert">
          <CircleAlert size={18} aria-hidden="true" />
          <span class="trouble">{issueText(i)}</span>
        </div>
      {/each}
      {#if applying}
        <div class="callout" role="status"><LoaderCircle size={18} class="spin" aria-hidden="true" /><span>{t('mail.applying')}</span></div>
      {/if}

      {#if data.domains.length === 0}
        <div class="panel panel-body muted">{t('mail.empty')}</div>
      {:else}
        <div class="panel">
          <table class="table">
            <thead>
              <tr>
                <th>{t('mail.col.domain')}</th>
                <th>{t('mail.col.boxes')}</th>
                <th>{t('mail.col.aliases')}</th>
              </tr>
            </thead>
            <tbody>
              {#each data.domains as d (d.id)}
                <tr>
                  <td><a class="name" href="/mail/{d.id}" use:link>{d.name}</a></td>
                  <td data-label={t('mail.col.boxes')} class="num">{d.boxes}</td>
                  <td data-label={t('mail.col.aliases')} class="num">{d.aliases}</td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      {/if}

      <section class="panel">
        <div class="panel-head"><h2>{t('mail.access')}</h2></div>
        <dl class="kv">
          <div><dt>{t('mail.server')}</dt><dd><code>{data.hostname}</code></dd></div>
          <div><dt>IMAP</dt><dd>{t('mail.port_ssl', { p: 993 })} · {t('mail.port_starttls', { p: 143 })}</dd></div>
          <div><dt>POP3</dt><dd>{t('mail.port_ssl', { p: 995 })} · {t('mail.port_starttls', { p: 110 })}</dd></div>
          <div><dt>SMTP</dt><dd>{t('mail.port_ssl', { p: 465 })} · {t('mail.port_starttls', { p: 587 })}</dd></div>
          <div><dt>{t('mail.login')}</dt><dd>{t('mail.login_hint')}</dd></div>
          <div>
            <dt>{t('mail.webmail')}</dt>
            <dd>
              {#if data.webmail}
                <a href={`${location.protocol}//${location.hostname}:${data.apps_port}/webmail/`} target="_blank" rel="noopener">{location.hostname}:{data.apps_port}/webmail/ <ExternalLink size={13} aria-hidden="true" /></a>
              {:else if webmailBusy}
                <span class="muted busy"><LoaderCircle size={14} class="spin" aria-hidden="true" />{t('mail.webmail_installing')}</span>
              {:else if isAdmin}
                <button class="btn sm" onclick={installWebmail}>{t('mail.webmail_install')}</button>
              {:else}—{/if}
            </dd>
          </div>
        </dl>
      </section>

      {#if isAdmin && data.settings}
        <section class="panel">
          <div class="panel-head">
            <h2>{t('mail.settings')}</h2>
            {#if !set}<button class="btn sm" onclick={editSettings}>{t('edit')}</button>{/if}
          </div>
          {#if set}
            <form class="panel-body form" onsubmit={saveSettings}>
              <label class="field">
                <span>{t('mail.hostname')}</span>
                <input bind:value={set.hostname} required autocapitalize="none" spellcheck="false" />
                <span class="hint">{t('mail.hostname_hint')}</span>
              </label>
              <label class="field">
                <span>{t('mail.cert')}</span>
                <select bind:value={set.cert_site_id}>
                  <option value={0}>{t('mail.cert_self')}</option>
                  {#each data.certificates as c}
                    <option value={c.site_id} disabled={!c.covers && !c.addable}>{c.domain} ({c.names.join(', ')}){c.covers ? '' : ' — ' + (c.addable ? t('mail.cert_add_host', { h: set.hostname }) : t('mail.cert_no_cover'))}</option>
                  {/each}
                </select>
                <span class="hint">{t('mail.cert_hint')}</span>
              </label>
              <label class="field narrow">
                <span>{t('mail.max_size')}</span>
                <input type="number" min="1" max="200" bind:value={set.max_size_mb} />
              </label>
              <label class="check">
                <input type="checkbox" bind:checked={set.relayOn} />
                <span>{t('mail.relay_on')}<span class="muted small block">{t('mail.relay_hint')}</span></span>
              </label>
              {#if set.relayOn}
                <label class="field">
                  <span>{t('mail.relay_service')}</span>
                  <select id="relay-service" bind:value={set.service} onchange={pickService}>
                    {#each relays as r}<option value={r.id}>{r.name}</option>{/each}
                    <option value="other">{t('mail.relay_other')}</option>
                  </select>
                </label>
                <div class="steps">
                  <p>{t('mail.relay.' + (relay?.id || 'other'))}</p>
                  <p class="muted small">{t('mail.relay_common')}</p>
                  {#if relay}<a href={relay.url} target="_blank" rel="noopener noreferrer">{t('mail.relay_docs', { n: relay.name })} <ExternalLink size={13} aria-hidden="true" /></a>{/if}
                </div>
                <div class="grid2">
                  <label class="field"><span>{t('mail.relay_host')}</span><input bind:value={set.rhost} required spellcheck="false" autocapitalize="none" placeholder="smtp.example.com" /></label>
                  <label class="field"><span>{t('db.port')}</span><input type="number" min="1" max="65535" bind:value={set.rport} /></label>
                  <label class="field"><span>{t('db.user')}</span><input bind:value={set.ruser} spellcheck="false" autocapitalize="none" autocomplete="off" /></label>
                  <label class="field"><span>{t('db.password')}</span><input type="password" bind:value={set.rpass} autocomplete="new-password" /></label>
                </div>
              {/if}
              {#if setError}<p class="error" role="alert">{setError}</p>{/if}
              <div class="row">
                <button class="btn primary">{t('save')}</button>
                <button type="button" class="btn" onclick={() => (set = null)}>{t('cancel')}</button>
              </div>
            </form>
          {:else}
            <dl class="kv">
              <div><dt>{t('mail.hostname')}</dt><dd>{data.settings.hostname}</dd></div>
              <div><dt>{t('mail.cert')}</dt><dd>{certName || t('mail.cert_self')}</dd></div>
              <div><dt>{t('mail.max_size')}</dt><dd>{data.settings.max_size_mb} MB</dd></div>
              <div>
                <dt>{t('mail.outgoing')}</dt>
                <dd>
                  {#if data.settings.relay}
                    {@const svc = relays.find((r) => r.id === relayOf(data.settings.relay.host))}
                    {t('mail.via_relay', { h: (svc ? svc.name + ' · ' : '') + data.settings.relay.host + ':' + data.settings.relay.port })}
                  {:else}{t('mail.direct')}{/if}
                  {#if data.port25 === false && !data.settings.relay}<span class="warn small block">{t('mail.port25_blocked')}</span>{/if}
                  <button class="btn sm relay-btn" onclick={editRelay}><Send size={14} aria-hidden="true" />{data.settings.relay ? t('mail.relay_change') : t('mail.relay_setup')}</button>
                </dd>
              </div>
              <div>
                <dt>{t('mail.ptr')}</dt>
                <dd>
                  {data.ip4}: {data.ptr || '—'}
                  {#if data.ptr !== data.settings.hostname}<span class="warn small block">{t('mail.ptr_hint', { h: data.settings.hostname })}</span>{/if}
                </dd>
              </div>
            </dl>
          {/if}
        </section>

        <section class="panel">
          <div class="panel-head">
            <h2>{t('mail.queue')}</h2>
            <div class="row">
              <button class="btn sm" onclick={loadQueue}><RefreshCw size={14} aria-hidden="true" />{queue ? t('mail.queue_refresh') : t('mail.queue_show')}</button>
              {#if queue?.length}
                <button class="btn sm" onclick={() => queueAction('flush')}><Send size={14} aria-hidden="true" />{t('mail.queue_flush')}</button>
                <button class="btn sm danger" onclick={() => queueAction('delete_all')}><Trash2 size={14} aria-hidden="true" />{t('mail.queue_delete_all')}</button>
              {/if}
            </div>
          </div>
          {#if queue}
            {#if queue.length === 0}
              <p class="panel-body muted">{t('mail.queue_empty')}</p>
            {:else}
              <table class="table">
                <thead>
                  <tr><th>{t('mail.q.from')}</th><th>{t('mail.q.to')}</th><th>{t('mail.q.reason')}</th><th><span class="sr-only">{t('delete')}</span></th></tr>
                </thead>
                <tbody>
                  {#each queue as q (q.id)}
                    <tr>
                      <td><span class="addr">{q.sender || '<>'}</span><span class="muted small block">{dateTime(q.arrival)} · {bytes(q.size)} · {q.queue}</span></td>
                      <td data-label={t('mail.q.to')} class="addr">{q.recipients.join(', ')}</td>
                      <td data-label={t('mail.q.reason')} class="small">{q.reason || '—'}</td>
                      <td class="act"><button class="btn ghost sm icon" onclick={() => queueAction('delete', q.id)} aria-label={t('delete')}><Trash2 size={15} aria-hidden="true" /></button></td>
                    </tr>
                  {/each}
                </tbody>
              </table>
            {/if}
          {/if}
        </section>
      {/if}
    {:else if !error}
      <p class="muted">{t('loading')}</p>
    {/if}
  </div>
{/if}

<Dialog bind:open title={t('mail.add_domain')}>
  <form id="mail-domain-create" class="form" onsubmit={create}>
    <label class="field">
      <span>{t('site.domain')}</span>
      <input bind:value={name} required placeholder="example.com" autocapitalize="none" spellcheck="false" inputmode="url" />
      <span class="hint">{t('mail.domain_hint')}</span>
    </label>
    {#if formError}<p class="error" role="alert">{formError}</p>{/if}
  </form>
  {#snippet actions()}
    <button class="btn" onclick={() => (open = false)}>{t('cancel')}</button>
    <button class="btn primary" form="mail-domain-create" disabled={busy || !name.trim()}>{t('mail.add_domain')}</button>
  {/snippet}
</Dialog>

<style>
  .watch {
    display: flex;
    gap: 0.4rem;
    margin: 0;
    color: var(--ink-2);
  }
  .watch :global(svg) {
    flex: none;
    margin-top: 0.15em;
    color: var(--good);
  }
  .watch.bad :global(svg) {
    color: var(--crit);
  }
  .callout > :global(svg) {
    flex: none;
  }
  .trouble {
    min-width: 0;
    overflow-wrap: anywhere;
  }
  .steps {
    display: grid;
    gap: 0.4rem;
    padding: 0.8rem 1rem;
    border-radius: 8px;
    background: var(--surface-2);
    border: 1px solid var(--line);
    line-height: 1.5;
  }
  .steps p {
    margin: 0;
    white-space: pre-line;
  }
  .steps a {
    display: inline-flex;
    gap: 0.3rem;
    align-items: center;
    width: fit-content;
  }
  .enable {
    display: flex;
    gap: 1rem;
    align-items: flex-start;
    color: var(--brand);
  }
  .enable .stack {
    color: var(--ink);
    flex: 1;
  }
  .stack {
    display: grid;
    gap: 0.5rem;
  }
  .busy {
    display: inline-flex;
    gap: 0.4rem;
    align-items: center;
  }
  :global(.spin) {
    animation: spin 1s linear infinite;
  }
  @keyframes spin {
    to {
      transform: rotate(360deg);
    }
  }
  .name {
    font-weight: 600;
    color: var(--ink);
    text-decoration: none;
    overflow-wrap: anywhere;
  }
  .name:hover {
    color: var(--brand);
    text-decoration: underline;
  }
  .form {
    display: grid;
    gap: 1rem;
    max-width: 36rem;
  }
  .narrow {
    max-width: 12rem;
  }
  .row {
    display: flex;
    gap: 0.5rem;
    flex-wrap: wrap;
  }
  .kv {
    margin: 0;
    padding: 0.4rem 0;
  }
  .kv div {
    display: grid;
    grid-template-columns: 14rem minmax(0, 1fr);
    gap: 0.75rem;
    padding: 0.4rem 1.1rem;
  }
  .kv dt {
    color: var(--ink-3);
    font-size: 0.875rem;
  }
  .kv dd {
    margin: 0;
    overflow-wrap: anywhere;
  }
  .kv a {
    display: inline-flex;
    gap: 0.25rem;
    align-items: center;
  }
  .check {
    display: flex;
    gap: 0.6rem;
    align-items: flex-start;
  }
  .check input {
    width: 18px;
    height: 18px;
    min-height: 18px;
    margin-top: 2px;
    accent-color: var(--brand);
  }
  .block {
    display: block;
  }
  .warn {
    color: var(--warn-text);
  }
  .addr {
    overflow-wrap: anywhere;
  }
  .act {
    text-align: right;
  }
  .error {
    color: var(--crit-text);
    font-size: 0.875rem;
  }
  pre {
    margin: 0.3rem 0 0;
    white-space: pre-wrap;
    overflow-wrap: anywhere;
    font-size: 0.8125rem;
  }
  @media (max-width: 720px) {
    .kv div {
      grid-template-columns: minmax(0, 1fr);
      gap: 0.1rem;
    }
  }
  .relay-btn {
    max-width: 100%;
    padding-block: 0.3rem;
    white-space: normal;
    text-align: start;
    margin-top: 0.5rem;
    display: flex;
    width: fit-content;
  }
</style>
