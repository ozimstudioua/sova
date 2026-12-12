<script>
  import { onDestroy } from 'svelte';
  import { KeyRound, Copy, Ban, Download, LoaderCircle, Globe, Database, Network, Mail, Check, X, ArrowRight, Trash2, UserRound, RefreshCw } from '@lucide/svelte';
  import { confirmAction } from '../components/Confirm.svelte';
  import Dialog from '../components/Dialog.svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import { dateTime } from '../lib/format.js';

  let list = $state(null);
  let error = $state(null);
  let current = $state(null); // the opened move
  let pick = $state({});
  let replaceIPs = $state(true);

  async function load() {
    try {
      list = await api.get('/migrate');
      error = null;
      if (current) await open(current.migration.id, false);
    } catch (e) {
      error = e;
    }
  }
  load();
  const running = $derived(current?.migration.status === 'running');

  // ---- bringing a move up to date (SSH moves)
  let rs = $state(null);
  const movedOf = (kind) => (current?.migration.items || []).filter((x) => x.kind === kind && x.status === 'done').map((x) => x.key);
  function openResync() {
    rs = { sites: true, db: true, mail: true, mail_mode: 'mirror' };
  }
  async function resync(e) {
    e.preventDefault();
    const body = { sites: rs.sites ? movedOf('site') : [], databases: rs.db ? movedOf('db') : [], mail: rs.mail ? movedOf('mail') : [], mail_mode: rs.mail_mode };
    try {
      await api.post(`/migrate/import/${current.migration.id}/resync`, body);
      rs = null;
      toast(t('mig.rs.started'));
      await open(current.migration.id, false);
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }
  const timer = setInterval(() => !document.hidden && running && load(), 3000);
  onDestroy(() => clearInterval(timer));

  // ---- this server as the old one ----
  let exportKey = $state('');
  let making = $state(false);
  async function makeKey() {
    making = true;
    try {
      const r = await api.post('/migrate/export');
      exportKey = r.key;
      load();
    } catch (e) {
      toast(errorText(e), 'error');
    } finally {
      making = false;
    }
  }
  async function copyKey() {
    try {
      await navigator.clipboard.writeText(exportKey);
      toast(t('mig.copied'));
    } catch {
      toast(t('mig.copy_failed'), 'error');
    }
  }
  async function revoke() {
    if (!(await confirmAction(t('mig.revoke_confirm'), t('mig.revoke'), true))) return;
    await api.del('/migrate/export');
    exportKey = '';
    load();
  }

  // ---- this server as the new one ----
  let key = $state('');
  let address = $state('');
  let connecting = $state(false);
  async function connect(e) {
    e.preventDefault();
    connecting = true;
    try {
      const r = await api.post('/migrate/import', { key: key.trim(), address: address.trim() });
      key = '';
      address = '';
      await open(r.id, true);
      load();
    } catch (err) {
      toast(errorText(err), 'error');
    } finally {
      connecting = false;
    }
  }
  // ---- from a server with another panel, over SSH ----
  let via = $state('key'); // key | ssh
  let ssh = $state({ host: '', port: 22, user: 'root', password: '', auth: 'password' });
  let sshPub = $state('');
  async function showKey() {
    try {
      sshPub = (await api.get('/migrate/import/ssh-key')).public_key;
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }
  async function connectSSH(e) {
    e.preventDefault();
    connecting = true;
    try {
      const r = await api.post('/migrate/import/ssh', {
        host: ssh.host.trim(), port: Number(ssh.port) || 22, user: ssh.user.trim() || 'root', password: ssh.auth === 'password' ? ssh.password : '',
      });
      ssh.password = '';
      toast(t('mig.ssh_host_key', { k: r.host_key }));
      await open(r.id, true);
      load();
    } catch (err) {
      toast(errorText(err), 'error');
    } finally {
      connecting = false;
    }
  }

  async function open(id, fresh) {
    const d = await api.get('/migrate/import/' + id);
    if (fresh || !current || current.migration.id !== id) {
      const p = {};
      for (const it of d.preview) p[it.kind + '|' + it.key] = !it.conflict;
      pick = p;
      accs = (d.accounts || []).map((a) => ({ login: a.login, email: a.email || '', send: a.send }));
      mailFrom = d.mail_from || '';
      replaceIPs = d.migration.replace_ips || d.migration.status === 'ready';
    }
    current = d;
  }
  let accs = $state([]);
  const accState = (login) => current?.accounts?.find((a) => a.login === login);
  // Moved, not yet mailed, with an address: ready to get their access.
  const waiting = $derived(accs.filter((a) => {
    const st = accState(a.login);
    return st?.result && st.result !== 'mailed' && a.email.trim();
  }));
  let sending = $state(false);
  let mailFrom = $state('');
  async function sendAccess(list) {
    if (!(await confirmAction(t('mig.acc_send_confirm', { n: list.length }), t('mig.acc_send_now')))) return;
    sending = true;
    try {
      const r = await api.post(`/migrate/import/${current.migration.id}/send-access`, { from: mailFrom.trim(), accounts: list.map((a) => ({ login: a.login, email: a.email.trim() })) });
      const bad = r.results.filter((x) => x.error);
      if (bad.length) toast(t('mig.acc_send_failed', { l: bad.map((x) => x.login).join(', ') }), 'error');
      else toast(t('mig.acc_sent', { n: r.results.length }));
      await open(current.migration.id, false);
    } catch (e) {
      toast(errorText(e), 'error');
    } finally {
      sending = false;
    }
  }
  const chosen = $derived(current ? current.preview.filter((it) => pick[it.kind + '|' + it.key] && !it.conflict) : []);
  async function start() {
    const sel = (k) => chosen.filter((it) => it.kind === k).map((it) => it.key);
    try {
      await api.post(`/migrate/import/${current.migration.id}/start`, { sites: sel('site'), databases: sel('db'), zones: sel('zone'), mail: sel('mail'), replace_ips: replaceIPs, accounts: accs });
      toast(t('mig.started'));
      await open(current.migration.id, false);
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }
  async function forget(m) {
    if (!(await confirmAction(t('mig.forget_confirm'), t('delete'), true))) return;
    await api.del('/migrate/import/' + m.id);
    if (current?.migration.id === m.id) current = null;
    load();
  }
  function setAll(kind, v) {
    const p = { ...pick };
    for (const it of current.preview) if (it.kind === kind && !it.conflict) p[it.kind + '|' + it.key] = v;
    pick = p;
  }

  const icon = { site: Globe, db: Database, zone: Network, mail: Mail };
  function noteText(n) {
    const [k, v] = n.split(/:(.*)/s);
    const key = 'mig.note.' + k;
    const s = t(key, { v: v ?? '' });
    return s === key ? n : s;
  }
  function itemState(it) {
    return current.migration.items.find((x) => x.kind === it.kind && x.key === it.key);
  }
  function label(it) {
    if (it.kind === 'db') {
      const [e, n] = it.key.split(':');
      return { name: n, sub: e === 'mysql' ? 'MariaDB' : 'PostgreSQL' };
    }
    return { name: it.key, sub: it.kind === 'site' ? it.owner : it.kind === 'mail' ? t('mig.boxes', { n: it.detail }) : '' };
  }
</script>

<div class="page">
  {#if error}<div class="callout crit" role="alert">{errorText(error)}</div>{/if}
  <p class="intro">{t('mig.intro')}</p>

  <div class="sides">
    <section class="panel side">
      <h2><span class="badge">1</span>{t('mig.old_title')}</h2>
      <p class="muted">{t('mig.old_text')}</p>
      {#if exportKey}
        <label class="field">
          <span>{t('mig.key')}</span>
          <textarea class="key" rows="4" readonly value={exportKey} onfocus={(e) => e.target.select()}></textarea>
        </label>
        <div class="row">
          <button class="btn primary" onclick={copyKey}><Copy size={16} aria-hidden="true" />{t('mig.copy')}</button>
          <button class="btn ghost" onclick={revoke}><Ban size={16} aria-hidden="true" />{t('mig.revoke')}</button>
        </div>
        <p class="muted small">{t('mig.key_hint')}</p>
      {:else if list?.export.active}
        <p class="ok-line"><KeyRound size={16} aria-hidden="true" />{t('mig.key_active', { d: dateTime(list.export.expires_at) })}</p>
        {#if list.export.used_at}<p class="muted small">{t('mig.key_used', { d: dateTime(list.export.used_at) })}</p>{/if}
        <div class="row">
          <button class="btn" onclick={makeKey} disabled={making}>{t('mig.key_new')}</button>
          <button class="btn ghost" onclick={revoke}><Ban size={16} aria-hidden="true" />{t('mig.revoke')}</button>
        </div>
      {:else}
        <button class="btn primary" onclick={makeKey} disabled={making}>
          {#if making}<LoaderCircle size={16} class="spin" aria-hidden="true" />{:else}<KeyRound size={16} aria-hidden="true" />{/if}{t('mig.key_make')}
        </button>
      {/if}
    </section>

    <section class="panel side">
      <h2><span class="badge">2</span>{t('mig.new_title')}</h2>
      <p class="muted">{t('mig.new_text')}</p>
      <div class="seg" role="group" aria-label={t('mig.from_what')}>
        <button type="button" class="btn sm" class:primary={via === 'key'} aria-pressed={via === 'key'} onclick={() => (via = 'key')}>{t('mig.via_key')}</button>
        <button type="button" class="btn sm" class:primary={via === 'ssh'} aria-pressed={via === 'ssh'} onclick={() => (via = 'ssh')}>{t('mig.via_ssh')}</button>
      </div>
      {#if via === 'ssh'}
      <form class="form" onsubmit={connectSSH}>
        <p class="muted small">{t('mig.ssh_text')}</p>
        <div class="row3">
          <label class="field grow">
            <span>{t('mig.ssh_host')}</span>
            <input bind:value={ssh.host} required spellcheck="false" autocapitalize="none" placeholder="203.0.113.7" />
          </label>
          <label class="field port">
            <span>{t('mig.ssh_port')}</span>
            <input type="number" min="1" max="65535" bind:value={ssh.port} />
          </label>
          <label class="field port">
            <span>{t('mig.ssh_user')}</span>
            <input bind:value={ssh.user} spellcheck="false" autocapitalize="none" />
          </label>
        </div>
        <div class="seg" role="radiogroup" aria-label={t('mig.ssh_auth')}>
          <label class="check"><input type="radio" bind:group={ssh.auth} value="password" /> <span>{t('mig.ssh_by_password')}</span></label>
          <label class="check"><input type="radio" bind:group={ssh.auth} value="key" onchange={showKey} /> <span>{t('mig.ssh_by_key')}</span></label>
        </div>
        {#if ssh.auth === 'password'}
          <label class="field">
            <span>{t('mig.ssh_password')}</span>
            <input type="password" bind:value={ssh.password} required autocomplete="off" />
            <span class="hint">{t('mig.ssh_password_hint')}</span>
          </label>
        {:else}
          <label class="field">
            <span>{t('mig.ssh_key')}</span>
            <textarea class="key" rows="3" readonly value={sshPub} onfocus={(e) => e.target.select()}></textarea>
            <span class="hint">{t('mig.ssh_key_hint')}</span>
          </label>
        {/if}
        <p class="muted small">{t('mig.ssh_users_note')}</p>
        <button class="btn primary" disabled={connecting || !ssh.host.trim()}>
          {#if connecting}<LoaderCircle size={16} class="spin" aria-hidden="true" />{:else}<Download size={16} aria-hidden="true" />{/if}{t('mig.connect')}
        </button>
      </form>
      {:else}
      <form class="form" onsubmit={connect}>
        <label class="field">
          <span>{t('mig.key')}</span>
          <textarea class="key" rows="3" bind:value={key} required spellcheck="false" placeholder="sova1.…"></textarea>
        </label>
        <label class="field">
          <span>{t('mig.address')}</span>
          <input bind:value={address} spellcheck="false" autocapitalize="none" placeholder="203.0.113.7" />
          <span class="hint">{t('mig.address_hint')}</span>
        </label>
        <button class="btn primary" disabled={connecting || !key.trim()}>
          {#if connecting}<LoaderCircle size={16} class="spin" aria-hidden="true" />{:else}<Download size={16} aria-hidden="true" />{/if}{t('mig.connect')}
        </button>
      </form>
      {/if}
    </section>
  </div>

  {#if current}
    {@const m = current.migration}
    <section class="panel">
      <div class="panel-head">
        <h2>{t('mig.from', { h: current.source.hostname || m.source })}</h2>
        <span class="muted small">{m.source}</span>
      </div>
      <div class="panel-body summary">
        <p>
          {t('mig.summary', { s: current.preview.filter((x) => x.kind === 'site').length, d: current.preview.filter((x) => x.kind === 'db').length, z: current.preview.filter((x) => x.kind === 'zone').length, u: current.users, c: current.cron })}
        </p>
        {#if current.incomplete?.length}
          <div class="callout warn">
            <div>
              {t('mig.incomplete')}
              <ul>
                {#each current.incomplete as x}<li>{x}</li>{/each}
              </ul>
            </div>
          </div>
        {/if}
        {#if current.preview.some((x) => x.kind === 'zone')}
          <label class="check">
            <input type="checkbox" bind:checked={replaceIPs} disabled={running} />
            <span>{t('mig.replace_ips', { a: current.source.ip4 || current.source.ip6 || '?', b: current.target.ip4 || current.target.ip6 || '?' })}</span>
          </label>
        {/if}
      </div>
      {#if accs.length}
        <div class="group">
          <div class="ghead"><h3><UserRound size={17} aria-hidden="true" />{t('mig.accounts')}</h3></div>
          <p class="muted small acc-hint">{t('mig.accounts_hint')}</p>
          {#if current.accounts?.some((a) => a.result)}
            <label class="field acc-from">
              <span>{t('mig.acc_from')}</span>
              <input bind:value={mailFrom} placeholder="noreply@example.com" spellcheck="false" disabled={sending} />
              <span class="hint">{t('mig.acc_from_hint')}</span>
            </label>
          {/if}
          <ul class="accs">
            {#each accs as a (a.login)}
              {@const st = accState(a.login)}
              <li>
                <div class="who">
                  <strong>{a.login}</strong>
                  <span class="muted small sites" title={st?.sites.join(', ')}>{st?.sites.length ? st.sites.join(', ') : t('mig.acc_no_sites')}</span>
                </div>
                <div class="acc-act">
                  {#if st?.result === 'mailed'}
                    <span class="small good"><Check size={15} aria-hidden="true" />{t('mig.acc_mailed', { e: a.email })}</span>
                  {:else if st?.exists}
                    <span class="small muted">{t('mig.acc_exists')}</span>
                  {:else}
                    {#if st?.result?.startsWith('password:')}
                      <span class="small">{t('mig.acc_password')} <code class="pw">{st.result.slice(9)}</code></span>
                    {/if}
                    <span class="acc-in">
                      <input type="email" bind:value={a.email} placeholder={t('mig.acc_email')} aria-label="{t('mig.acc_email')}: {a.login}" disabled={running || sending} />
                      {#if st?.result}
                        <button class="btn" onclick={() => sendAccess([a])} disabled={sending || !a.email.trim()}>{t('mig.acc_send_now')}</button>
                      {:else}
                        <label class="check small"><input type="checkbox" bind:checked={a.send} disabled={running || !a.email} /> <span>{t('mig.acc_send')}</span></label>
                      {/if}
                    </span>
                  {/if}
                </div>
              </li>
            {/each}
          </ul>
          {#if waiting.length > 1}
            <div class="acc-all">
              <button class="btn" onclick={() => sendAccess(waiting)} disabled={sending}>{t('mig.acc_send_all', { n: waiting.length })}</button>
              <span class="muted small">{t('mig.acc_send_all_hint')}</span>
            </div>
          {/if}
        </div>
      {/if}
      {#each ['site', 'db', 'zone', 'mail'] as kind}
        {@const rows = current.preview.filter((x) => x.kind === kind)}
        {#if rows.length}
          {@const Icon = icon[kind]}
          <div class="group">
            <div class="ghead">
              <h3><Icon size={17} aria-hidden="true" />{t('mig.kind.' + kind)}</h3>
              {#if !running}
                <span class="small">
                  <button class="link" onclick={() => setAll(kind, true)}>{t('mig.all')}</button> ·
                  <button class="link" onclick={() => setAll(kind, false)}>{t('mig.none')}</button>
                </span>
              {/if}
            </div>
            <ul class="items">
              {#each rows as it}
                {@const st = itemState(it)}
                {@const l = label(it)}
                <li class:dim={!!it.conflict && it.conflict !== 'moved'}>
                  <label class="pick">
                    <input type="checkbox" checked={!!pick[it.kind + '|' + it.key] && !it.conflict} disabled={!!it.conflict || running} onchange={(e) => (pick = { ...pick, [it.kind + '|' + it.key]: e.target.checked })} />
                    <span class="iname">{l.name}{#if l.sub}<span class="muted small sub">{l.sub}</span>{/if}</span>
                  </label>
                  <span class="notes small">
                    {#if it.conflict === 'exists'}<span class="warn-t">{t('mig.exists')}</span>{/if}
                    {#each it.notes as n}<span class="muted">{noteText(n)}</span>{/each}
                    {#if st?.note}{#each st.note.split(' ') as n}<span class="muted">{noteText(n)}</span>{/each}{/if}
                    {#if st?.error}<span class="bad">{st.error}</span>{/if}
                    {#if st?.sync_error}<span class="bad">{t('mig.rs.failed', { e: st.sync_error })}</span>
                    {:else if st?.synced_at}<span class="muted">{t('mig.rs.at', { d: dateTime(st.synced_at) })}</span>{/if}
                  </span>
                  <span class="state small">
                    {#if st?.status === 'running'}<LoaderCircle size={15} class="spin" aria-hidden="true" />{t('mig.st.running')}
                    {:else if st?.status === 'done' || it.conflict === 'moved'}<span class="good"><Check size={15} aria-hidden="true" />{t('mig.st.done')}</span>
                    {:else if st?.status === 'failed'}<span class="bad"><X size={15} aria-hidden="true" />{t('mig.st.failed')}</span>
                    {:else if st?.status === 'pending'}<span class="muted">{t('mig.st.pending')}</span>{/if}
                  </span>
                </li>
              {/each}
            </ul>
          </div>
        {/if}
      {/each}
      <div class="panel-foot">
        {#if running}
          <span class="muted"><LoaderCircle size={16} class="spin" aria-hidden="true" /> {t('mig.running')}</span>
        {:else}
          <span class="muted small">{t('mig.start_hint')}</span>
          <span class="foot-btns">
            {#if m.source.startsWith('ssh://') && m.items.some((x) => x.status === 'done')}
              <button class="btn" onclick={openResync}><RefreshCw size={16} aria-hidden="true" />{t('mig.rs.button')}</button>
            {/if}
            <button class="btn primary" onclick={start} disabled={!chosen.length}><ArrowRight size={16} aria-hidden="true" />{t('mig.start', { n: chosen.length })}</button>
          </span>
        {/if}
      </div>
      {#if m.status === 'done' || m.status === 'partial'}
        <div class="callout {m.status === 'done' ? '' : 'warn'} after">{t('mig.after')}</div>
      {/if}
    </section>
  {/if}

  {#if list?.imports.length}
    <section class="panel">
      <div class="panel-head"><h2>{t('mig.history')}</h2></div>
      <ul class="hist">
        {#each list.imports as m (m.id)}
          <li>
            <button class="link" onclick={() => open(m.id, true)}>{m.source}</button>
            <span class="muted small">{dateTime(m.created_at)}</span>
            <span class="small">{t('mig.status.' + m.status)}</span>
            <button class="btn sm ghost icon" onclick={() => forget(m)} disabled={m.status === 'running'} aria-label="{t('delete')}: {m.source}" title={t('delete')}><Trash2 size={15} aria-hidden="true" /></button>
          </li>
        {/each}
      </ul>
    </section>
  {/if}
</div>


<Dialog open={!!rs} onclose={() => (rs = null)} title={t('mig.rs.title')}>
  {#if rs}
    <form id="mig-rs" class="form" onsubmit={resync}>
      <p class="muted small">{t('mig.rs.hint')}</p>
      <label class="check"><input type="checkbox" bind:checked={rs.sites} /> <span>{t('mig.rs.sites', { n: movedOf('site').length })}</span></label>
      <label class="check"><input type="checkbox" bind:checked={rs.db} /> <span>{t('mig.rs.db', { n: movedOf('db').length })}</span></label>
      <label class="check"><input type="checkbox" bind:checked={rs.mail} /> <span>{t('mig.rs.mail', { n: movedOf('mail').length })}</span></label>
      {#if rs.mail}
        <fieldset class="rs-mode">
          <label class="check"><input type="radio" bind:group={rs.mail_mode} value="mirror" /> <span>{t('mig.rs.mirror')}</span></label>
          <span class="muted small">{t('mig.rs.mirror_hint')}</span>
          <label class="check"><input type="radio" bind:group={rs.mail_mode} value="new" /> <span>{t('mig.rs.new')}</span></label>
          <span class="muted small">{t('mig.rs.new_hint')}</span>
        </fieldset>
      {/if}
    </form>
  {/if}
  {#snippet actions()}
    <button class="btn ghost" onclick={() => (rs = null)}>{t('cancel')}</button>
    <button class="btn primary" form="mig-rs" disabled={!rs || !(rs.sites || rs.db || rs.mail)}><RefreshCw size={16} aria-hidden="true" />{t('mig.rs.go')}</button>
  {/snippet}
</Dialog>

<style>
  .intro {
    max-width: 52rem;
    color: var(--ink-2);
    margin: 0 0 1rem;
  }
  .sides {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 1rem;
    margin-bottom: 1rem;
  }
  .side {
    padding: 1.1rem 1.2rem;
    display: grid;
    gap: 0.8rem;
    align-content: start;
  }
  .side h2 {
    margin: 0;
    font-size: 1.05rem;
    display: flex;
    align-items: center;
    gap: 0.55rem;
  }
  .side p {
    margin: 0;
  }
  .badge {
    display: inline-grid;
    place-items: center;
    width: 1.5rem;
    height: 1.5rem;
    border-radius: 50%;
    background: var(--brand);
    color: #fff;
    font-size: 0.8rem;
  }
  .acc-hint {
    margin: 0 0 0.5rem;
  }
  .accs {
    list-style: none;
    margin: 0;
    padding: 0;
  }
  .accs li {
    display: grid;
    grid-template-columns: minmax(0, 1fr) auto;
    gap: 0.5rem 1.25rem;
    align-items: center;
    padding: 0.6rem 0;
    border-top: 1px solid var(--line);
  }
  .who {
    display: flex;
    flex-direction: column;
    min-width: 0;
  }
  .who strong {
    font-weight: 600;
    word-break: normal;
  }
  .who .sites {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .acc-act {
    display: flex;
    flex-direction: column;
    align-items: flex-end;
    gap: 0.35rem;
    min-width: 0;
  }
  .acc-in {
    display: flex;
    gap: 0.5rem;
    align-items: center;
  }
  .acc-in input[type='email'] {
    width: 15rem;
    max-width: 100%;
  }
  .pw {
    user-select: all;
    white-space: nowrap;
  }
  .acc-from {
    max-width: 30rem;
    margin-bottom: 0.5rem;
  }
  .acc-all {
    display: flex;
    gap: 0.75rem;
    align-items: center;
    flex-wrap: wrap;
    padding-top: 0.75rem;
    border-top: 1px solid var(--line);
  }
  @media (max-width: 640px) {
    .accs li {
      grid-template-columns: minmax(0, 1fr);
    }
    .acc-act {
      align-items: stretch;
    }
    .acc-in input[type='email'] {
      flex: 1;
      width: auto;
    }
  }
  .seg {
    display: flex;
    gap: 0.5rem;
    flex-wrap: wrap;
    margin-bottom: 0.8rem;
  }
  .row3 {
    display: flex;
    gap: 0.6rem;
    flex-wrap: wrap;
  }
  .row3 .grow {
    flex: 1 1 12rem;
  }
  .row3 .port {
    flex: 0 1 7rem;
  }
  .key {
    font-family: ui-monospace, 'SF Mono', Menlo, Consolas, monospace;
    font-size: 0.75rem;
    word-break: break-all;
  }
  .row {
    display: flex;
    gap: 0.5rem;
    flex-wrap: wrap;
  }
  .ok-line {
    display: flex;
    gap: 0.4rem;
    align-items: center;
    color: var(--good-text);
    font-weight: 500;
  }
  .form {
    display: grid;
    gap: 0.9rem;
  }
  .form .btn {
    justify-self: start;
  }
  .summary p {
    margin: 0 0 0.6rem;
  }
  .group {
    border-top: 1px solid var(--line);
    padding: 0.7rem 1.1rem;
  }
  .ghead {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 1rem;
  }
  .ghead h3 {
    margin: 0;
    font-size: 0.95rem;
    display: flex;
    gap: 0.45rem;
    align-items: center;
  }
  .link {
    all: unset;
    cursor: pointer;
    color: var(--brand);
    font-weight: 500;
  }
  .link:focus-visible {
    outline: 2px solid var(--brand);
    outline-offset: 2px;
  }
  .items {
    list-style: none;
    margin: 0.4rem 0 0;
    padding: 0;
  }
  .items li {
    display: grid;
    grid-template-columns: minmax(12rem, 1.2fr) minmax(0, 2fr) 8rem;
    gap: 0.8rem;
    align-items: center;
    padding: 0.35rem 0;
    border-top: 1px dashed var(--line);
  }
  .items li:first-child {
    border-top: 0;
  }
  .items li.dim .iname {
    opacity: 0.55;
  }
  .pick {
    display: flex;
    gap: 0.6rem;
    align-items: center;
    cursor: pointer;
    min-width: 0;
  }
  .pick input,
  .check input {
    width: 18px;
    height: 18px;
    min-height: 18px;
    accent-color: var(--brand);
    flex: none;
  }
  .iname {
    overflow-wrap: anywhere;
  }
  .sub {
    margin-left: 0.4rem;
    white-space: nowrap;
  }
  .notes {
    display: flex;
    flex-wrap: wrap;
    gap: 0.2rem 0.7rem;
  }
  .state {
    display: inline-flex;
    align-items: center;
    gap: 0.3rem;
    justify-self: end;
  }
  .state span {
    display: inline-flex;
    align-items: center;
    gap: 0.25rem;
  }
  .good {
    color: var(--good-text);
  }
  .bad {
    color: var(--crit-text);
  }
  .warn-t {
    color: var(--warn-text);
    font-weight: 500;
  }
  .check {
    display: flex;
    gap: 0.6rem;
    align-items: center;
    cursor: pointer;
  }
  .foot-btns {
    display: flex;
    gap: 0.5rem;
    flex-wrap: wrap;
  }
  .rs-mode {
    border: 0;
    margin: 0 0 0 1.6rem;
    padding: 0;
    display: grid;
    gap: 0.25rem;
  }
  .panel-foot {
    border-top: 1px solid var(--line);
    padding: 0.8rem 1.1rem;
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 1rem;
    flex-wrap: wrap;
  }
  .panel-foot > span {
    display: inline-flex;
    align-items: center;
    gap: 0.4rem;
  }
  .after {
    margin: 0 1.1rem 1rem;
  }
  .hist {
    list-style: none;
    margin: 0;
    padding: 0;
  }
  .hist li {
    display: grid;
    grid-template-columns: minmax(0, 1fr) auto auto auto;
    gap: 0.9rem;
    align-items: center;
    padding: 0.5rem 1.1rem;
    border-top: 1px solid var(--line);
  }
  .hist li:first-child {
    border-top: 0;
  }
  .hist .link {
    overflow-wrap: anywhere;
  }
  :global(.spin) {
    animation: spin 1s linear infinite;
  }
  @keyframes spin {
    to {
      transform: rotate(360deg);
    }
  }
  @media (max-width: 820px) {
    .sides {
      grid-template-columns: minmax(0, 1fr);
    }
    .items li {
      grid-template-columns: minmax(0, 1fr) auto;
    }
    .notes {
      grid-column: 1 / -1;
      grid-row: 2;
      padding-left: 1.7rem;
    }
    .notes:empty {
      display: none;
    }
    .hist li {
      grid-template-columns: minmax(0, 1fr) auto;
    }
  }
</style>
