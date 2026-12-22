<script>
  // How much space copies take and how much is left, for each storage.
  import { TriangleAlert, ChevronDown } from '@lucide/svelte';
  import CloudLogo from './CloudLogo.svelte';
  import Chart from './Chart.svelte';
  import { t } from '../lib/i18n.svelte.js';
  import { bytes, dateTime } from '../lib/format.js';
  import { daysLeft, parts, level } from '../lib/space.js';

  let { storages } = $props();
  let open = $state(0);
  const known = $derived(storages.filter((s) => s.space && (s.space.total || s.space.used)));

  const history = (sp) => {
    const d = sp.days.filter((x) => x.total);
    return { ts: d.map((x) => x.day * 86400), used: d.map((x) => x.used), other: d.map((x) => Math.max(0, x.total - x.free - x.used)) };
  };
  const whose = (u) => (u.kind === 'clients' ? t('bk.space.clients') : u.kind === 'old' ? t('bk.space.old') : u.plan);
  const stale = (sp) => sp.total && sp.at && Date.now() / 1000 - sp.at > 86400;
</script>

{#if known.length}
  <section class="panel">
    <div class="panel-head"><h2>{t('bk.space.title')}</h2></div>
    <ul>
      {#each known as s (s.id)}
        {@const sp = s.space}
        {@const p = parts(sp)}
        {@const lv = level(sp)}
        {@const left = daysLeft(sp)}
        <li>
          <button class="head" onclick={() => (open = open === s.id ? 0 : s.id)} aria-expanded={open === s.id}>
            <CloudLogo type={s.type} size={18} />
            <strong class="name">{s.name}</strong>
            <span class="free {lv}">{#if lv}<TriangleAlert size={15} aria-hidden="true" />{/if}{sp.total ? t('bk.space.free', { f: bytes(sp.free), t: bytes(sp.total) }) : t('bk.space.used', { n: bytes(sp.used) })}</span>
            <ChevronDown size={16} aria-hidden="true" class={open === s.id ? 'chev rot' : 'chev'} />
          </button>
          {#if p}
            <div class="bar" role="img" aria-label={t('bk.space.bar', { u: bytes(p.used), o: bytes(p.other), f: bytes(sp.free) })}>
              <span class="u" style:width="{p.usedPct}%"></span><span class="o" style:width="{p.otherPct}%"></span>
            </div>
            <div class="keys small">
              <span><i class="u"></i>{t('bk.space.copies')} <strong>{bytes(sp.used)}</strong></span>
              <span><i class="o"></i>{t('bk.space.other')} <strong>{bytes(p.other)}</strong></span>
              <span><i class="f"></i>{t('bk.space.left')} <strong>{bytes(sp.free)}</strong></span>
            </div>
          {:else}
            <p class="muted small nom">{t('bk.space.unknown')}</p>
          {/if}
          {#if lv}<p class="small nom {lv}">{t('bk.space.low')}</p>{/if}
          {#if left !== null}<p class="small nom">{t('bk.space.days', { n: left })}</p>{/if}
          {#if stale(sp)}<p class="muted small nom">{t('bk.space.stale', { d: dateTime(sp.at) })}</p>{/if}
          {#if open === s.id}
            <div class="more">
              {#if sp.by.length}
                <table class="mini">
                  <thead><tr><th>{t('bk.space.whose')}</th><th class="r">{t('bk.space.takes')}</th></tr></thead>
                  <tbody>
                    {#each sp.by as u}
                      <tr><td>{whose(u)}</td><td class="r num">{bytes(u.size)}</td></tr>
                    {/each}
                  </tbody>
                </table>
              {:else}<p class="muted small nom">{t('bk.no_copies')}</p>{/if}
              {#if history(sp).ts.length > 1}
                <Chart title={t('bk.space.history')} data={history(sp)} spanSec={90 * 86400} yMax={sp.total} stacked height={150} format={(v) => bytes(v)}
                  series={[{ key: 'used', label: t('bk.space.copies'), color: '--s1' }, { key: 'other', label: t('bk.space.other'), color: '--ink-3' }]} />
              {:else if sp.total}<p class="muted small nom">{t('bk.space.soon')}</p>{/if}
            </div>
          {/if}
        </li>
      {/each}
    </ul>
  </section>
{/if}

<style>
  ul {
    list-style: none;
    margin: 0;
    padding: 0;
  }
  li {
    display: grid;
    gap: 0.5rem;
    padding: 0.85rem 1.1rem;
  }
  li + li {
    border-top: 1px solid var(--line);
  }
  .head {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    width: 100%;
    padding: 0;
    border: 0;
    background: none;
    color: inherit;
    font: inherit;
    text-align: left;
    cursor: pointer;
  }
  .name {
    flex: 1 1 6rem;
    min-width: 0;
    overflow-wrap: anywhere;
  }
  .free {
    text-align: right;
    display: inline-flex;
    align-items: center;
    gap: 0.35rem;
  }
  .warn {
    color: var(--warn-text);
  }
  .crit {
    color: var(--crit-text);
  }
  .head :global(.chev) {
    color: var(--ink-3);
    transition: transform 0.15s;
  }
  .head :global(.rot) {
    transform: rotate(180deg);
  }
  .bar {
    display: flex;
    gap: 2px;
    height: 12px;
    border-radius: 6px;
    background: var(--grid);
    overflow: hidden;
  }
  .u {
    background: var(--s1);
  }
  .o {
    background: var(--ink-3);
  }
  .f {
    background: var(--grid);
  }
  .keys {
    display: flex;
    flex-wrap: wrap;
    gap: 0.3rem 1.2rem;
  }
  .keys i {
    display: inline-block;
    width: 10px;
    height: 10px;
    margin-right: 0.4rem;
    border-radius: 3px;
  }
  .nom {
    margin: 0;
  }
  .more {
    display: grid;
    gap: 1rem;
    padding-top: 0.4rem;
  }
  .mini {
    width: 100%;
    border-collapse: collapse;
    font-size: 0.875rem;
  }
  .mini th {
    font-weight: 500;
    color: var(--ink-3);
    text-align: left;
  }
  .mini th,
  .mini td {
    padding: 0.35rem 0;
    border-bottom: 1px solid var(--line);
    overflow-wrap: anywhere;
  }
  .mini .r {
    text-align: right;
    white-space: nowrap;
  }
</style>
