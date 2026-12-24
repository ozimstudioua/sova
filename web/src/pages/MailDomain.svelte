<script>
  import { ArrowLeft, Plus, Pencil, Trash2, Copy, RefreshCw, KeyRound, CircleCheck, CircleAlert, CircleHelp, ExternalLink, Forward, Reply } from '@lucide/svelte';
  import Dialog from '../components/Dialog.svelte';
  import { confirmAction } from '../components/Confirm.svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { link, navigate } from '../lib/router.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import { session } from '../lib/session.svelte.js';
  import { bytes, dateTime } from '../lib/format.js';

  let { id } = $props();

  let data = $state(null);
  let error = $state(null);
  async function load() {
    try {
      data = await api.get('/mail/domains/' + id);
      error = null;
    } catch (e) {
      error = e;
    }
  }
  load();
  const d = $derived(data?.domain);

  // ---- DNS ----
  let dns = $state(null);
  let checking = $state(false);
  async function checkDNS() {
    checking = true;
    try {
      dns = await api.get(`/mail/domains/${id}/dns`);
    } catch (e) {
      toast(errorText(e), 'error');
    } finally {
      checking = false;
    }
  }
  checkDNS();
  async function addToZone() {
    try {
      const res = await api.post(`/mail/domains/${id}/dns`);
      toast(res.added ? t('mail.dns_added', { n: res.added }) : t('mail.dns_nothing'));
      setTimeout(checkDNS, 4000);
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }
  // The records go to Cloudflare through the module: first what would change,
  // then only what is ticked. What replaces a record is not ticked by itself.
  const cloudflare = $derived(session.modules?.some((m) => m.name === 'cloudflare'));
  let cf = $state(null);
  let cfBusy = $state(false);
  const cfKeys = $derived((cf?.Items || []).filter((r) => r.on).map((r) => r.Key));
  async function askCloudflare(keys) {
    cfBusy = true;
    if (cf) cf.fail = '';
    try {
      const path = `/mail/domains/${id}/cloudflare/dns`;
      const res = keys ? await api.post(path, { keys }) : await api.get(path);
      for (const r of res.Items || []) r.on = r.State === 'missing';
      cf = res;
      if (keys && !res.Error) {
        toast(t('mail.dns_added', { n: res.Written }));
        cf = null;
        setTimeout(checkDNS, 4000);
      }
    } catch (e) {
      if (cf) cf.fail = errorText(e);
      else toast(errorText(e), 'error');
    } finally {
      cfBusy = false;
    }
  }
  async function copy(v) {
    try {
      await navigator.clipboard.writeText(v);
      toast(t('copied'));
    } catch {
      /* needs a secure context */
    }
  }

  // ---- mailboxes ----
  function genPassword() {
    const chars = 'abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789';
    const b = crypto.getRandomValues(new Uint8Array(16));
    return Array.from(b, (x) => chars[x % chars.length]).join('');
  }
  let box = $state(null);
  let created = $state(null); // address and password shown once
  function openBox(b) {
    box = b
      ? { ...b, forward: b.forward.join('\n'), password: '', auto: !!(b.auto_subject || b.auto_body), error: '' }
      : { id: 0, local: '', password: genPassword(), quota_mb: 0, enabled: true, forward: '', keep_copy: true, relay_forward: false, auto: false, auto_subject: '', auto_body: '', note: '', error: '' };
  }
  let resuming = $state(0);
  async function resume(b) {
    resuming = b.id;
    try {
      await api.post(`/mail/boxes/${b.id}/resume`);
      toast(t('mail.resumed'));
      load();
    } catch (e) {
      toast(errorText(e), 'error');
    } finally {
      resuming = 0;
    }
  }
  let saving = $state(false);
  async function saveBox(e) {
    e.preventDefault();
    saving = true;
    const body = {
      local: box.local.trim(),
      password: box.password,
      quota_mb: Number(box.quota_mb) || 0,
      enabled: box.enabled,
      forward: box.forward.split(/[\s,;]+/).filter(Boolean),
      keep_copy: box.keep_copy,
      relay_forward: box.relay_forward || false,
      auto_subject: box.auto ? box.auto_subject : '',
      auto_body: box.auto ? box.auto_body : '',
      note: box.note,
    };
    try {
      if (box.id) {
        await api.patch('/mail/boxes/' + box.id, body);
        toast(t('saved'));
        if (body.password) created = { address: box.address, password: body.password };
      } else {
        await api.post(`/mail/domains/${id}/boxes`, body);
        created = { address: body.local + '@' + d.name, password: body.password };
      }
      box = null;
      load();
    } catch (err) {
      box.error = errorText(err);
    } finally {
      saving = false;
    }
  }
  async function removeBox(b) {
    const purge = await confirmAction(t('mail.box_delete_confirm', { a: b.address }), t('delete'), true);
    if (!purge) return;
    try {
      await api.del(`/mail/boxes/${b.id}?purge=1`);
      toast(t('deleted'));
      load();
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }

  // ---- aliases ----
  let alias = $state(null);
  function openAlias(a) {
    alias = a ? { id: a.id, local: a.local, targets: a.targets.join('\n'), error: '' } : { id: 0, local: '', targets: '', error: '' };
  }
  async function saveAlias(e) {
    e.preventDefault();
    const body = { local: alias.local.trim(), targets: alias.targets.split(/[\s,;]+/).filter(Boolean) };
    try {
      if (alias.id) await api.put('/mail/aliases/' + alias.id, body);
      else await api.post(`/mail/domains/${id}/aliases`, body);
      alias = null;
      toast(t('saved'));
      load();
    } catch (err) {
      alias.error = errorText(err);
    }
  }
  async function removeAlias(a) {
    if (!(await confirmAction(t('mail.alias_delete_confirm', { a: a.address }), t('delete'), true))) return;
    try {
      await api.del('/mail/aliases/' + a.id);
      load();
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }

  // ---- catch-all ----
  let catchAll = $state(null);
  async function saveCatchAll(e) {
    e.preventDefault();
    try {
      await api.patch('/mail/domains/' + id, { catch_all: catchAll.trim() });
      catchAll = null;
      toast(t('saved'));
      load();
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }

  async function removeDomain() {
    if (!(await confirmAction(t('mail.domain_delete_confirm', { d: d.name }), t('delete'), true))) return;
    try {
      await api.del(`/mail/domains/${id}?purge=1`);
      toast(t('deleted'));
      navigate('/mail', true);
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }

  const statusIcon = { ok: CircleCheck, missing: CircleAlert, different: CircleAlert, unknown: CircleHelp };
  const recValue = (r) => (r.type === 'MX' ? `${r.priority} ${r.value}` : r.value);
</script>

<div class="page">
  <a href="/mail" use:link class="back"><ArrowLeft size={16} aria-hidden="true" />{t('nav.mail')}</a>

  {#if error && !data}
    <div class="callout crit" role="alert">{errorText(error)}</div>
  {:else if !data}
    <p class="muted">{t('loading')}</p>
  {:else}
    <header class="head">
      <h2 class="dname">{d.name}</h2>
      <div class="row">
        <button class="btn primary" onclick={() => openBox(null)}><Plus size={16} aria-hidden="true" />{t('mail.add_box')}</button>
        <button class="btn danger icon" onclick={removeDomain} aria-label={t('mail.delete_domain')} title={t('mail.delete_domain')}><Trash2 size={16} aria-hidden="true" /></button>
      </div>
    </header>

    {#each data.boxes.filter((b) => b.forward_paused) as b (b.id)}
      <div class="callout crit" role="alert">
        <CircleAlert size={18} aria-hidden="true" />
        <div class="paused">
          <strong>{t('mail.paused_title', { a: b.address, d: dateTime(b.forward_paused) })}</strong>
          <span>{b.forward_paused_why || t('mail.paused_loop')}</span>
          <span class="small">{t('mail.paused_text')}</span>
          <div><button class="btn sm" disabled={resuming === b.id} onclick={() => resume(b)}>{t('mail.resume')}</button></div>
        </div>
      </div>
    {/each}
    <section class="panel">
      <div class="panel-head"><h2>{t('mail.boxes')}</h2></div>
      {#if data.boxes.length === 0}
        <p class="panel-body muted">{t('mail.boxes_empty')}</p>
      {:else}
        <table class="table">
          <thead>
            <tr><th>{t('mail.col.address')}</th><th>{t('mail.col.used')}</th><th><span class="sr-only">{t('edit')}</span></th></tr>
          </thead>
          <tbody>
            {#each data.boxes as b (b.id)}
              <tr class:off={!b.enabled}>
                <td>
                  <span class="addr">{b.address}</span>
                  <span class="tags">
                    {#if !b.enabled}<span class="tag off">{t('mail.disabled')}</span>{/if}
                    {#if b.forward.length}<span class="tag" title={b.forward.join(', ')}><Forward size={12} aria-hidden="true" />{b.forward_paused ? t('mail.paused') : t('mail.forwarding')}</span>{/if}
                    {#if b.auto_subject || b.auto_body}<span class="tag"><Reply size={12} aria-hidden="true" />{t('mail.autoreply')}</span>{/if}
                  </span>
                  {#if b.note}<span class="muted small block">{b.note}</span>{/if}
                </td>
                <td data-label={t('mail.col.used')}>
                  {bytes(b.used_bytes)}{#if b.quota_mb} / {b.quota_mb} MB{/if}
                  {#if b.quota_mb}
                    <span class="bar" aria-hidden="true"><span style="width: {Math.min(100, (b.used_bytes / (b.quota_mb * 1048576)) * 100)}%"></span></span>
                  {/if}
                </td>
                <td class="act">
                  <button class="btn ghost sm icon" onclick={() => openBox(b)} aria-label="{t('edit')}: {b.address}"><Pencil size={15} aria-hidden="true" /></button>
                  <button class="btn ghost sm icon" onclick={() => removeBox(b)} aria-label="{t('delete')}: {b.address}"><Trash2 size={15} aria-hidden="true" /></button>
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      {/if}
    </section>

    <section class="panel">
      <div class="panel-head">
        <h2>{t('mail.aliases')}</h2>
        <button class="btn sm" onclick={() => openAlias(null)}><Plus size={14} aria-hidden="true" />{t('mail.add_alias')}</button>
      </div>
      <p class="panel-body muted small">{t('mail.aliases_hint')}</p>
      {#if data.aliases.length}
        <table class="table">
          <tbody>
            {#each data.aliases as a (a.id)}
              <tr>
                <td class="addr">{a.address}</td>
                <td class="addr muted">→ {a.targets.join(', ')}</td>
                <td class="act">
                  <button class="btn ghost sm icon" onclick={() => openAlias(a)} aria-label="{t('edit')}: {a.address}"><Pencil size={15} aria-hidden="true" /></button>
                  <button class="btn ghost sm icon" onclick={() => removeAlias(a)} aria-label="{t('delete')}: {a.address}"><Trash2 size={15} aria-hidden="true" /></button>
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      {/if}
      <div class="panel-body catch">
        {#if catchAll === null}
          <span><strong>{t('mail.catch_all')}:</strong> {d.catch_all || t('mail.catch_all_off')}</span>
          <button class="btn ghost sm" onclick={() => (catchAll = d.catch_all)}>{t('edit')}</button>
        {:else}
          <form class="row" onsubmit={saveCatchAll}>
            <input bind:value={catchAll} placeholder="info@{d.name}" aria-label={t('mail.catch_all')} spellcheck="false" autocapitalize="none" />
            <button class="btn sm primary">{t('save')}</button>
            <button type="button" class="btn sm" onclick={() => (catchAll = null)}>{t('cancel')}</button>
          </form>
          <span class="muted small block">{t('mail.catch_all_hint')}</span>
        {/if}
      </div>
    </section>

    <section class="panel">
      <div class="panel-head">
        <h2>{t('mail.dns')}</h2>
        <div class="row">
          {#if data.zone}<button class="btn sm primary" onclick={addToZone}>{t('mail.dns_add')}</button>{/if}
          {#if cloudflare}<button class="btn sm" class:primary={!data.zone} onclick={() => askCloudflare()} disabled={cfBusy}>{t('mail.cf_add')}</button>{/if}
          <button class="btn sm" onclick={checkDNS} disabled={checking}><RefreshCw size={14} class={checking ? 'spin' : ''} aria-hidden="true" />{t('mail.dns_check')}</button>
        </div>
      </div>
      <p class="panel-body muted small">{data.zone ? t('mail.dns_zone_hint', { z: data.zone }) : t('mail.dns_hint')}{#if data.zone && cloudflare}{' '}{t('mail.cf_zone_hint')}{/if}</p>
      {#if !data.zone}
        <details class="guide panel-body">
          <summary>{t('mail.guide.title')}</summary>
          <ol>
            <li>{t('mail.guide.where')}</li>
            <li>{t('mail.guide.name', { d: data.domain.name })}</li>
            <li>{t('mail.guide.txt')}</li>
            <li>{t('mail.guide.spf_one')}</li>
            <li>{t('mail.guide.proxy')}</li>
            <li>{t('mail.guide.wait')}</li>
            <li>{t('mail.guide.ptr', { h: data.hostname })}</li>
            {#if data.relay}<li>{t('mail.guide.relay')}</li>{/if}
          </ol>
        </details>
      {/if}
      {#if dns}
        <table class="table dns">
          <thead><tr><th>{t('dns.col.name')}</th><th>{t('dns.col.type')}</th><th>{t('dns.col.value')}</th><th>{t('mail.dns_state')}</th></tr></thead>
          <tbody>
            {#each dns as r}
              {@const Icon = statusIcon[r.status]}
              <tr>
                <td class="addr">{r.host}</td>
                <td data-label={t('dns.col.type')}>{r.type}</td>
                <td data-label={t('dns.col.value')} class="val">
                  <code>{recValue(r)}</code>
                  <button class="btn ghost sm icon" onclick={() => copy(r.value)} aria-label={t('copy')}><Copy size={13} aria-hidden="true" /></button>
                  {#if r.status === 'different' && r.found}<span class="muted small block">{t('mail.dns_found')}: {r.found}</span>{/if}
                </td>
                <td data-label={t('mail.dns_state')}><span class="st {r.status}"><Icon size={15} aria-hidden="true" />{t('mail.dns_status.' + r.status)}</span></td>
              </tr>
            {/each}
          </tbody>
        </table>
      {/if}
    </section>

    <section class="panel">
      <div class="panel-head"><h2>{t('mail.access')}</h2></div>
      <dl class="kv">
        <div><dt>{t('mail.server')}</dt><dd><code>{data.hostname}</code></dd></div>
        <div><dt>IMAP / POP3 / SMTP</dt><dd>993 · 995 · 465 ({t('mail.ssl')}), 587 (STARTTLS)</dd></div>
        <div><dt>{t('mail.login')}</dt><dd>{t('mail.login_hint')}</dd></div>
        {#if data.webmail}
          <div><dt>{t('mail.webmail')}</dt><dd><a href={`${location.protocol}//${location.hostname}:${data.apps_port}/webmail/`} target="_blank" rel="noopener">{location.hostname}:{data.apps_port}/webmail/ <ExternalLink size={13} aria-hidden="true" /></a></dd></div>
        {/if}
      </dl>
    </section>
  {/if}
</div>

<Dialog open={!!cf} onclose={() => (cf = null)} title={t('mail.cf_title')} wide>
  {#if cf}
    <div class="form">
      {#if !cf.Zone}
        <p>{t('mail.cf_no_zone', { d: d.name })}</p>
        <p><a href="/cloudflare" use:link>{t('mail.cf_open')}</a></p>
      {:else}
        <p class="muted small">{t('mail.cf_hint', { z: cf.Zone })}{#if cf.Status !== 'active'}{' '}{t('mail.cf_pending')}{/if}</p>
        <ul class="cf">
          {#each cf.Items || [] as r (r.Key)}
            <li>
              <label class="check">
                <input type="checkbox" bind:checked={r.on} disabled={cfBusy || (r.State !== 'missing' && r.State !== 'different')} />
                <span class="val">
                  <b>{r.Type}</b> {r.Name} · <span class="st {r.State === 'conflict' ? 'different' : r.State}">{t('mail.cf_state.' + r.State)}</span>
                  <code class="block">{r.Type === 'MX' ? `${r.Priority} ${r.Value}` : r.Value}</code>
                  {#if r.State !== 'ok' && r.Found?.length}<span class="muted small block">{t('mail.dns_found')}: {r.Found.join(' · ')}</span>{/if}
                </span>
              </label>
            </li>
          {/each}
        </ul>
      {/if}
      {#if cf.fail || cf.Error}<p class="error" role="alert">{cf.fail || cf.Error}</p>{/if}
    </div>
  {/if}
  {#snippet actions()}
    <button class="btn" onclick={() => (cf = null)}>{t('cancel')}</button>
    {#if cf?.Zone}<button class="btn primary" onclick={() => askCloudflare(cfKeys)} disabled={cfBusy || !cfKeys.length}>{t('mail.cf_write', { n: cfKeys.length })}</button>{/if}
  {/snippet}
</Dialog>

<Dialog open={!!box} onclose={() => (box = null)} title={box?.id ? box.address : t('mail.add_box')}>
  {#if box}
    <form id="mail-box" class="form" onsubmit={saveBox}>
      {#if !box.id}
        <label class="field">
          <span>{t('mail.col.address')}</span>
          <span class="local"><input bind:value={box.local} required spellcheck="false" autocapitalize="none" autocomplete="off" /><span class="muted">@{d.name}</span></span>
        </label>
      {/if}
      <label class="field">
        <span>{box.id ? t('mail.new_password') : t('mail.password')}</span>
        <span class="local">
          <input bind:value={box.password} type="text" minlength="8" maxlength="128" autocomplete="new-password" spellcheck="false" required={!box.id} placeholder={box.id ? t('mail.password_keep') : ''} />
          <button type="button" class="btn sm icon" onclick={() => (box.password = genPassword())} aria-label={t('mail.generate')} title={t('mail.generate')}><KeyRound size={15} aria-hidden="true" /></button>
        </span>
      </label>
      <label class="field narrow">
        <span>{t('mail.quota')}</span>
        <input type="number" min="0" bind:value={box.quota_mb} />
        <span class="hint">{t('mail.quota_hint')}</span>
      </label>
      <label class="field">
        <span>{t('mail.forward_to')}</span>
        <textarea rows="2" bind:value={box.forward} spellcheck="false" autocapitalize="none" placeholder="name@example.com"></textarea>
      </label>
      {#if box.forward.trim()}
        <label class="check"><input type="checkbox" bind:checked={box.keep_copy} /><span>{t('mail.keep_copy')}</span></label>
        <label class="check"><input type="checkbox" bind:checked={box.relay_forward} /><span>{t('mail.relay_forward')}</span></label>
        <p class="hint">{t('mail.relay_forward_hint')}</p>
      {/if}
      <label class="check"><input type="checkbox" bind:checked={box.auto} /><span>{t('mail.autoreply_on')}</span></label>
      {#if box.auto}
        <label class="field"><span>{t('mail.auto_subject')}</span><input bind:value={box.auto_subject} maxlength="200" /></label>
        <label class="field"><span>{t('mail.auto_body')}</span><textarea rows="4" bind:value={box.auto_body} maxlength="8000"></textarea></label>
      {/if}
      <label class="field"><span>{t('mail.note')}</span><input bind:value={box.note} maxlength="500" /></label>
      {#if box.id}
        <label class="check"><input type="checkbox" bind:checked={box.enabled} /><span>{t('mail.enabled')}<span class="muted small block">{t('mail.enabled_hint')}</span></span></label>
      {/if}
      {#if box.error}<p class="error" role="alert">{box.error}</p>{/if}
    </form>
  {/if}
  {#snippet actions()}
    <button class="btn" onclick={() => (box = null)}>{t('cancel')}</button>
    <button class="btn primary" form="mail-box" disabled={saving}>{t('save')}</button>
  {/snippet}
</Dialog>

<Dialog open={!!alias} onclose={() => (alias = null)} title={alias?.id ? t('mail.edit_alias') : t('mail.add_alias')}>
  {#if alias}
    <form id="mail-alias" class="form" onsubmit={saveAlias}>
      <label class="field">
        <span>{t('mail.col.address')}</span>
        <span class="local"><input bind:value={alias.local} required spellcheck="false" autocapitalize="none" /><span class="muted">@{d.name}</span></span>
      </label>
      <label class="field">
        <span>{t('mail.alias_targets')}</span>
        <textarea rows="3" bind:value={alias.targets} required spellcheck="false" autocapitalize="none"></textarea>
        <span class="hint">{t('mail.alias_targets_hint')}</span>
      </label>
      {#if alias.error}<p class="error" role="alert">{alias.error}</p>{/if}
    </form>
  {/if}
  {#snippet actions()}
    <button class="btn" onclick={() => (alias = null)}>{t('cancel')}</button>
    <button class="btn primary" form="mail-alias">{t('save')}</button>
  {/snippet}
</Dialog>

<Dialog open={!!created} onclose={() => (created = null)} title={t('mail.created_title')}>
  {#if created}
    <div class="form">
      <p>{t('mail.created_text')}</p>
      <dl class="kv creds">
        <div><dt>{t('mail.login')}</dt><dd><code>{created.address}</code></dd></div>
        <div><dt>{t('mail.password')}</dt><dd><code>{created.password}</code> <button class="btn ghost sm icon" onclick={() => copy(created.password)} aria-label={t('copy')}><Copy size={13} aria-hidden="true" /></button></dd></div>
        <div><dt>{t('mail.server')}</dt><dd><code>{data?.hostname}</code></dd></div>
      </dl>
    </div>
  {/if}
  {#snippet actions()}
    <button class="btn primary" onclick={() => (created = null)}>{t('done')}</button>
  {/snippet}
</Dialog>

<style>
  .callout > :global(svg) {
    flex: none;
  }
  .paused {
    display: grid;
    gap: 0.4rem;
    min-width: 0;
    overflow-wrap: anywhere;
  }
  .back {
    display: inline-flex;
    align-items: center;
    gap: 0.35rem;
    justify-self: start;
    color: var(--ink-2);
    text-decoration: none;
    font-weight: 500;
  }
  .back:hover {
    color: var(--brand);
  }
  .head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 1rem;
    flex-wrap: wrap;
  }
  .dname {
    margin: 0;
    overflow-wrap: anywhere;
  }
  .row {
    display: flex;
    gap: 0.5rem;
    flex-wrap: wrap;
    align-items: center;
  }
  .addr {
    overflow-wrap: anywhere;
    font-weight: 500;
  }
  .tags {
    display: inline-flex;
    gap: 0.3rem;
    margin-left: 0.4rem;
    flex-wrap: wrap;
  }
  .tag {
    display: inline-flex;
    align-items: center;
    gap: 0.2rem;
    font-size: 0.75rem;
    padding: 0 0.45rem;
    border-radius: 999px;
    background: var(--brand-soft);
    color: var(--brand);
  }
  .tag.off {
    background: var(--surface-2);
    color: var(--ink-3);
  }
  tr.off .addr {
    color: var(--ink-3);
  }
  .bar {
    display: block;
    height: 4px;
    border-radius: 2px;
    background: var(--line);
    margin-top: 0.3rem;
    max-width: 10rem;
  }
  .bar span {
    display: block;
    height: 100%;
    border-radius: 2px;
    background: var(--brand);
  }
  .act {
    text-align: right;
    white-space: nowrap;
  }
  .catch {
    display: flex;
    gap: 0.75rem;
    align-items: center;
    flex-wrap: wrap;
    border-top: 1px solid var(--line);
  }
  .cf {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: 0.9rem;
  }
  .cf .val {
    min-width: 0;
    overflow-wrap: anywhere;
  }
  .val code {
    overflow-wrap: anywhere;
    word-break: break-all;
    font-size: 0.8125rem;
  }
  .st {
    display: inline-flex;
    gap: 0.3rem;
    align-items: center;
    font-weight: 500;
    white-space: nowrap;
  }
  .st.ok {
    color: var(--good-text);
  }
  .st.missing,
  .st.different {
    color: var(--warn-text);
  }
  .st.unknown {
    color: var(--ink-3);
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
  .creds div {
    padding: 0.3rem 0;
    grid-template-columns: 8rem minmax(0, 1fr);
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
  .form {
    display: grid;
    gap: 1rem;
  }
  .narrow {
    max-width: 12rem;
  }
  .local {
    display: flex;
    gap: 0.4rem;
    align-items: center;
  }
  .local input {
    flex: 1;
    min-width: 0;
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
  .error {
    color: var(--crit-text);
    font-size: 0.875rem;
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
    .kv div {
      grid-template-columns: minmax(0, 1fr);
      gap: 0.1rem;
    }
  }
  .guide summary {
    cursor: pointer;
    font-weight: 600;
  }
  .guide ol {
    margin: 0.6rem 0 0;
    padding-left: 1.3rem;
    display: grid;
    gap: 0.45rem;
    line-height: 1.5;
  }
</style>
