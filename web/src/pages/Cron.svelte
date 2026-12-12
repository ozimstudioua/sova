<script>
  import { Plus, Play, Pencil, Trash2, Clock, LoaderCircle } from '@lucide/svelte';
  import Dialog from '../components/Dialog.svelte';
  import { confirmAction } from '../components/Confirm.svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import { relative } from '../lib/format.js';

  let data = $state(null);
  let error = $state(null);
  async function load() {
    try {
      data = await api.get('/cron');
      error = null;
    } catch (e) {
      error = e;
    }
  }
  load();

  const presets = [
    ['*/5 * * * *', 'every5'],
    ['0 * * * *', 'hourly'],
    ['0 3 * * *', 'daily'],
    ['0 4 * * 1', 'weekly'],
    ['0 5 1 * *', 'monthly'],
    ['@reboot', 'reboot'],
  ];
  const presetKey = (s) => presets.find(([p]) => p === s)?.[1];

  // A readable line for common schedules; the raw expression is always shown too.
  function describe(s) {
    const k = presetKey(s);
    if (k) return t('cron.preset.' + k);
    const f = s.split(' ');
    if (f.length === 5 && /^\d+$/.test(f[0]) && /^\d+$/.test(f[1]) && f[2] === '*' && f[3] === '*' && f[4] === '*') {
      return t('cron.daily_at', { time: `${f[1].padStart(2, '0')}:${f[0].padStart(2, '0')}` });
    }
    if (f.length === 5 && /^\*\/\d+$/.test(f[0]) && f.slice(1).every((x) => x === '*')) return t('cron.every_n', { n: f[0].slice(2) });
    return '';
  }

  // ---- editor ----
  let ed = $state(null);
  function openEditor(j) {
    const sched = j?.schedule || '0 3 * * *';
    ed = {
      id: j?.id || 0,
      owner: j?.owner || data.owners[0]?.name || '',
      preset: presetKey(sched) ? sched : 'custom',
      custom: sched,
      command: j?.command || '',
      comment: j?.comment || '',
      enabled: j ? j.enabled : true,
      error: '',
      busy: false,
    };
  }
  const schedule = $derived(ed ? (ed.preset === 'custom' ? ed.custom.trim() : ed.preset) : '');
  async function save(e) {
    e.preventDefault();
    ed.busy = true;
    ed.error = '';
    const body = { schedule, command: ed.command.trim(), comment: ed.comment.trim(), enabled: ed.enabled };
    try {
      if (ed.id) await api.patch('/cron/' + ed.id, body);
      else await api.post('/cron', { ...body, owner: ed.owner });
      ed = null;
      toast(t('saved'));
      load();
    } catch (err) {
      ed.error = errorText(err);
      ed.busy = false;
    }
  }
  async function toggle(j) {
    try {
      await api.patch('/cron/' + j.id, { enabled: !j.enabled });
      load();
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }
  async function remove(j) {
    if (!(await confirmAction(t('cron.delete_confirm', { c: j.command }), t('delete'), true))) return;
    try {
      await api.del('/cron/' + j.id);
      load();
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }

  let running = $state(0);
  let result = $state(null);
  async function runNow(j) {
    running = j.id;
    try {
      result = { job: j, ...(await api.post(`/cron/${j.id}/run`)) };
      load();
    } catch (err) {
      toast(errorText(err), 'error');
    } finally {
      running = 0;
    }
  }
</script>

<div class="page">
  <div class="page-head">
    <p>{t('cron.intro')}</p>
    {#if data?.owners.length}
      <button class="btn primary" onclick={() => openEditor(null)}><Plus size={17} aria-hidden="true" />{t('cron.create')}</button>
    {/if}
  </div>

  {#if error}<div class="callout crit" role="alert">{errorText(error)}</div>{/if}

  {#if data}
    {#if !data.owners.length}
      <div class="panel panel-body muted">{t('files.no_owners')}</div>
    {:else if !data.jobs.length}
      <div class="panel panel-body empty"><Clock size={26} aria-hidden="true" /><p>{t('cron.empty')}</p></div>
    {:else}
      <div class="panel">
        <table class="table">
          <thead>
            <tr>
              <th>{t('cron.col.schedule')}</th>
              <th>{t('cron.col.command')}</th>
              <th>{t('files.owner')}</th>
              <th>{t('cron.col.last')}</th>
              <th><span class="sr-only">{t('edit')}</span></th>
            </tr>
          </thead>
          <tbody>
            {#each data.jobs as j (j.id)}
              <tr class:off={!j.enabled}>
                <td>
                  <code class="sched">{j.schedule}</code>
                  {#if describe(j.schedule)}<span class="muted small block">{describe(j.schedule)}</span>{/if}
                </td>
                <td data-label={t('cron.col.command')}>
                  <code class="cmd">{j.command}</code>
                  {#if j.comment}<span class="muted small block">{j.comment}</span>{/if}
                </td>
                <td data-label={t('files.owner')}>{j.owner}</td>
                <td data-label={t('cron.col.last')} class="small">
                  {#if j.last_run_at}
                    <span class={j.last_exit === 0 ? 'ok' : 'bad'}>{j.last_exit === 0 ? t('cron.ok') : t('cron.exit', { c: j.last_exit })}</span>
                    <span class="muted">{relative(j.last_run_at)}</span>
                  {:else}<span class="muted">—</span>{/if}
                </td>
                <td class="actions">
                  <label class="switch" title={j.enabled ? t('cron.enabled') : t('cron.disabled')}>
                    <input type="checkbox" checked={j.enabled} onchange={() => toggle(j)} aria-label="{t('cron.enabled')}: {j.command}" />
                    <span aria-hidden="true"></span>
                  </label>
                  <button class="btn sm ghost icon" onclick={() => runNow(j)} disabled={running === j.id} aria-label="{t('cron.run')}: {j.command}" title={t('cron.run')}>
                    {#if running === j.id}<LoaderCircle size={15} class="spin" aria-hidden="true" />{:else}<Play size={15} aria-hidden="true" />{/if}
                  </button>
                  <button class="btn sm ghost icon" onclick={() => openEditor(j)} aria-label="{t('edit')}: {j.command}" title={t('edit')}><Pencil size={15} aria-hidden="true" /></button>
                  <button class="btn sm ghost icon" onclick={() => remove(j)} aria-label="{t('delete')}: {j.command}" title={t('delete')}><Trash2 size={15} aria-hidden="true" /></button>
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    {/if}
  {:else if !error}
    <p class="muted">{t('loading')}</p>
  {/if}
</div>

<Dialog open={!!ed} onclose={() => (ed = null)} title={ed?.id ? t('cron.edit') : t('cron.create')}>
  {#if ed}
    <form id="cron-form" class="form" onsubmit={save}>
      {#if !ed.id && data.owners.length > 1}
        <label class="field">
          <span>{t('files.owner')}</span>
          <select bind:value={ed.owner}>
            {#each data.owners as o}<option value={o.name}>{o.name}{o.sites.length ? ` — ${o.sites[0]}` : ''}</option>{/each}
          </select>
        </label>
      {/if}
      <label class="field">
        <span>{t('cron.col.schedule')}</span>
        <select bind:value={ed.preset}>
          {#each presets as [p, k]}<option value={p}>{t('cron.preset.' + k)}</option>{/each}
          <option value="custom">{t('cron.custom')}</option>
        </select>
      </label>
      {#if ed.preset === 'custom'}
        <label class="field">
          <span>{t('cron.expression')}</span>
          <input bind:value={ed.custom} required spellcheck="false" autocapitalize="none" placeholder="*/10 * * * *" class="mono" />
          <span class="hint">{t('cron.expression_hint')}</span>
        </label>
      {/if}
      <label class="field">
        <span>{t('cron.col.command')}</span>
        <textarea rows="2" bind:value={ed.command} required spellcheck="false" autocapitalize="none" class="mono" placeholder="php /var/www/{ed.owner}/data/www/site/cron.php"></textarea>
        <span class="hint">{t('cron.command_hint')}</span>
      </label>
      <label class="field">
        <span>{t('db.comment')}</span>
        <input bind:value={ed.comment} maxlength="200" />
      </label>
      <label class="check"><input type="checkbox" bind:checked={ed.enabled} /><span>{t('cron.enabled')}</span></label>
      {#if ed.error}<p class="error" role="alert">{ed.error}</p>{/if}
    </form>
  {/if}
  {#snippet actions()}
    <button class="btn" onclick={() => (ed = null)}>{t('cancel')}</button>
    <button class="btn primary" form="cron-form" disabled={ed?.busy}>{t('save')}</button>
  {/snippet}
</Dialog>

<Dialog open={!!result} onclose={() => (result = null)} title={t('cron.run_result')}>
  {#if result}
    <p class="small">
      <span class={result.exit_code === 0 ? 'ok' : 'bad'}>
        {result.timed_out ? t('cron.timed_out') : result.exit_code === 0 ? t('cron.ok') : t('cron.exit', { c: result.exit_code })}
      </span>
      <span class="muted">· {(result.ms / 1000).toFixed(1)} s</span>
    </p>
    <pre class="out">{result.output || t('cron.no_output')}</pre>
  {/if}
  {#snippet actions()}
    <button class="btn primary" onclick={() => (result = null)}>{t('close')}</button>
  {/snippet}
</Dialog>

<style>
  .block {
    display: block;
  }
  code,
  .mono,
  .out {
    font-family: ui-monospace, 'SF Mono', Menlo, Consolas, monospace;
    font-size: 0.8125rem;
  }
  .cmd {
    overflow-wrap: anywhere;
  }
  .sched {
    font-weight: 600;
    white-space: nowrap;
  }
  tr.off td:not(.actions) {
    opacity: 0.55;
  }
  .ok {
    color: var(--good-text);
    font-weight: 500;
  }
  .bad {
    color: var(--crit-text);
    font-weight: 500;
  }
  .empty {
    display: flex;
    gap: 0.8rem;
    align-items: center;
    color: var(--ink-2);
  }
  .actions {
    white-space: nowrap;
  }
  .switch {
    position: relative;
    display: inline-block;
    width: 34px;
    height: 20px;
    vertical-align: middle;
    margin-right: 0.3rem;
    cursor: pointer;
  }
  .switch input {
    position: absolute;
    opacity: 0;
    inset: 0;
    margin: 0;
    cursor: pointer;
  }
  .switch span {
    position: absolute;
    inset: 0;
    border-radius: 999px;
    background: var(--line);
    transition: background 0.15s;
  }
  .switch span::after {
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
  .switch input:checked + span {
    background: var(--brand);
  }
  .switch input:checked + span::after {
    transform: translateX(14px);
  }
  .switch input:focus-visible + span {
    outline: 2px solid var(--brand);
    outline-offset: 2px;
  }
  .form {
    display: grid;
    gap: 1rem;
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
  .out {
    margin: 0;
    max-height: 50vh;
    overflow: auto;
    padding: 0.8rem;
    border-radius: 8px;
    background: var(--surface-2);
    white-space: pre-wrap;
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
</style>
