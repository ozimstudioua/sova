<script>
  import { onDestroy } from 'svelte';
  import { Plus, Pencil, Trash2, ArrowUp, ArrowDown, ShieldCheck, ShieldOff, Ban, LoaderCircle, Unlock, SlidersHorizontal } from '@lucide/svelte';
  import Dialog from '../components/Dialog.svelte';
  import { confirmAction } from '../components/Confirm.svelte';
  import { api } from '../lib/api.js';
  import { locale } from '../lib/format.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { toast } from '../lib/toast.svelte.js';

  let data = $state(null);
  let f2b = $state(null);
  let error = $state(null);
  let saving = $state(false);
  async function load() {
    try {
      data = await api.get('/firewall');
      error = null;
    } catch (e) {
      error = e;
    }
  }
  async function loadF2B() {
    try {
      f2b = await api.get('/firewall/f2b');
    } catch {
      f2b = null;
    }
  }
  load();
  loadF2B();
  const timer = setInterval(() => {
    if (document.hidden) return;
    load();
    loadF2B();
  }, 15000);
  onDestroy(() => clearInterval(timer));

  // Every change is live at once; the server rolls it back unless we confirm.
  async function change(fn) {
    saving = true;
    try {
      let res;
      try {
        res = await fn('');
      } catch (e) {
        if (e.code !== 'fw_lockout_ssh') throw e;
        if (!(await confirmAction(t('fw.ssh_lockout', { ip: e.message }), t('fw.continue'), true))) return false;
        res = await fn('?ssh_ok=1');
      }
      if (res?.confirm) {
        await new Promise((r) => setTimeout(r, 1500));
        await api.post('/firewall/confirm');
      }
      await load();
      return true;
    } catch (e) {
      toast(errorText(e), 'error');
      await load();
      return false;
    } finally {
      saving = false;
    }
  }

  async function toggle() {
    const s = data.settings;
    if (s.enabled && !(await confirmAction(t('fw.off_confirm'), t('fw.turn_off'), true))) return;
    if (await change((q) => api.put('/firewall' + q, { enabled: !s.enabled, policy: s.policy }))) toast(s.enabled ? t('fw.is_off') : t('fw.is_on'));
  }
  async function openWeb() {
    if (await change((q) => api.post('/firewall/open-web' + q))) toast(t('saved'));
  }
  async function setPolicy(p) {
    if (p === data.settings.policy) return;
    await change((q) => api.put('/firewall' + q, { enabled: data.settings.enabled, policy: p }));
  }

  // ---- SSH port ----
  let sshNew = $state('');
  const sshPorts = $derived(data?.status.ssh_ports || []);
  async function sshOpen(e) {
    e.preventDefault();
    const port = Number(sshNew);
    if (await change((q) => api.post('/firewall/ssh-port' + q, { step: 'open', port }))) {
      sshNew = '';
      toast(t('ssh.opened', { ports: data.status.ssh_ports.join(', ') }));
    }
  }
  async function sshKeep(port) {
    if (await change((q) => api.post('/firewall/ssh-port' + q, { step: 'keep', port }))) toast(t('ssh.done', { port }));
  }

  // ---- rules ----
  const presets = [
    ['SSH', 'tcp', String(22)],
    ['HTTP, HTTPS', 'tcp', '80,443'],
    ['DNS', 'both', '53'],
    ['MySQL / MariaDB', 'tcp', '3306'],
    ['PostgreSQL', 'tcp', '5432'],
    ['FTP', 'tcp', '21,40000-40100'],
    ['SMTP', 'tcp', '25,465,587'],
    ['IMAP, POP3', 'tcp', '143,993,110,995'],
  ];
  let rule = $state(null);
  function openRule(r) {
    rule = r ? { ...r, error: '' } : { id: 0, action: 'allow', proto: 'tcp', ports: '', source: '', comment: '', enabled: true, error: '' };
  }
  const presetPorts = (p) => (p[0] === 'SSH' ? data.status.ssh_ports.join(',') : p[2]);
  const normPorts = (s) => s.replace(/\s+/g, '').split(',').filter(Boolean).sort().join(',');
  // The preset the rule currently matches, so the select shows it.
  const presetIdx = $derived(rule ? presets.findIndex((p) => p[1] === rule.proto && normPorts(presetPorts(p)) === normPorts(rule.ports || '')) : -1);
  function usePreset(e) {
    const p = presets[Number(e.target.value)];
    if (!p) return;
    if (!rule.comment || presets.some((x) => x[0] === rule.comment)) rule.comment = p[0];
    rule.proto = p[1];
    rule.ports = presetPorts(p);
  }
  async function saveRule(e) {
    e.preventDefault();
    const body = { action: rule.action, proto: rule.proto, ports: rule.proto === 'icmp' || rule.proto === 'any' ? '' : rule.ports, source: rule.source, comment: rule.comment, enabled: rule.enabled };
    const id = rule.id;
    saving = true;
    try {
      const run = (q) => (id ? api.put(`/firewall/rules/${id}${q}`, body) : api.post('/firewall/rules' + q, body));
      let res;
      try {
        res = await run('');
      } catch (err) {
        if (err.code !== 'fw_lockout_ssh') throw err;
        if (!(await confirmAction(t('fw.ssh_lockout', { ip: err.message }), t('fw.continue'), true))) return;
        res = await run('?ssh_ok=1');
      }
      rule = null;
      if (res?.confirm) {
        await new Promise((r) => setTimeout(r, 1500));
        await api.post('/firewall/confirm');
      }
      toast(t('saved'));
      load();
    } catch (err) {
      if (rule) rule.error = errorText(err);
      else toast(errorText(err), 'error');
    } finally {
      saving = false;
    }
  }
  async function removeRule(r) {
    if (!(await confirmAction(t('fw.delete_confirm', { r: describe(r) }), t('delete'), true))) return;
    await change((q) => api.del(`/firewall/rules/${r.id}${q}`));
  }
  async function toggleRule(r) {
    await change((q) => api.put(`/firewall/rules/${r.id}${q}`, { ...r, hits: undefined, enabled: !r.enabled }));
  }
  async function move(i, d) {
    const ids = data.rules.map((r) => r.id);
    [ids[i], ids[i + d]] = [ids[i + d], ids[i]];
    await change((q) => api.post('/firewall/order' + q, { ids }));
  }
  let block = $state('');
  async function quickBlock(e) {
    e.preventDefault();
    const src = block.trim();
    if (!src) return;
    const ok = await change((q) => api.post('/firewall/rules' + q, { action: 'deny', proto: 'any', ports: '', source: src, comment: t('fw.blocked_by_hand'), enabled: true }));
    if (ok) {
      block = '';
      toast(t('fw.blocked', { ip: src }));
    }
  }

  function describe(r) {
    const what = r.proto === 'any' ? t('fw.proto.any') : r.proto === 'icmp' ? 'ICMP (ping)' : `${r.proto === 'both' ? 'TCP+UDP' : r.proto.toUpperCase()} ${r.ports || t('fw.all_ports')}`;
    return `${what}, ${r.source || t('fw.anywhere')}`;
  }
  const nf = $derived(new Intl.NumberFormat(locale()));

  // ---- fail2ban ----
  let installing = $state(false);
  async function installF2B() {
    installing = true;
    try {
      await api.post('/firewall/f2b/install');
      toast(t('fw.f2b_installing'));
      for (let i = 0; i < 100; i++) {
        await new Promise((r) => setTimeout(r, 3000));
        await loadF2B();
        if (f2b?.active) break;
      }
    } catch (e) {
      toast(errorText(e), 'error');
    } finally {
      installing = false;
    }
  }
  const jailIds = ['ssh', 'mail', 'web404', 'webscan', 'recidive'];
  const jailOf = { sshd: 'ssh', 'postfix-sasl': 'mail', dovecot: 'mail', 'sova-web-404': 'web404', 'sova-web-scan': 'webscan', 'sova-shield': 'shield', recidive: 'recidive' };
  function jailName(n) {
    const id = jailOf[n];
    if (!id) return n;
    if (n === 'postfix-sasl') return t('fw.jail.mail') + ' (SMTP)';
    if (n === 'dovecot') return t('fw.jail.mail') + ' (IMAP, POP3)';
    return t('fw.jail.' + id);
  }
  let f2bForm = $state(null);
  function openF2B() {
    const c = f2b.config;
    // Beside rules of the server's own nothing is ticked for them.
    f2bForm = { jails: Object.fromEntries(jailIds.map((id) => [id, { ...c.jails[id], enabled: c.jails[id].enabled && !f2b.foreign }])), flood: { ...c.flood, enabled: c.flood.enabled && !f2b.foreign }, ignore: (f2b.foreign ? [data.client_ip] : c.ignore || []).join('\n'), error: '', saving: false };
  }
  async function saveF2B(e) {
    e.preventDefault();
    const jails = {};
    for (const id of jailIds) {
      const j = f2bForm.jails[id];
      jails[id] = { enabled: j.enabled, maxretry: Number(j.maxretry), findtime: Number(j.findtime), bantime: Number(j.bantime) };
    }
    if (f2b.foreign) {
      const on = jailIds.filter((id) => jails[id].enabled);
      if (!on.length && !f2bForm.flood.enabled) {
        f2bForm.error = t('fw.f2b_beside_none');
        return;
      }
      f2bForm.error = '';
      let text = t('fw.f2b_beside_confirm', { l: on.map((id) => t('fw.jail.' + id)).join(', ') });
      if (on.includes('recidive')) text += ' ' + t('fw.f2b_beside_recidive', { n: t('fw.jail.recidive') });
      if (on.length && !(await confirmAction(text, t('fw.f2b_add_own')))) return;
    }
    f2bForm.saving = true;
    try {
      const fl = f2bForm.flood;
      const flood = { enabled: fl.enabled, rate: Number(fl.rate), burst: Number(fl.burst), conns: Number(fl.conns) };
      await api.put('/firewall/f2b/config', { confirm: f2b.foreign, jails, flood, ignore: f2bForm.ignore.split(/[\s,]+/).filter(Boolean) });
      f2bForm = null;
      toast(t('saved'));
      loadF2B();
    } catch (err) {
      f2bForm.error = errorText(err);
      f2bForm.saving = false;
    }
  }
  async function unban(ip) {
    try {
      await api.post('/firewall/f2b/unban', { ip });
      toast(t('fw.unbanned', { ip }));
      loadF2B();
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }
</script>

{#snippet jail(j)}
  <div class="jail">
    <h4 class:mono={!j.own}>{j.own ? jailName(j.name) : j.name}</h4>
    {#if !j.own && j.maxretry}
      <p class="muted small">
        {t(j.bantime < 0 ? 'fw.f2b_forever' : 'fw.f2b_limits', { n: j.maxretry, w: Math.round(j.findtime / 60), b: Math.round(j.bantime / 60) })}{#if j.file}<br />{t('fw.f2b_foreign_file', { f: j.file })}{/if}
      </p>
    {/if}
    <p class="muted small">{t('fw.f2b_stats', { f: j.failed, b: j.total })}</p>
    {#if j.banned.length}
      <ul class="banned">
        {#each j.banned as ip}
          <li><span class="src">{ip}</span><button class="btn sm ghost" onclick={() => unban(ip)}><Unlock size={14} aria-hidden="true" />{t('fw.unban')}</button></li>
        {/each}
      </ul>
    {:else}
      <p class="small">{t('fw.f2b_none')}</p>
    {/if}
  </div>
{/snippet}

<div class="page">
  {#if error}<div class="callout crit" role="alert">{errorText(error)}</div>{/if}
  {#if data}
    {@const s = data.settings}
    <section class="panel state" class:on={s.enabled}>
      <div class="state-main">
        {#if s.enabled}<ShieldCheck size={28} aria-hidden="true" />{:else}<ShieldOff size={28} aria-hidden="true" />{/if}
        <div>
          <h2>{s.enabled ? t('fw.on') : t('fw.off')}</h2>
          <p class="muted">{s.enabled ? (s.policy === 'drop' ? t('fw.on_drop_text') : t('fw.on_accept_text')) : t('fw.off_text')}</p>
        </div>
        <button class="btn {s.enabled ? '' : 'primary'}" onclick={toggle} disabled={saving || (!s.enabled && (data.status.conflicts?.length ?? 0) > 0)}>
          {#if saving}<LoaderCircle size={16} class="spin" aria-hidden="true" />{/if}{s.enabled ? t('fw.turn_off') : t('fw.turn_on')}
        </button>
      </div>
      {#if data.status.conflicts?.length}
        <p class="callout warn">{t('fw.conflict', { n: data.status.conflicts.join(', ') })}</p>
      {/if}
      {#if data.web_closed}
        <div class="callout crit sync" role="alert">
          <span>{t('fw.web_closed')}</span>
          <button class="btn sm primary" onclick={openWeb} disabled={saving}>{t('fw.open_web')}</button>
        </div>
      {/if}
      {#if data.status.pending}
        <p class="callout warn">{t('fw.pending')}</p>
      {:else if !data.in_sync}
        <div class="callout warn sync">
          <span>{t('fw.not_applied')}</span>
          <button class="btn sm" onclick={() => change((q) => api.put('/firewall' + q, data.settings))} disabled={saving}>{t('fw.apply_again')}</button>
        </div>
      {/if}
      <fieldset class="policy">
        <legend>{t('fw.policy')}</legend>
        <label class:on={s.policy === 'drop'}>
          <input type="radio" name="policy" checked={s.policy === 'drop'} onchange={() => setPolicy('drop')} disabled={saving} />
          <strong>{t('fw.policy.drop')}</strong><span class="muted small">{t('fw.policy.drop_hint')}</span>
        </label>
        <label class:on={s.policy === 'accept'}>
          <input type="radio" name="policy" checked={s.policy === 'accept'} onchange={() => setPolicy('accept')} disabled={saving} />
          <strong>{t('fw.policy.accept')}</strong><span class="muted small">{t('fw.policy.accept_hint')}</span>
        </label>
      </fieldset>
      <p class="muted small">{s.enabled ? t('fw.policy_note') : t('fw.policy_note_off')}</p>
      <p class="muted small">{t('fw.your_ip', { ip: data.client_ip, port: data.panel_port, ssh: data.status.ssh_ports.join(', ') })}</p>
    </section>

    <section class="panel">
      <div class="panel-head"><h2>{t('ssh.title')}</h2></div>
      <div class="panel-body ssh">
        {#if sshPorts.length > 1}
          {@const fresh = sshPorts[sshPorts.length - 1]}
          {@const old = sshPorts[0]}
          <div class="callout warn">
            <span>{t('ssh.both', { ports: sshPorts.join(', ') })}</span>
            <code class="cmd">ssh -p {fresh} root@{location.hostname}</code>
          </div>
          <div class="row">
            <button class="btn primary" onclick={() => sshKeep(fresh)} disabled={saving}>{t('ssh.keep_new', { port: fresh })}</button>
            <button class="btn" onclick={() => sshKeep(old)} disabled={saving}>{t('ssh.keep_old', { port: old })}</button>
          </div>
        {:else}
          <p>{t('ssh.now', { port: sshPorts[0] ?? 22 })}</p>
          <form class="quick ssh-form" onsubmit={sshOpen}>
            <label class="sr-only" for="ssh-new">{t('ssh.new')}</label>
            <input id="ssh-new" type="number" min="1" max="65535" bind:value={sshNew} placeholder={t('ssh.new')} inputmode="numeric" />
            <button class="btn" disabled={saving || !sshNew}>{#if saving}<LoaderCircle size={15} class="spin" aria-hidden="true" />{/if}{t('ssh.change')}</button>
          </form>
          <p class="muted small">{t('ssh.hint')}</p>
        {/if}
      </div>
    </section>

    <section class="panel">
      <div class="panel-head">
        <h2>{t('fw.rules')}</h2>
        <button class="btn sm" onclick={() => openRule(null)}><Plus size={15} aria-hidden="true" />{t('fw.rule_add')}</button>
      </div>
      <form class="quick" onsubmit={quickBlock}>
        <label class="sr-only" for="fw-block">{t('fw.block_label')}</label>
        <input id="fw-block" bind:value={block} placeholder={t('fw.block_ph')} spellcheck="false" autocapitalize="none" />
        <button class="btn" disabled={saving || !block.trim()}><Ban size={15} aria-hidden="true" />{t('fw.block')}</button>
      </form>
      {#if !data.rules.length}
        <p class="panel-body muted">{t('fw.no_rules')}</p>
      {:else}
        <table class="table">
          <thead>
            <tr><th><span class="sr-only">{t('fw.order')}</span></th><th>{t('fw.action')}</th><th>{t('fw.traffic')}</th><th>{t('fw.source')}</th><th>{t('fw.comment')}</th><th class="num">{t('fw.hits')}</th><th><span class="sr-only">{t('edit')}</span></th></tr>
          </thead>
          <tbody>
            {#each data.rules as r, i (r.id)}
              <tr class:off={!r.enabled}>
                <td class="ord">
                  <button class="btn sm ghost icon" onclick={() => move(i, -1)} disabled={i === 0 || saving} aria-label={t('fw.up')} title={t('fw.up')}><ArrowUp size={14} aria-hidden="true" /></button>
                  <button class="btn sm ghost icon" onclick={() => move(i, 1)} disabled={i === data.rules.length - 1 || saving} aria-label={t('fw.down')} title={t('fw.down')}><ArrowDown size={14} aria-hidden="true" /></button>
                </td>
                <td data-label={t('fw.action')}><span class="act {r.action}">{t('fw.act.' + r.action)}</span></td>
                <td data-label={t('fw.traffic')} class="mono-ish">
                  {#if r.proto === 'any'}{t('fw.proto.any')}{:else if r.proto === 'icmp'}ICMP (ping){:else}{r.proto === 'both' ? 'TCP+UDP' : r.proto.toUpperCase()} <span class="ports">{r.ports || t('fw.all_ports')}</span>{/if}
                </td>
                <td data-label={t('fw.source')} class="src">{r.source || t('fw.anywhere')}</td>
                <td data-label={t('fw.comment')}>{r.comment}</td>
                <td data-label={t('fw.hits')} class="num small muted">{r.hits != null ? nf.format(r.hits) : '—'}</td>
                <td class="actions">
                  <label class="switch" title={r.enabled ? t('fw.rule_on') : t('fw.rule_off')}>
                    <input type="checkbox" role="switch" checked={r.enabled} onchange={() => toggleRule(r)} disabled={saving} aria-label="{t('fw.rule_on')}: {describe(r)}" />
                  </label>
                  <button class="btn sm ghost icon" onclick={() => openRule(r)} aria-label="{t('edit')}: {describe(r)}" title={t('edit')}><Pencil size={15} aria-hidden="true" /></button>
                  <button class="btn sm ghost icon" onclick={() => removeRule(r)} disabled={saving} aria-label="{t('delete')}: {describe(r)}" title={t('delete')}><Trash2 size={15} aria-hidden="true" /></button>
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
        <p class="panel-foot muted small">{t('fw.order_hint')}</p>
      {/if}
    </section>

    <section class="panel">
      <div class="panel-head">
        <h2>{t('fw.f2b')}</h2>
        {#if f2b && !f2b.active}
          <button class="btn sm primary" onclick={installF2B} disabled={installing}>
            {#if installing}<LoaderCircle size={15} class="spin" aria-hidden="true" />{/if}{f2b.installed ? t('fw.f2b_start') : t('fw.f2b_install')}
          </button>
        {:else if f2b?.config}
          <button class="btn sm" onclick={openF2B}><SlidersHorizontal size={15} aria-hidden="true" />{f2b.foreign ? t('fw.f2b_add_own') : t('fw.f2b_settings')}</button>
        {/if}
      </div>
      <div class="panel-body">
        <p class="muted">{t('fw.f2b_text')}</p>
        {#if f2b?.active}
          {@const own = f2b.jails.filter((j) => j.own)}
          {@const others = f2b.jails.filter((j) => !j.own)}
          {#if others.length}<h3 class="group">{t('fw.f2b_own')}</h3>{/if}
          {#each own as j (j.name)}{@render jail(j)}{:else}{#if others.length}<p class="small">{t('fw.f2b_own_off')}</p>{/if}{/each}
          {#if others.length}
            <h3 class="group">{t('fw.f2b_foreign')}</h3>
            <p class="muted small">{t('fw.f2b_foreign_hint')}</p>
            {#each others as j (j.name)}{@render jail(j)}{/each}
          {/if}
        {/if}
      </div>
    </section>
  {:else if !error}
    <p class="muted">{t('loading')}</p>
  {/if}
</div>

<Dialog open={!!f2bForm} onclose={() => (f2bForm = null)} title={f2b?.foreign ? t('fw.f2b_add_own') : t('fw.f2b_settings')}>
  {#if f2bForm}
    <form id="f2b-form" class="form" onsubmit={saveF2B}>
      {#if f2b.foreign || f2b.config.beside}<p class="muted">{t('fw.f2b_beside_intro')}</p>{/if}
      {#each jailIds as id}
        {@const j = f2bForm.jails[id]}
        {@const taken = f2b.taken.includes(id)}
        {@const off = taken || (id === 'mail' && !f2b.mail) || ((id === 'web404' || id === 'webscan') && !f2b.web)}
        <fieldset class="jailset" disabled={off}>
          <label class="check"><input type="checkbox" bind:checked={j.enabled} /><span><b>{t('fw.jail.' + id)}</b></span></label>
          <p class="muted small">{taken ? t('fw.f2b_taken') : off ? t('fw.jail_na.' + id) : t('fw.jail_text.' + id)}</p>
          {#if j.enabled && !off}
            <div class="grid3">
              <label class="field"><span>{t('fw.f2b_maxretry')}</span><input type="number" min="1" max="10000" bind:value={j.maxretry} required /></label>
              <label class="field"><span>{t('fw.f2b_findtime')}</span><input type="number" min="1" max="43200" bind:value={j.findtime} required /></label>
              <label class="field"><span>{t('fw.f2b_bantime')}</span><input type="number" min="1" max="525600" bind:value={j.bantime} required /></label>
            </div>
          {/if}
        </fieldset>
      {/each}
      <fieldset class="jailset" disabled={!f2b.web}>
        <label class="check"><input type="checkbox" bind:checked={f2bForm.flood.enabled} /><span><b>{t('fw.flood')}</b></span></label>
        <p class="muted small">{f2b.web ? t('fw.flood_text') : t('fw.jail_na.webscan')}</p>
        {#if f2bForm.flood.enabled && f2b.web}
          <div class="grid3">
            <label class="field"><span>{t('fw.flood_rate')}</span><input type="number" min="1" max="1000" bind:value={f2bForm.flood.rate} required /></label>
            <label class="field"><span>{t('fw.flood_burst')}</span><input type="number" min="1" max="10000" bind:value={f2bForm.flood.burst} required /></label>
            <label class="field"><span>{t('fw.flood_conns')}</span><input type="number" min="1" max="1000" bind:value={f2bForm.flood.conns} required /></label>
          </div>
        {/if}
      </fieldset>
      <label class="field">
        <span>{t('fw.f2b_ignore')}</span>
        <textarea rows="3" bind:value={f2bForm.ignore} spellcheck="false" placeholder="203.0.113.7&#10;10.0.0.0/8"></textarea>
        <span class="hint">{t('fw.f2b_ignore_hint', { ip: data.client_ip })}</span>
      </label>
      {#if f2bForm.error}<p class="error" role="alert">{f2bForm.error}</p>{/if}
    </form>
  {/if}
  {#snippet actions()}
    <button class="btn" onclick={() => (f2bForm = null)}>{t('cancel')}</button>
    <button class="btn primary" form="f2b-form" disabled={f2bForm?.saving}>{t('save')}</button>
  {/snippet}
</Dialog>

<Dialog open={!!rule} onclose={() => (rule = null)} title={rule?.id ? t('fw.rule_edit') : t('fw.rule_add')}>
  {#if rule}
    <form id="rule-form" class="form" onsubmit={saveRule}>
      <div class="seg" role="radiogroup" aria-label={t('fw.action')}>
        {#each ['allow', 'deny'] as a}<label class:on={rule.action === a} class={a}><input type="radio" bind:group={rule.action} value={a} />{t('fw.act.' + a)}</label>{/each}
      </div>
      <label class="field">
        <span>{t('fw.preset')}</span>
        <select value={presetIdx < 0 ? '' : String(presetIdx)} onchange={usePreset}>
          <option value="">{t('fw.preset_custom')}</option>
          {#each presets as p, i}<option value={i}>{p[0]}</option>{/each}
        </select>
      </label>
      <div class="grid2">
        <label class="field">
          <span>{t('fw.proto')}</span>
          <select bind:value={rule.proto}>
            <option value="tcp">TCP</option>
            <option value="udp">UDP</option>
            <option value="both">TCP + UDP</option>
            <option value="icmp">ICMP (ping)</option>
            <option value="any">{t('fw.proto.any')}</option>
          </select>
        </label>
        {#if rule.proto !== 'icmp' && rule.proto !== 'any'}
          <label class="field"><span>{t('fw.ports')}</span><input bind:value={rule.ports} placeholder={t('fw.ports_ph')} spellcheck="false" inputmode="numeric" /></label>
        {/if}
      </div>
      <label class="field">
        <span>{t('fw.source')}</span>
        <input bind:value={rule.source} placeholder={t('fw.source_ph')} spellcheck="false" autocapitalize="none" />
        <span class="hint">{t('fw.source_hint', { ip: data.client_ip })}</span>
      </label>
      <label class="field"><span>{t('fw.comment')}</span><input bind:value={rule.comment} maxlength="100" /></label>
      <label class="check"><input type="checkbox" bind:checked={rule.enabled} /><span>{t('fw.rule_on')}</span></label>
      {#if rule.error}<p class="error" role="alert">{rule.error}</p>{/if}
    </form>
  {/if}
  {#snippet actions()}
    <button class="btn" onclick={() => (rule = null)}>{t('cancel')}</button>
    <button class="btn primary" form="rule-form" disabled={saving}>{#if saving}<LoaderCircle size={15} class="spin" aria-hidden="true" />{/if}{t('save')}</button>
  {/snippet}
</Dialog>

<style>
  .state {
    padding: 1.2rem 1.3rem;
    display: grid;
    gap: 1rem;
  }
  .state-main {
    display: flex;
    align-items: center;
    gap: 1rem;
    color: var(--ink-3);
  }
  .state.on .state-main {
    color: var(--good-text);
  }
  .state-main div {
    flex: 1;
    color: var(--ink);
  }
  .state h2 {
    margin: 0;
    font-size: 1.15rem;
  }
  .state p {
    margin: 0.15rem 0 0;
  }
  .callout {
    margin: 0;
  }
  .sync {
    display: flex;
    gap: 0.8rem;
    align-items: center;
    justify-content: space-between;
    flex-wrap: wrap;
  }
  .policy {
    border: 0;
    padding: 0;
    margin: 0;
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 0.6rem;
  }
  .policy legend {
    font-weight: 500;
    font-size: 0.875rem;
    margin-bottom: 0.5rem;
  }
  .policy label {
    display: grid;
    grid-template-columns: auto 1fr;
    column-gap: 0.6rem;
    row-gap: 0.15rem;
    align-items: center;
    padding: 0.7rem 0.85rem;
    border: 1px solid var(--line);
    border-radius: 10px;
    cursor: pointer;
  }
  .policy label.on {
    border-color: var(--brand);
    box-shadow: inset 0 0 0 1px var(--brand);
  }
  .policy input {
    accent-color: var(--brand);
    width: 17px;
    height: 17px;
    min-height: 17px;
  }
  .policy .small {
    grid-column: 2;
  }
  .ssh {
    display: grid;
    gap: 0.7rem;
  }
  .ssh p {
    margin: 0;
  }
  .ssh .callout {
    display: grid;
    gap: 0.5rem;
  }
  .cmd {
    font-family: var(--mono, ui-monospace, monospace);
    background: var(--surface-2);
    padding: 0.35rem 0.6rem;
    border-radius: 6px;
    justify-self: start;
    overflow-wrap: anywhere;
  }
  .row {
    display: flex;
    gap: 0.6rem;
    flex-wrap: wrap;
  }
  .ssh-form {
    padding: 0;
    border: 0;
  }
  .ssh-form input {
    max-width: 10rem;
  }
  .quick {
    display: flex;
    gap: 0.5rem;
    padding: 0.8rem 1.1rem;
    border-bottom: 1px solid var(--line);
  }
  .quick input {
    flex: 1;
    max-width: 22rem;
  }
  tr.off td:not(.actions) {
    opacity: 0.5;
  }
  .ord {
    white-space: nowrap;
    width: 1%;
  }
  .act {
    display: inline-block;
    font-weight: 600;
    font-size: 0.85rem;
    padding: 0.1rem 0.5rem;
    border-radius: 6px;
  }
  .act.allow {
    color: var(--good-text);
    background: color-mix(in srgb, var(--good-text) 12%, transparent);
  }
  .act.deny {
    color: var(--crit-text);
    background: color-mix(in srgb, var(--crit-text) 12%, transparent);
  }
  .ports,
  .src {
    font-variant-numeric: tabular-nums;
    overflow-wrap: anywhere;
  }
  .actions {
    white-space: nowrap;
  }
  .switch {
    display: inline-flex;
    vertical-align: middle;
    margin-right: 0.3rem;
  }
  .switch input {
    appearance: none;
    width: 34px;
    height: 20px;
    min-height: 20px;
    border-radius: 999px;
    background: var(--line);
    position: relative;
    cursor: pointer;
    transition: background 0.15s;
    margin: 0;
    padding: 0;
    border: 0;
  }
  .switch input::after {
    content: '';
    position: absolute;
    top: 3px;
    left: 3px;
    width: 14px;
    height: 14px;
    border-radius: 50%;
    background: #fff;
    transition: transform 0.15s;
  }
  .switch input:checked {
    background: var(--brand);
  }
  .switch input:checked::after {
    transform: translateX(14px);
  }
  .switch input:focus-visible {
    outline: 2px solid var(--brand);
    outline-offset: 2px;
  }
  .panel-foot {
    margin: 0;
    padding: 0.7rem 1.1rem;
    border-top: 1px solid var(--line);
  }
  .jailset {
    border: 1px solid var(--line);
    border-radius: var(--r);
    padding: 0.6rem 0.75rem;
    margin: 0;
    display: grid;
    gap: 0.4rem;
    min-width: 0;
  }
  .jailset[disabled] {
    opacity: 0.6;
  }
  .jailset p {
    margin: 0;
  }
  .grid3 {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    gap: 0.5rem;
  }
  .grid3 :global(input) {
    width: 100%;
  }
  .jail {
    border-top: 1px solid var(--line);
    padding-top: 0.8rem;
    margin-top: 0.8rem;
  }
  .group {
    margin: 1.2rem 0 0.4rem;
    font-size: 1rem;
  }
  .jail h4 {
    margin: 0;
    font-size: 1rem;
  }
  .jail p {
    margin: 0.2rem 0 0.4rem;
  }
  .banned {
    list-style: none;
    padding: 0;
    margin: 0;
    display: grid;
    gap: 0.2rem;
  }
  .banned li {
    display: flex;
    align-items: center;
    gap: 0.8rem;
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
  .seg {
    display: inline-flex;
    border: 1px solid var(--line);
    border-radius: 10px;
    padding: 3px;
    gap: 3px;
    justify-self: start;
  }
  .seg label {
    padding: 0.35rem 0.9rem;
    border-radius: 7px;
    cursor: pointer;
    font-weight: 500;
    color: var(--ink-2);
  }
  .seg label.on.allow {
    background: var(--good-text);
    color: #fff;
  }
  .seg label.on.deny {
    background: var(--crit-text);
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
  :global(.spin) {
    animation: spin 1s linear infinite;
  }
  @keyframes spin {
    to {
      transform: rotate(360deg);
    }
  }
  @media (max-width: 720px) {
    .policy,
    .grid2 {
      grid-template-columns: minmax(0, 1fr);
    }
    .state-main {
      flex-wrap: wrap;
    }
    .state-main div {
      flex-basis: calc(100% - 3rem);
    }
    .state-main .btn {
      margin-left: calc(28px + 1rem);
    }
    .quick input {
      max-width: none;
      min-width: 0;
    }
  }
</style>
