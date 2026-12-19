<script>
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { link } from '../lib/router.svelte.js';

  let data = $state(null);
  let error = $state(null);
  let busy = $state(false);
  let only = $state(false);

  async function load() {
    busy = true;
    try {
      data = await api.get('/site-dns');
      error = null;
    } catch (e) {
      error = e;
    } finally {
      busy = false;
    }
  }
  load();

  const order = { external: 0, cloudflare: 1, none: 2, unknown: 3, here: 4 };

  // Domains with the same name servers are changed in one place.
  const groups = $derived.by(() => {
    const out = new Map();
    for (const d of data?.domains || []) {
      if (only && d.state === 'here') continue;
      const key = d.dns + ' ' + d.ns.join(' ');
      if (!out.has(key)) {
        const ns = d.ns.map((name) => ({ name, ips: data.servers.find((s) => s.name === name)?.ips || [] }));
        out.set(key, { key, dns: d.dns, ns, names: [] });
      }
      out.get(key).names.push(d);
    }
    return [...out.values()].sort((a, b) => order[a.dns] - order[b.dns] || b.names.length - a.names.length);
  });
  const hint = (d) => (d.dns === 'here' ? (d.local ? '' : 'sdns.zone_missing') : d.local ? 'sdns.zone_unused' : '');
</script>

<p class="muted">{t('sdns.intro')}</p>
<div class="bar">
  <span class="small">{t('sdns.server')} <code>{[data?.ip4, data?.ip6].filter(Boolean).join(', ') || '—'}</code></span>
  <label class="small"><input type="checkbox" bind:checked={only} /> {t('sdns.pending')}</label>
  <button class="btn sm" onclick={load} disabled={busy}>{t('sdns.check')}</button>
</div>

{#if error}<div class="callout crit" role="alert">{errorText(error)}</div>{/if}
{#if busy}<p class="muted" role="status">{t('sdns.checking')}</p>{/if}
{#if data && only && !groups.length}<div class="panel panel-body muted">{t('sdns.done')}</div>{/if}

{#each groups as g (g.key)}
  <section class="panel group">
    <header>
      {#if g.ns.length}
        <h2>{#each g.ns as n (n.name)}<span class="ns"><code>{n.name}</code> <span class="muted small">{n.ips.join(', ') || '—'}</span></span>{/each}</h2>
      {:else}
        <h2>{t(g.dns === 'none' ? 'sdns.none' : 'sdns.unknown')}</h2>
      {/if}
      <p class="small">{t('sdns.g.' + g.dns)}</p>
    </header>
    <table class="table">
      <tbody>
        {#each g.names as d (d.name)}
          <tr>
            <td>
              <a href="/sites/{d.site_id}" use:link>{d.name}</a>
              {#if d.cname}<div class="muted small">CNAME → {d.cname}</div>{/if}
              {#if hint(d)}<div class="muted small">{t(hint(d))}</div>{/if}
              {#if d.state === 'cloudflare'}<div class="muted small">{t('sdns.proxy_hint')}</div>{/if}
            </td>
            <td class="ips mono small">{d.ips.join(', ') || '—'}</td>
            <td class="state"><span class="st {d.state}">{t('sdns.st.' + d.state)}</span></td>
          </tr>
        {/each}
      </tbody>
    </table>
  </section>
{/each}

<style>
  .bar {
    display: flex;
    flex-wrap: wrap;
    gap: 16px;
    align-items: center;
    margin-bottom: 16px;
  }
  .bar button {
    margin-left: auto;
  }
  .group {
    margin-bottom: 16px;
  }
  header {
    padding: 14px 16px 6px;
  }
  h2 {
    font-size: 1rem;
    margin: 0 0 6px;
    display: flex;
    flex-wrap: wrap;
    gap: 4px 20px;
    overflow-wrap: anywhere;
  }
  header p {
    margin: 0;
  }
  td {
    overflow-wrap: anywhere;
  }
  .ips {
    width: 34%;
  }
  .state {
    width: 1%;
    white-space: nowrap;
  }
  .st {
    font-weight: 500;
    color: var(--ink-3);
  }
  .st.here {
    color: var(--good-text);
  }
  .st.elsewhere {
    color: var(--warn-text);
  }
  .st.none {
    color: var(--crit-text);
  }
</style>
