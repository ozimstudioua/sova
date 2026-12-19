<script>
  // Process manager and php.ini directives of a site. Empty means PHP's default.
  import { Plus, X } from '@lucide/svelte';
  import { t } from '../lib/i18n.svelte.js';

  let { value = $bindable(), admin = false, uploadMax = '' } = $props();

  const known = [
    { k: 'post_max_size', type: 'size' },
    { k: 'max_input_vars', type: 'int', ph: '1000' },
    { k: 'max_input_time', type: 'int', ph: '60' },
    { k: 'max_file_uploads', type: 'int', ph: '20' },
    { k: 'default_socket_timeout', type: 'int', ph: '60' },
    { k: 'session.gc_maxlifetime', type: 'int', ph: '1440' },
    { k: 'date.timezone', type: 'tz' },
    { k: 'error_reporting', type: 'select', options: ['E_ALL', 'E_ALL & ~E_DEPRECATED & ~E_STRICT', 'E_ALL & ~E_NOTICE & ~E_DEPRECATED & ~E_STRICT', 'E_ERROR | E_WARNING | E_PARSE'] },
    { k: 'output_buffering', type: 'text', ph: '4096' },
    { k: 'short_open_tag', type: 'bool' },
    { k: 'opcache.enable', type: 'bool' },
    { k: 'opcache.revalidate_freq', type: 'int', ph: '2' },
    { k: 'allow_url_fopen', type: 'bool', admin: true },
    { k: 'disable_functions', type: 'text', admin: true, ph: 'exec,passthru,shell_exec,system,proc_open,popen' },
    // Set by its own field on the PHP tab (the page encoding), kept here.
    { k: 'default_charset', hidden: true },
  ];
  const knownKeys = new Set(known.map((d) => d.k));
  const zones = (() => {
    try {
      return Intl.supportedValuesOf('timeZone');
    } catch {
      return ['UTC', 'Europe/Kyiv'];
    }
  })();

  // Custom directives as editable rows (admin); others are shown read-only.
  let custom = $state(
    Object.entries(value.ini || {})
      .filter(([k]) => !knownKeys.has(k))
      .map(([k, v]) => ({ k, v }))
  );
  $effect(() => {
    const ini = {};
    for (const d of known) {
      const v = (value.ini?.[d.k] ?? '').toString().trim();
      if (v !== '') ini[d.k] = v;
    }
    for (const r of custom) {
      const k = r.k.trim().toLowerCase();
      if (k && !knownKeys.has(k)) ini[k] = r.v.trim();
    }
    if (JSON.stringify(ini) !== JSON.stringify(value.ini)) value.ini = ini;
  });
  function setIni(k, v) {
    value.ini = { ...value.ini, [k]: v };
  }
</script>

<fieldset class="group">
  <legend>{t('php.x.pm_title')}</legend>
  <div class="grid3">
    <label class="field">
      <span>{t('php.x.pm')}</span>
      <select bind:value={value.pm}>
        <option value="">ondemand</option>
        <option value="dynamic">dynamic</option>
        <option value="static">static</option>
      </select>
    </label>
    <label class="field">
      <span>pm.max_requests</span>
      <input type="number" min="0" max="100000" placeholder="1000" bind:value={value.max_requests} />
    </label>
    {#if !value.pm || value.pm === 'ondemand'}
      <label class="field">
        <span>{t('php.x.idle')}</span>
        <input type="number" min="0" max="3600" placeholder="30" bind:value={value.idle_timeout} />
      </label>
    {/if}
  </div>
  <p class="hint muted small">{t('php.x.pm_hint.' + (value.pm || 'ondemand'))}</p>
</fieldset>

<fieldset class="group">
  <legend>{t('php.x.legacy_title')}</legend>
  <label class="check">
    <input type="checkbox" bind:checked={value.legacy} />
    <span>{t('php.x.legacy')}</span>
  </label>
  <p class="muted small">{t('php.x.legacy_hint')}</p>
</fieldset>

<fieldset class="group">
  <legend>{t('php.x.ini_title')}</legend>
  <p class="hint muted small">{t('php.x.ini_hint')}</p>
  <div class="ini">
    {#each known.filter((d) => !d.hidden) as d}
      {@const locked = d.admin && !admin}
      <label class="row">
        <code>{d.k}</code>
        {#if d.type === 'bool'}
          <select value={value.ini?.[d.k] ?? ''} onchange={(e) => setIni(d.k, e.currentTarget.value)} disabled={locked}>
            <option value="">{t('php.x.default')}</option>
            <option value="On">On</option>
            <option value="Off">Off</option>
          </select>
        {:else if d.type === 'select'}
          <select value={value.ini?.[d.k] ?? ''} onchange={(e) => setIni(d.k, e.currentTarget.value)} disabled={locked}>
            <option value="">{t('php.x.default')}</option>
            {#each d.options as o}<option value={o}>{o}</option>{/each}
          </select>
        {:else if d.type === 'tz'}
          <select value={value.ini?.[d.k] ?? ''} onchange={(e) => setIni(d.k, e.currentTarget.value)} disabled={locked}>
            <option value="">{t('php.x.default')}</option>
            {#each zones as z}<option value={z}>{z}</option>{/each}
          </select>
        {:else}
          <input
            value={value.ini?.[d.k] ?? ''}
            oninput={(e) => setIni(d.k, e.currentTarget.value)}
            disabled={locked}
            inputmode={d.type === 'int' ? 'numeric' : undefined}
            placeholder={d.type === 'size' ? uploadMax : d.ph || t('php.x.default')}
            spellcheck="false"
            autocapitalize="none"
          />
        {/if}
      </label>
    {/each}
  </div>
</fieldset>

<fieldset class="group">
  <legend>{t('php.x.custom_title')}</legend>
  {#if admin}
    <p class="hint muted small">{t('php.x.custom_hint')}</p>
    {#each custom as r, i}
      <div class="crow">
        <input bind:value={r.k} placeholder="mbstring.language" aria-label={t('php.x.directive')} spellcheck="false" autocapitalize="none" />
        <input bind:value={r.v} placeholder={t('php.x.value')} aria-label={t('php.x.value')} spellcheck="false" autocapitalize="none" />
        <button type="button" class="btn ghost icon sm" onclick={() => custom.splice(i, 1)} aria-label={t('delete')}><X size={15} aria-hidden="true" /></button>
      </div>
    {/each}
    <div><button type="button" class="btn sm" onclick={() => custom.push({ k: '', v: '' })}><Plus size={15} aria-hidden="true" />{t('php.x.add')}</button></div>
  {:else if custom.length}
    <p class="hint muted small">{t('php.x.custom_ro')}</p>
    <ul class="ro">{#each custom as r}<li><code>{r.k} = {r.v}</code></li>{/each}</ul>
  {:else}
    <p class="hint muted small">{t('php.x.custom_none')}</p>
  {/if}
</fieldset>

<style>
  .group {
    border: 1px solid var(--line);
    border-radius: var(--r-md, 10px);
    margin: 0;
    padding: 0.8rem 1rem 1rem;
    display: grid;
    gap: 0.7rem;
    min-width: 0;
  }
  legend {
    font-weight: 600;
    padding: 0 0.35rem;
  }
  .grid3 {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    gap: 1rem;
  }
  .ini {
    display: grid;
    gap: 0.4rem;
  }
  .row {
    display: grid;
    grid-template-columns: minmax(0, 15rem) minmax(0, 1fr);
    gap: 0.75rem;
    align-items: center;
  }
  .row code,
  .ro code {
    font-size: 0.8125rem;
    overflow-wrap: anywhere;
  }
  .crow {
    display: grid;
    grid-template-columns: minmax(0, 1fr) minmax(0, 1fr) auto;
    gap: 0.4rem;
    align-items: center;
  }
  .ro {
    margin: 0;
    padding-left: 1.1rem;
  }
  @media (max-width: 600px) {
    .grid3,
    .row {
      grid-template-columns: minmax(0, 1fr);
    }
    .row {
      gap: 0.2rem;
    }
  }
</style>
