<script>
  import { onDestroy } from 'svelte';
  import { ArrowLeft, Plus, Pencil, Trash2, Copy, LoaderCircle, CircleAlert, Download, ShieldCheck } from '@lucide/svelte';
  import Dialog from '../components/Dialog.svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { link, navigate } from '../lib/router.svelte.js';
  import { toast } from '../lib/toast.svelte.js';

  let { id } = $props();

  let data = $state(null);
  let error = $state(null);
  let filter = $state('');

  async function load() {
    try {
      data = await api.get('/dns/zones/' + id);
      error = null;
    } catch (e) {
      if (e.status === 404 && data?.zone.status === 'deleting') {
        toast(t('dns.zone_deleted', { z: data.zone.name }));
        navigate('/dns', true);
        return;
      }
      error = e;
    }
  }
  load();
  const busy = $derived(data && (data.zone.status === 'pending' || data.zone.status === 'deleting'));
  const timer = setInterval(() => !document.hidden && busy && load(), 1500);
  onDestroy(() => clearInterval(timer));

  const zone = $derived(data?.zone);
  const records = $derived(
    (zone?.record_list || []).filter((r) => !r.acme && (!filter || `${r.name} ${r.type} ${r.value}`.toLowerCase().includes(filter.toLowerCase())))
  );
  const fullName = (n) => (n === '@' ? zone.name : `${n}.${zone.name}`);
  function shown(r) {
    switch (r.type) {
      case 'MX':
        return `${r.priority} ${r.value}`;
      case 'SRV':
        return `${r.priority} ${r.weight} ${r.port} ${r.value}`;
      case 'CAA':
        return `${r.priority} ${r.value}`;
      case 'CNAME':
      case 'NS':
        return r.value === '@' ? zone.name : r.value;
    }
    return r.value;
  }

  // ---- record editor ----
  const types = ['A', 'AAAA', 'CNAME', 'MX', 'TXT', 'SRV', 'CAA', 'NS'];
  const ttls = [300, 3600, 86400];
  let edOpen = $state(false);
  let ed = $state({});
  let edError = $state('');
  let saving = $state(false);
  function openEditor(r) {
    ed = r
      ? { ...r, name: r.name === '@' ? '' : r.name }
      : { id: 0, name: '', type: 'A', ttl: 3600, priority: 10, weight: 5, port: 0, value: data.ip4 || '' };
    if (ed.type === 'CAA' && r) ed.value = r.value;
    edError = '';
    lastType = ed.type;
    edOpen = true;
  }
  // A new record's value follows its type: addresses for A/AAAA, empty otherwise.
  let lastType = 'A';
  $effect(() => {
    if (!edOpen || ed.id || ed.type === lastType) return;
    const auto = ['', data?.ip4, data?.ip6];
    if (auto.includes(ed.value)) ed.value = ed.type === 'A' ? data?.ip4 || '' : ed.type === 'AAAA' ? data?.ip6 || '' : '';
    lastType = ed.type;
  });

  async function saveRecord(e) {
    e.preventDefault();
    saving = true;
    edError = '';
    const body = {
      name: ed.name.trim() || '@',
      type: ed.type,
      ttl: Number(ed.ttl),
      priority: Number(ed.priority) || 0,
      weight: Number(ed.weight) || 0,
      port: Number(ed.port) || 0,
      value: ed.value,
    };
    if (ed.type !== 'MX' && ed.type !== 'SRV' && ed.type !== 'CAA') body.priority = 0;
    try {
      if (ed.id) await api.patch(`/dns/zones/${id}/records/${ed.id}`, body);
      else await api.post(`/dns/zones/${id}/records`, body);
      edOpen = false;
      toast(t('dns.record_saved'));
      load();
    } catch (err) {
      edError = errorText(err);
    } finally {
      saving = false;
    }
  }
  async function removeRecord(r) {
    try {
      await api.del(`/dns/zones/${id}/records/${r.id}`);
      load();
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }

  let delOpen = $state(false);
  async function removeZone() {
    try {
      await api.del('/dns/zones/' + id);
      delOpen = false;
      load();
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }

  // ---- DNSSEC ----
  let dsOffOpen = $state(false);
  let dsBusy = $state(false);
  async function setDNSSEC(mode) {
    dsBusy = true;
    try {
      await api.put(`/dns/zones/${id}/dnssec`, { mode });
      dsOffOpen = false;
      await load();
    } catch (err) {
      toast(errorText(err), 'error');
    } finally {
      dsBusy = false;
    }
  }
  const algName = { 8: 'RSASHA256', 13: 'ECDSAP256SHA256', 14: 'ECDSAP384SHA384', 15: 'ED25519' };
  // Signing takes a moment after the zone is published: look again.
  $effect(() => {
    if (zone?.dnssec === 'on' && !busy && !data.dnssec?.signed) {
      const tm = setTimeout(load, 3000);
      return () => clearTimeout(tm);
    }
  });

  // ---- import ----
  let imOpen = $state(false);
  let im = $state({ source: 'lookup', server: '', text: '' });
  let preview = $state(null);
  let picked = $state([]);
  let replace = $state(false);
  let imBusy = $state(false);
  let imError = $state('');
  function openImport(auto) {
    im = { source: 'lookup', server: '', text: '' };
    preview = null;
    replace = false;
    imError = '';
    imOpen = true;
    if (auto) runPreview();
  }
  async function runPreview(e) {
    e?.preventDefault();
    imBusy = true;
    imError = '';
    try {
      preview = await api.post(`/dns/zones/${id}/import/preview`, im);
      picked = preview.records.map((r) => !r.exists && !r.ours);
    } catch (err) {
      imError = errorText(err);
    } finally {
      imBusy = false;
    }
  }
  const pickedCount = $derived(picked.filter(Boolean).length);
  const imValue = (r) => (r.value === '@' ? zone.name : r.value);
  async function runImport() {
    imBusy = true;
    imError = '';
    try {
      const records = preview.records.filter((_, i) => picked[i]).map(({ exists, ours, ...r }) => r);
      const res = await api.post(`/dns/zones/${id}/import`, { records, replace });
      imOpen = false;
      toast(t('dns.imported', { n: res.added }));
      load();
    } catch (err) {
      imError = errorText(err);
    } finally {
      imBusy = false;
    }
  }
  // A zone just created with "copy from current DNS" opens the import at once.
  // svelte-ignore state_referenced_locally (once, when the page opens)
  if (sessionStorage.getItem('sova.zoneImport') === String(id)) {
    sessionStorage.removeItem('sova.zoneImport');
    openImport(true);
  }

  async function copy(text) {
    try {
      await navigator.clipboard.writeText(text);
      toast(t('copied'));
    } catch {
      /* needs a secure context */
    }
  }
</script>

<div class="page">
  <a href="/dns" use:link class="back"><ArrowLeft size={16} aria-hidden="true" />{t('nav.dns')}</a>

  {#if error && !data}
    <div class="callout crit" role="alert">{errorText(error)}</div>
  {:else if !data}
    <p class="muted">{t('loading')}</p>
  {:else}
    <header class="head">
      <div class="title">
        <h2 class="zname">{zone.name}</h2>
        <span class="muted small">{t('dns.serial')}: {zone.serial || '—'}</span>
      </div>
      <div class="head-actions">
        <button class="btn primary" onclick={() => openEditor(null)} disabled={zone.status === 'deleting'}>
          <Plus size={16} aria-hidden="true" />{t('dns.add_record')}
        </button>
        <button class="btn" onclick={() => openImport(false)} disabled={zone.status === 'deleting'}>
          <Download size={16} aria-hidden="true" />{t('dns.import')}
        </button>
        <button class="btn danger icon" onclick={() => (delOpen = true)} disabled={zone.status === 'deleting'} aria-label={t('dns.delete_zone')} title={t('dns.delete_zone')}>
          <Trash2 size={16} aria-hidden="true" />
        </button>
      </div>
    </header>

    {#if busy}
      <div class="callout" role="status"><LoaderCircle size={18} class="spin" aria-hidden="true" /><span>{t('dns.publishing')}</span></div>
    {:else if zone.status === 'error'}
      <div class="callout crit" role="alert"><CircleAlert size={18} aria-hidden="true" /><div><strong>{t('dns.error_title')}</strong><pre>{zone.error}</pre></div></div>
    {/if}

    <section class="panel">
      <div class="panel-head"><h2>{t('dns.delegation')}</h2></div>
      <div class="panel-body stack">
        <p>{t('dns.delegation_text')}</p>
        <ul class="ns">
          {#each data.nameservers as n}
            <li><code>{n}</code><button class="btn ghost sm icon" onclick={() => copy(n)} aria-label="{t('copy')}: {n}"><Copy size={14} aria-hidden="true" /></button></li>
          {/each}
        </ul>
        {#if data.glue?.length}
          <p class="muted small">{t('dns.glue_text')}</p>
          <ul class="ns">
            {#each data.glue as g}<li><code>{g.name}</code> → <code>{g.ips.join(', ') || '—'}</code></li>{/each}
          </ul>
        {/if}
      </div>
    </section>

    <section class="panel">
      <div class="panel-head">
        <h2><ShieldCheck size={18} aria-hidden="true" class="h-ico" />{t('dns.dnssec')}</h2>
        {#if zone.dnssec === 'on'}
          <button class="btn sm" onclick={() => (dsOffOpen = true)} disabled={dsBusy}>{t('dns.dnssec_disable')}</button>
        {/if}
      </div>
      <div class="panel-body stack">
        {#if !zone.dnssec}
          <p>{t('dns.dnssec_off')}</p>
          <p class="muted small">{t('dns.dnssec_enable_hint')}</p>
          <div><button class="btn" onclick={() => setDNSSEC('on')} disabled={dsBusy || zone.status === 'deleting'}>{t('dns.dnssec_enable')}</button></div>
        {:else if zone.dnssec === 'insecure'}
          <p>{t('dns.dnssec_withdrawing')}</p>
          <div class="row-btns">
            <button class="btn" onclick={() => setDNSSEC('off')} disabled={dsBusy}>{t('dns.dnssec_finish')}</button>
            <button class="btn ghost" onclick={() => setDNSSEC('on')} disabled={dsBusy}>{t('dns.dnssec_enable')}</button>
          </div>
        {:else if !data.dnssec?.signed || !data.dnssec?.keys.length}
          <p class="muted busy"><LoaderCircle size={16} class="spin" aria-hidden="true" />{t('dns.dnssec_signing')}</p>
        {:else}
          <p>{t('dns.dnssec_on')}</p>
          {#each data.dnssec.keys as k}
            {@const ds = k.ds.split(' ')}
            <dl class="dskv">
              <div><dt>{t('dns.dnssec_keytag')}</dt><dd><code>{ds[0]}</code></dd></div>
              <div><dt>{t('dns.dnssec_alg')}</dt><dd><code>{ds[1]}</code> <span class="muted small">{algName[ds[1]] || ''}</span></dd></div>
              <div><dt>{t('dns.dnssec_digest_type')}</dt><dd><code>{ds[2]}</code> <span class="muted small">SHA-256</span></dd></div>
              <div><dt>{t('dns.dnssec_digest')}</dt><dd><code>{ds[3]}</code><button class="btn ghost sm icon" onclick={() => copy(ds[3])} aria-label="{t('copy')}: {t('dns.dnssec_digest')}"><Copy size={14} aria-hidden="true" /></button></dd></div>
            </dl>
            <p class="muted small">{t('dns.dnssec_dnskey')}</p>
            <dl class="dskv">
              <div><dt>{t('dns.dnssec_flags')}</dt><dd><code>{k.flags}</code></dd></div>
              <div><dt>{t('dns.dnssec_pubkey')}</dt><dd><code>{k.public_key}</code><button class="btn ghost sm icon" onclick={() => copy(k.public_key)} aria-label="{t('copy')}: {t('dns.dnssec_pubkey')}"><Copy size={14} aria-hidden="true" /></button></dd></div>
            </dl>
          {/each}
        {/if}
      </div>
    </section>

    <section class="panel">
      <div class="panel-head">
        <h2>{t('dns.records')}</h2>
        <input class="search" type="search" bind:value={filter} placeholder={t('dns.filter')} aria-label={t('dns.filter')} />
      </div>
      <table class="table records">
        <thead>
          <tr>
            <th>{t('dns.col.name')}</th>
            <th>{t('dns.col.type')}</th>
            <th>{t('dns.col.value')}</th>
            <th>TTL</th>
            <th><span class="sr-only">{t('edit')}</span></th>
          </tr>
        </thead>
        <tbody>
          {#each records as r (r.id)}
            <tr>
              <td class="rname"><span>{r.name === '@' ? '@' : r.name}</span><span class="muted">{r.name === '@' ? '' : '.' + zone.name}</span></td>
              <td data-label={t('dns.col.type')}><span class="type t-{r.type}">{r.type}</span></td>
              <td data-label={t('dns.col.value')} class="value">{shown(r)}</td>
              <td data-label="TTL" class="num">{r.ttl}</td>
              <td class="actions">
                <button class="btn sm ghost icon" onclick={() => openEditor(r)} aria-label="{t('edit')}: {fullName(r.name)} {r.type}" title={t('edit')}><Pencil size={15} aria-hidden="true" /></button>
                <button class="btn sm ghost icon" onclick={() => removeRecord(r)} aria-label="{t('delete')}: {fullName(r.name)} {r.type}" title={t('delete')}><Trash2 size={15} aria-hidden="true" /></button>
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </section>
  {/if}
</div>

<Dialog bind:open={edOpen} title={ed.id ? t('dns.edit_record') : t('dns.add_record')}>
  <form id="rec-form" class="form" onsubmit={saveRecord}>
    <div class="grid2">
      <label class="field">
        <span>{t('dns.col.type')}</span>
        <select bind:value={ed.type}>
          {#each types as ty}<option value={ty}>{ty}</option>{/each}
        </select>
      </label>
      <label class="field">
        <span>TTL</span>
        <select bind:value={ed.ttl}>
          {#each ttls as v}<option value={v}>{t('dns.ttl.' + v)}</option>{/each}
          {#if !ttls.includes(Number(ed.ttl))}<option value={ed.ttl}>{ed.ttl}</option>{/if}
        </select>
      </label>
    </div>
    <label class="field">
      <span>{t('dns.col.name')}</span>
      <div class="suffix">
        <input bind:value={ed.name} placeholder="@" autocapitalize="none" spellcheck="false" />
        <span class="muted">.{zone?.name}</span>
      </div>
      <span class="hint">{t('dns.name_hint')}</span>
    </label>
    {#if ed.type === 'MX' || ed.type === 'SRV'}
      <div class="grid3">
        <label class="field"><span>{t('dns.priority')}</span><input type="number" min="0" max="65535" bind:value={ed.priority} required /></label>
        {#if ed.type === 'SRV'}
          <label class="field"><span>{t('dns.weight')}</span><input type="number" min="0" max="65535" bind:value={ed.weight} required /></label>
          <label class="field"><span>{t('dns.port')}</span><input type="number" min="0" max="65535" bind:value={ed.port} required /></label>
        {/if}
      </div>
    {/if}
    {#if ed.type === 'CAA'}
      <label class="field">
        <span>{t('dns.caa_flag')}</span>
        <select bind:value={ed.priority}><option value={0}>0</option><option value={128}>128 ({t('dns.caa_critical')})</option></select>
      </label>
    {/if}
    <label class="field">
      <span>{t('dns.value.' + ed.type)}</span>
      {#if ed.type === 'TXT'}
        <textarea rows="3" bind:value={ed.value} spellcheck="false" required></textarea>
      {:else}
        <input bind:value={ed.value} spellcheck="false" autocapitalize="none" required />
      {/if}
      <span class="hint">{t('dns.value_hint.' + ed.type)}</span>
    </label>
    {#if edError}<p class="error" role="alert">{edError}</p>{/if}
  </form>
  {#snippet actions()}
    <button class="btn" onclick={() => (edOpen = false)}>{t('cancel')}</button>
    <button class="btn primary" form="rec-form" disabled={saving}>{t('save')}</button>
  {/snippet}
</Dialog>

<Dialog bind:open={imOpen} title={t('dns.import_title')} wide>
  {#if !preview}
    <form id="im-form" class="form" onsubmit={runPreview}>
      <fieldset class="src">
        <legend>{t('dns.import_source')}</legend>
        {#each ['lookup', 'axfr', 'text'] as src}
          <label class="check">
            <input type="radio" name="im-src" value={src} bind:group={im.source} />
            <span>{t('dns.src.' + src)}<span class="muted small block">{t('dns.src.' + src + '_hint')}</span></span>
          </label>
        {/each}
      </fieldset>
      {#if im.source === 'axfr'}
        <label class="field">
          <span>{t('dns.axfr_server')}</span>
          <input bind:value={im.server} required placeholder="ns1.provider.net" autocapitalize="none" spellcheck="false" />
        </label>
      {:else if im.source === 'text'}
        <label class="field">
          <span>{t('dns.zone_text')}</span>
          <textarea class="zonetext" rows="10" bind:value={im.text} required spellcheck="false" placeholder={'$ORIGIN ' + (zone?.name || 'example.com') + '.\n@  3600  IN  A  203.0.113.10\nwww  IN  CNAME  @'}></textarea>
        </label>
      {/if}
      {#if imBusy}<p class="muted busy"><LoaderCircle size={16} class="spin" aria-hidden="true" />{t('dns.import_looking')}</p>{/if}
      {#if imError}<p class="error" role="alert">{imError}</p>{/if}
    </form>
  {:else}
    <div class="form">
      <p class="small muted">
        {t('dns.import_found', { n: preview.records.length })}{#if preview.server}. {t('dns.import_from', { s: preview.server })}{/if}
      </p>
      {#if preview.records.length === 0}
        <p>{t('dns.import_none')}</p>
      {:else}
        <div class="imlist">
          <table class="imtable">
            <thead>
              <tr>
                <th>
                  <input
                    type="checkbox"
                    aria-label={t('dns.import_all')}
                    checked={pickedCount === preview.records.length}
                    onchange={(e) => (picked = preview.records.map(() => e.currentTarget.checked))}
                  />
                </th>
                <th>{t('dns.col.name')}</th>
                <th>{t('dns.col.type')}</th>
                <th>{t('dns.col.value')}</th>
                <th>TTL</th>
              </tr>
            </thead>
            <tbody>
              {#each preview.records as r, i}
                <tr class:dim={r.exists || r.ours}>
                  <td><input type="checkbox" bind:checked={picked[i]} aria-label="{r.name} {r.type} {r.value}" /></td>
                  <td class="rname">{r.name}</td>
                  <td><span class="type">{r.type}</span></td>
                  <td class="value">
                    {#if r.type === 'MX' || r.type === 'CAA'}{r.priority} {/if}{#if r.type === 'SRV'}{r.priority} {r.weight} {r.port} {/if}{imValue(r)}
                    {#if r.exists}<span class="tag">{t('dns.import_exists')}</span>{/if}
                    {#if r.ours}<span class="muted small block">{t('dns.import_ours')}</span>{/if}
                  </td>
                  <td class="num">{r.ttl}</td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      {/if}
      {#if preview.skipped.length}
        <details>
          <summary class="small">{t('dns.import_skipped', { n: preview.skipped.length })}</summary>
          <ul class="skipped">
            {#each preview.skipped as sk}<li><code>{sk.line}</code> <span class="muted">— {t('dns.skip.' + sk.reason)}</span></li>{/each}
          </ul>
        </details>
      {/if}
      {#if preview.records.length}
        <fieldset class="src">
          <label class="check"><input type="radio" name="im-mode" value={false} bind:group={replace} /><span>{t('dns.import_add')}</span></label>
          <label class="check">
            <input type="radio" name="im-mode" value={true} bind:group={replace} />
            <span>{t('dns.import_replace')}<span class="muted small block">{t('dns.import_replace_hint')}</span></span>
          </label>
        </fieldset>
      {/if}
      {#if imError}<p class="error" role="alert">{imError}</p>{/if}
    </div>
  {/if}
  {#snippet actions()}
    <button class="btn" onclick={() => (preview ? (preview = null) : (imOpen = false))}>{preview ? t('dns.import_back') : t('cancel')}</button>
    {#if preview}
      <button class="btn primary" onclick={runImport} disabled={imBusy || pickedCount === 0}>{t('dns.import_do', { n: pickedCount })}</button>
    {:else}
      <button class="btn primary" form="im-form" disabled={imBusy}>{t('dns.import_preview')}</button>
    {/if}
  {/snippet}
</Dialog>

<Dialog bind:open={dsOffOpen} title={t('dns.dnssec_disable')}>
  <p>{t('dns.dnssec_disable_confirm')}</p>
  {#snippet actions()}
    <button class="btn" onclick={() => (dsOffOpen = false)}>{t('cancel')}</button>
    <button class="btn danger" onclick={() => setDNSSEC('insecure')} disabled={dsBusy}>{t('dns.dnssec_disable')}</button>
  {/snippet}
</Dialog>

<Dialog bind:open={delOpen} title={t('dns.delete_zone')}>
  <p>{t('dns.delete_confirm', { z: zone?.name })}</p>
  {#snippet actions()}
    <button class="btn" onclick={() => (delOpen = false)}>{t('cancel')}</button>
    <button class="btn danger" onclick={removeZone}>{t('dns.delete_zone')}</button>
  {/snippet}
</Dialog>

<style>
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
    align-items: flex-end;
    justify-content: space-between;
    gap: 1rem;
    flex-wrap: wrap;
  }
  .title {
    display: grid;
    gap: 0.3rem;
    min-width: 0;
  }
  .zname {
    font-family: var(--font-display);
    font-weight: 600;
    font-size: clamp(1.4rem, 3.6vw, 2.2rem);
    letter-spacing: -0.02em;
    overflow-wrap: anywhere;
  }
  .head-actions {
    display: flex;
    gap: 0.5rem;
  }
  .callout :global(.spin) {
    animation: spin 1s linear infinite;
    color: var(--brand);
    flex: none;
  }
  @keyframes spin {
    to {
      transform: rotate(360deg);
    }
  }
  pre {
    margin: 0.3rem 0 0;
    white-space: pre-wrap;
    overflow-wrap: anywhere;
    font-size: 0.8125rem;
  }
  .stack {
    display: grid;
    gap: 0.6rem;
  }
  .ns {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: 0.25rem;
  }
  .ns li {
    display: flex;
    align-items: center;
    gap: 0.4rem;
    flex-wrap: wrap;
  }
  code,
  .value,
  .rname {
    font-family: ui-monospace, 'SF Mono', Menlo, Consolas, monospace;
    font-size: 0.8125rem;
    overflow-wrap: anywhere;
  }
  .rname span:first-child {
    font-weight: 600;
  }
  .value {
    max-width: 36rem;
  }
  .search {
    width: min(240px, 100%);
    min-height: 34px;
  }
  .type {
    display: inline-block;
    min-width: 3.4rem;
    text-align: center;
    padding: 0.1rem 0.45rem;
    border-radius: 6px;
    font-size: 0.75rem;
    font-weight: 600;
    background: var(--surface-2);
    color: var(--ink-2);
    border: 1px solid var(--line);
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
  .grid3 {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    gap: 1rem;
  }
  .suffix {
    display: flex;
    align-items: center;
    gap: 0.4rem;
  }
  .suffix input {
    flex: 1;
    min-width: 0;
  }
  .suffix span {
    flex: none;
    max-width: 50%;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    font-size: 0.875rem;
  }
  .error {
    color: var(--crit-text);
    font-size: 0.875rem;
  }
  .dskv {
    margin: 0;
    display: grid;
    gap: 0.3rem;
  }
  .dskv div {
    display: grid;
    grid-template-columns: 9rem minmax(0, 1fr);
    gap: 0.75rem;
    align-items: baseline;
  }
  .dskv dt {
    color: var(--ink-3);
    font-size: 0.875rem;
  }
  .dskv dd {
    margin: 0;
    display: flex;
    align-items: center;
    gap: 0.3rem;
    min-width: 0;
  }
  .dskv dd code {
    overflow-wrap: anywhere;
    min-width: 0;
  }
  .row-btns {
    display: flex;
    gap: 0.5rem;
    flex-wrap: wrap;
  }
  .panel-head h2 :global(.h-ico) {
    vertical-align: -3px;
    margin-right: 0.35rem;
    color: var(--brand);
  }
  @media (max-width: 600px) {
    .dskv div {
      grid-template-columns: minmax(0, 1fr);
      gap: 0.1rem;
    }
  }
  .src {
    border: 0;
    margin: 0;
    padding: 0;
    display: grid;
    gap: 0.6rem;
  }
  .src legend {
    font-weight: 500;
    margin-bottom: 0.5rem;
    padding: 0;
  }
  .check {
    display: flex;
    gap: 0.6rem;
    align-items: flex-start;
  }
  .check input,
  .imtable input {
    width: 18px;
    height: 18px;
    min-height: 18px;
    margin-top: 2px;
    accent-color: var(--brand);
  }
  .block {
    display: block;
  }
  .busy {
    display: inline-flex;
    gap: 0.4rem;
    align-items: center;
  }
  .busy :global(.spin) {
    animation: spin 1s linear infinite;
  }
  .zonetext {
    font-family: ui-monospace, 'SF Mono', Menlo, Consolas, monospace;
    font-size: 0.8125rem;
  }
  .imlist {
    max-height: min(50vh, 420px);
    overflow: auto;
    border: 1px solid var(--line);
    border-radius: var(--r-md, 8px);
  }
  .imtable {
    width: 100%;
    border-collapse: collapse;
    font-size: 0.875rem;
  }
  .imtable th {
    text-align: left;
    font-size: 0.8125rem;
    font-weight: 500;
    color: var(--ink-3);
    border-bottom: 1px solid var(--line);
  }
  .imtable td {
    border-bottom: 1px solid var(--line);
  }
  .imtable td,
  .imtable th {
    padding: 0.35rem 0.6rem;
    vertical-align: top;
  }
  .imtable th {
    position: sticky;
    top: 0;
    background: var(--surface);
    z-index: 1;
  }
  .imtable tr.dim td {
    color: var(--ink-3);
  }
  .imtable .value {
    max-width: none;
  }
  .tag {
    font-size: 0.75rem;
    margin-left: 0.4rem;
    color: var(--ink-3);
    font-family: var(--font-body, inherit);
  }
  .skipped {
    margin: 0.4rem 0 0;
    padding-left: 1.1rem;
    max-height: 10rem;
    overflow: auto;
    font-size: 0.8125rem;
  }
  /* Phones: one compact line per record instead of the generic card. */
  @media (max-width: 720px) {
    :global(.table.records tbody tr) {
      display: grid !important;
      grid-template-columns: auto minmax(0, 1fr) auto;
      grid-template-areas: 'type name actions' 'type value actions';
      column-gap: 0.7rem;
      row-gap: 0.15rem;
      align-items: center;
      padding: 0.6rem 0.9rem !important;
    }
    :global(.table.records tbody td) {
      padding: 0 !important;
      display: block !important;
    }
    :global(.table.records tbody td::before) {
      display: none !important;
    }
    :global(.table.records td.rname) {
      grid-area: name;
    }
    :global(.table.records td:nth-child(2)) {
      grid-area: type;
    }
    :global(.table.records td.value) {
      grid-area: value;
      color: var(--ink-2);
    }
    :global(.table.records td:nth-child(4)) {
      display: none !important;
    }
    :global(.table.records td.actions) {
      grid-area: actions;
      display: flex !important;
    }
  }
  @media (max-width: 600px) {
    .grid3 {
      grid-template-columns: repeat(2, minmax(0, 1fr));
    }
  }
</style>
