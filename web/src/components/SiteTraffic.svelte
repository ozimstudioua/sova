<script>
  // What the site sent and received: this month, the last days, past months.
  import { api } from '../lib/api.js';
  import { t, i18n, errorText } from '../lib/i18n.svelte.js';
  import { bytes } from '../lib/format.js';
  let { site } = $props();

  let data = $state(null);
  let error = $state(null);
  $effect(() => {
    api.get(`/sites/${site.id}/traffic`).then((d) => ((data = d), (error = null))).catch((e) => (error = e));
  });

  const loc = $derived(i18n.lang === 'uk' ? 'uk-UA' : 'en-GB');
  const date = (k, o) => new Date(k + (k.length === 7 ? '-01' : '') + 'T12:00:00').toLocaleDateString(loc, o);
  const month = $derived(data?.months.find((m) => m.key === data.today.slice(0, 7)) || { out: 0, in: 0, hits: 0 });
  // Days without visits are days too.
  const days = $derived.by(() => {
    if (!data) return [];
    const by = Object.fromEntries(data.days.map((d) => [d.key, d]));
    const list = [];
    const at = new Date(data.today + 'T12:00:00Z');
    for (let i = 30; i >= 0; i--) {
      const k = new Date(at.getTime() - i * 86400000).toISOString().slice(0, 10);
      list.push(by[k] || { key: k, out: 0, in: 0, hits: 0 });
    }
    return list;
  });
  const top = $derived(Math.max(1, ...days.map((d) => d.out)));
</script>

{#if error}
  <div class="callout crit" role="alert">{errorText(error)}</div>
{:else if data}
  <section class="panel">
    <div class="panel-head"><h2>{t('traffic.title')}</h2></div>
    <div class="panel-body body">
      <dl>
        <div><dt>{t('traffic.out')}</dt><dd>{bytes(month.out)}</dd></div>
        <div><dt>{t('traffic.in')}</dt><dd>{bytes(month.in)}</dd></div>
        <div><dt>{t('traffic.hits')}</dt><dd>{month.hits.toLocaleString(loc)}</dd></div>
      </dl>
      <div>
        <h3>{t('traffic.days')}</h3>
        <div class="bars" role="img" aria-label="{t('traffic.days')}: {t('traffic.most', { n: bytes(top > 1 ? top : 0) })}">
          {#each days as d (d.key)}
            <span title="{date(d.key, { day: 'numeric', month: 'long' })}: {bytes(d.out)}, {t('traffic.hits').toLowerCase()}: {d.hits.toLocaleString(loc)}"><i style:height="{(d.out / top) * 100}%"></i></span>
          {/each}
        </div>
        <p class="ends muted small"><span>{date(days[0].key, { day: 'numeric', month: 'short' })}</span><span>{t('traffic.most', { n: bytes(top > 1 ? top : 0) })}</span><span>{t('traffic.today')}</span></p>
      </div>
      <p class="muted small">{t('traffic.hint')}</p>
    </div>
  </section>
  {#if data.months.length}
    <section class="panel">
      <table class="table">
        <thead><tr><th>{t('traffic.month')}</th><th class="num">{t('traffic.out')}</th><th class="num">{t('traffic.in')}</th><th class="num">{t('traffic.hits')}</th></tr></thead>
        <tbody>
          {#each [...data.months].reverse() as m (m.key)}
            <tr>
              <td>{date(m.key, { month: 'long', year: 'numeric' })}</td>
              <td class="num" data-label={t('traffic.out')}>{bytes(m.out)}</td>
              <td class="num" data-label={t('traffic.in')}>{bytes(m.in)}</td>
              <td class="num" data-label={t('traffic.hits')}>{m.hits.toLocaleString(loc)}</td>
            </tr>
          {/each}
        </tbody>
      </table>
    </section>
  {/if}
{:else}
  <p class="muted">{t('loading')}</p>
{/if}

<style>
  .body {
    display: grid;
    gap: 1.2rem;
  }
  dl {
    display: flex;
    flex-wrap: wrap;
    gap: 0.8rem 2.5rem;
    margin: 0;
  }
  dt {
    color: var(--ink-2);
    font-size: 0.8125rem;
  }
  dd {
    margin: 0;
    font-size: 1.35rem;
    font-weight: 600;
  }
  h3 {
    margin: 0 0 0.6rem;
    font-size: 0.9375rem;
  }
  .bars {
    display: flex;
    align-items: flex-end;
    gap: 2px;
    height: 130px;
    border-bottom: 1px solid var(--grid);
  }
  .bars span {
    flex: 1;
    height: 100%;
    display: flex;
    align-items: flex-end;
  }
  .bars i {
    width: 100%;
    min-height: 1px;
    border-radius: 3px 3px 0 0;
    background: var(--brand);
  }
  .bars span:hover i {
    opacity: 0.7;
  }
  .ends {
    display: flex;
    justify-content: space-between;
    margin: 0.35rem 0 0;
  }
  p {
    margin: 0;
  }
  .num {
    text-align: right;
  }
</style>
