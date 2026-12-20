<script>
  // Money in a period: totals, months as bars against the year before,
  // where the money came from, and CSV files for the accountant. Sums in
  // different currencies are shown apart, never added.
  import { Download, LoaderCircle } from '@lucide/svelte';
  import { api } from '../lib/api.js';
  import { t, errorText, i18n } from '../lib/i18n.svelte.js';
  import { dateTime } from '../lib/format.js';

  let { endpoint, shops = null, shop = $bindable('all') } = $props();

  const pad = (n) => String(n).padStart(2, '0');
  const day = (d) => `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;
  function range(p) {
    const n = new Date();
    const y = n.getFullYear();
    const m = n.getMonth();
    switch (p) {
      case 'month':
        return [new Date(y, m, 1), n];
      case 'last':
        return [new Date(y, m - 1, 1), new Date(y, m, 0)];
      case 'quarter':
        return [new Date(y, m - (m % 3), 1), n];
      case 'year':
        return [new Date(y, 0, 1), n];
      case 'lastyear':
        return [new Date(y - 1, 0, 1), new Date(y - 1, 11, 31)];
      default:
        return [new Date(y, m - 11, 1), n];
    }
  }
  let period = $state('12');
  let from = $state(day(range('12')[0]));
  let to = $state(day(range('12')[1]));
  function pick(p) {
    period = p;
    if (p !== 'custom') [from, to] = range(p).map(day);
  }

  let data = $state(null);
  let error = $state(null);
  let loading = $state(false);
  const query = $derived(`from=${from}&to=${to}` + (shops ? `&shop=${shop}` : ''));
  $effect(() => {
    const q = query;
    if (!from || !to) return;
    loading = true;
    api
      .get(`${endpoint}?${q}`)
      .then((r) => ((data = r), (error = null)))
      .catch((e) => (error = e))
      .finally(() => (loading = false));
  });

  const money = (v, cur) => ((v || 0) / 100).toLocaleString(i18n.lang === 'en' ? 'en-US' : 'uk-UA', { maximumFractionDigits: 2 }) + ' ' + (cur || '');
  const monthName = (m) => new Date(m + '-01T00:00:00').toLocaleDateString(i18n.lang === 'en' ? 'en-US' : 'uk-UA', { month: 'short', year: '2-digit' });
  const method = (k) => ({ liqpay: 'LiqPay', mono: 'monopay', paypal: 'PayPal' })[k] || t('rep.m.' + k);
  const change = (now, before) => (before ? Math.round(((now - before) / before) * 100) : null);
  const currencies = $derived([...new Set((data?.months || []).map((m) => m.currency))]);
  const byCur = (list, c) => (list || []).filter((r) => r.currency === c);
  const max = (c) => Math.max(1, ...byCur(data?.months, c).flatMap((m) => [m.received, m.invoiced, m.previous]));
  const share = (r, list) => Math.round((r.amount / Math.max(1, byCur(list, r.currency).reduce((a, x) => a + x.amount, 0))) * 100);
</script>

<div class="report">
  <div class="controls">
    <div class="segmented" role="group" aria-label={t('rep.period')}>
      {#each [['month', 'rep.p.month'], ['last', 'rep.p.last'], ['quarter', 'rep.p.quarter'], ['year', 'rep.p.year'], ['lastyear', 'rep.p.lastyear'], ['12', 'rep.p.12'], ['custom', 'rep.p.custom']] as [k, l] (k)}
        <button type="button" aria-pressed={period === k} onclick={() => pick(k)}>{t(l)}</button>
      {/each}
    </div>
    {#if period === 'custom'}
      <label class="field inline"><span>{t('rep.from')}</span><input type="date" bind:value={from} max={to} /></label>
      <label class="field inline"><span>{t('rep.to')}</span><input type="date" bind:value={to} min={from} /></label>
    {/if}
    {#if shops}
      <label class="field inline">
        <span>{t('rep.shop')}</span>
        <select bind:value={shop}>
          <option value="all">{t('rep.all_shops')}</option>
          {#each shops as s (s.id)}<option value={String(s.id)}>{s.title}</option>{/each}
        </select>
      </label>
    {/if}
    <div class="files">
      <a class="btn sm" href={`/api${endpoint}?${query}&format=csv&kind=payments`} download><Download size={15} aria-hidden="true" />{t('rep.csv_payments')}</a>
      <a class="btn sm ghost" href={`/api${endpoint}?${query}&format=csv&kind=invoices`} download><Download size={15} aria-hidden="true" />{t('rep.csv_invoices')}</a>
    </div>
    {#if loading}<LoaderCircle size={16} class="spin" aria-label={t('loading')} />{/if}
  </div>

  {#if error}
    <div class="callout crit" role="alert">{errorText(error)}</div>
  {:else if data}
    {#if !data.totals.length}
      <section class="panel"><p class="empty">{t('rep.empty')}</p></section>
    {/if}
    {#each data.totals as c (c.currency)}
      {@const ch = change(c.received, c.previous)}
      <section class="panel stats" aria-label={c.currency}>
        <div>
          <small>{t('rep.received')}</small>
          <b>{money(c.received, c.currency)}</b>
          <span class="sub">
            {t("rep.payments_n", { n: c.payments })}{#if ch !== null} · <span class={ch < 0 ? 'down' : 'up'}>{ch > 0 ? '+' : ''}{ch}%</span> {t('rep.vs_year')}{/if}
          </span>
        </div>
        <div><small>{t('rep.invoiced')}</small><b>{money(c.invoiced, c.currency)}</b><span class="sub">{t('rep.invoices_n', { n: c.invoices })}</span></div>
        <div><small>{t('rep.unpaid')}</small><b class:warn={c.unpaid > 0}>{money(c.unpaid, c.currency)}</b><span class="sub">{t('rep.unpaid_hint')}</span></div>
        {#if !shops}
          <div><small>{t('rep.from_resellers')}</small><b>{money(c.resellers, c.currency)}</b><span class="sub">{t('rep.from_clients')}: {money(c.received - c.resellers, c.currency)}</span></div>
        {:else}
          <div><small>{t('rep.new_clients')}</small><b>{data.new_clients}</b><span class="sub">{t('rep.new_hint')}</span></div>
        {/if}
      </section>
    {/each}

    {#each currencies as c (c)}
      {@const rows = byCur(data.months, c)}
      {@const top = max(c)}
      <section class="panel">
        <div class="panel-head">
          <h2>{t('rep.by_month')}{currencies.length > 1 ? ' · ' + c : ''}</h2>
          <div class="legend" aria-hidden="true">
            <span><i class="k1"></i>{t('rep.received')}</span>
            <span><i class="k2"></i>{t('rep.invoiced')}</span>
            <span><i class="k3"></i>{t('rep.prev_year')}</span>
          </div>
        </div>
        <div class="bars" role="img" aria-label={t('rep.chart_label')}>
          {#each rows as m (m.month)}
            <div class="col" title={`${monthName(m.month)}\n${t('rep.received')}: ${money(m.received, c)}\n${t('rep.invoiced')}: ${money(m.invoiced, c)}\n${t('rep.prev_year')}: ${money(m.previous, c)}`}>
              <div class="trio">
                <span class="b1" style:height={`${(m.received / top) * 100}%`}></span>
                <span class="b2" style:height={`${(m.invoiced / top) * 100}%`}></span>
                <span class="b3" style:height={`${(m.previous / top) * 100}%`}></span>
              </div>
              <small>{monthName(m.month)}</small>
            </div>
          {/each}
        </div>
        <details>
          <summary>{t('rep.as_table')}</summary>
          <div class="table-wrap">
            <table class="table">
              <thead><tr><th scope="col">{t('rep.month')}</th><th scope="col" class="num">{t('rep.received')}</th><th scope="col" class="num">{t('rep.invoiced')}</th><th scope="col" class="num">{t('rep.prev_year')}</th></tr></thead>
              <tbody>
                {#each rows as m (m.month)}
                  <tr><th scope="row">{monthName(m.month)}</th><td class="num">{money(m.received, c)}</td><td class="num">{money(m.invoiced, c)}</td><td class="num">{money(m.previous, c)}</td></tr>
                {/each}
              </tbody>
            </table>
          </div>
        </details>
      </section>
    {/each}

    {#if data.totals.length}
      <div class="split">
        {#each [['methods', 'rep.by_method', method], ['plans', 'rep.by_plan', (k) => k || t('rep.no_plan')], ...(data.shops ? [['shops', 'rep.by_shop', (k) => k]] : []), ['top', 'rep.top', (k) => k]] as [key, title, label] (key)}
          <section class="panel">
            <div class="panel-head"><h2>{t(title)}</h2></div>
            <ul class="shares">
              {#each data[key] || [] as r (r.key + r.currency)}
                <li>
                  <span class="name">{label(r.key)}</span>
                  <span class="meter" aria-hidden="true"><span style:width={`${share(r, data[key])}%`}></span></span>
                  <span class="num">{money(r.amount, r.currency)}</span>
                  <small>{share(r, data[key])}% · {r.count}</small>
                </li>
              {:else}
                <li class="empty">—</li>
              {/each}
            </ul>
          </section>
        {/each}
      </div>

      <section class="panel">
        <div class="panel-head"><h2>{t('rep.payments')}</h2><span class="muted">{t('rep.payments_hint')}</span></div>
        <div class="table-wrap">
          <table class="table">
            <thead>
              <tr>
                <th scope="col">{t('rep.date')}</th><th scope="col">{t('rep.client')}</th>{#if data.shops}<th scope="col">{t('rep.shop')}</th>{/if}<th scope="col">{t('rep.plan')}</th>
                <th scope="col">{t('rep.method')}</th><th scope="col" class="num">{t('rep.amount')}</th><th scope="col">{t('rep.note')}</th>
              </tr>
            </thead>
            <tbody>
              {#each [...data.payments].reverse().slice(0, 100) as p (p.id + '|' + p.deleted)}
                <tr>
                  <td>{dateTime(p.at)}</td>
                  <td>{p.login}{#if p.reseller} <span class="tag">{t('rep.reseller')}</span>{/if}{#if p.deleted} <span class="tag">{t('rep.deleted')}</span>{/if}{#if p.invoice}<br /><small>{p.invoice}</small>{/if}</td>
                  {#if data.shops}<td>{p.shop}</td>{/if}
                  <td>{p.plan || '—'}</td>
                  <td>{method(p.method)}</td>
                  <td class="num">{money(p.amount, p.currency)}<br /><small>{p.months} {t('rep.mo')}</small></td>
                  <td><small>{p.note}</small></td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      </section>
    {/if}
  {/if}
</div>

<style>
  .report { display: grid; gap: 1rem; }
  .controls { display: flex; flex-wrap: wrap; gap: 0.6rem 1rem; align-items: end; }
  .controls .files { display: flex; gap: 0.5rem; margin-left: auto; }
  .field.inline { display: grid; gap: 0.2rem; }
  .stats { display: grid; grid-template-columns: repeat(auto-fit, minmax(12rem, 1fr)); gap: 1px; background: var(--line); overflow: hidden; }
  .stats > div { background: var(--surface); padding: 1rem 1.2rem; display: grid; gap: 0.2rem; }
  .stats small, .sub { color: var(--ink-2); font-size: 0.82rem; }
  .stats b { font-size: 1.3rem; font-variant-numeric: tabular-nums; }
  .warn { color: var(--warn-text); }
  .up { color: var(--ok, #1a7f4b); }
  .down { color: var(--crit); }
  .legend { display: flex; gap: 1rem; font-size: 0.82rem; color: var(--ink-2); }
  .legend i { display: inline-block; width: 0.7rem; height: 0.7rem; border-radius: 2px; margin-right: 0.35rem; vertical-align: -1px; }
  .k1, .b1 { background: var(--s1); }
  .k2, .b2 { background: color-mix(in srgb, var(--s1) 35%, transparent); }
  .k3, .b3 { background: var(--s2); opacity: 0.55; }
  .bars { display: flex; gap: 0.4rem; align-items: stretch; height: 13rem; padding: 1rem 1.2rem 0.6rem; overflow-x: auto; }
  .col { flex: 1 0 2.6rem; display: grid; grid-template-rows: 1fr auto; gap: 0.35rem; text-align: center; }
  .col small { color: var(--ink-2); font-size: 0.72rem; white-space: nowrap; }
  .trio { display: flex; gap: 2px; align-items: end; justify-content: center; border-bottom: 1px solid var(--line); }
  .trio span { width: 30%; max-width: 0.9rem; min-height: 1px; border-radius: 2px 2px 0 0; }
  details { padding: 0 1.2rem 1rem; }
  summary { cursor: pointer; color: var(--ink-2); font-size: 0.86rem; }
  .split { display: grid; grid-template-columns: repeat(auto-fit, minmax(20rem, 1fr)); gap: 1rem; }
  .shares { list-style: none; margin: 0; padding: 0.4rem 1.2rem 1rem; display: grid; gap: 0.55rem; }
  .shares li { display: grid; grid-template-columns: minmax(6rem, 1fr) 5rem auto; gap: 0.2rem 0.7rem; align-items: center; }
  .shares .name { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .shares small { grid-column: 3; text-align: right; color: var(--ink-2); }
  .meter { height: 0.45rem; background: var(--surface-2); border-radius: 99px; overflow: hidden; }
  .meter span { display: block; height: 100%; background: var(--s1); }
  .num { text-align: right; font-variant-numeric: tabular-nums; white-space: nowrap; }
  .tag { font-size: 0.72rem; padding: 0 0.35rem; border-radius: 4px; background: var(--surface-2); color: var(--ink-2); }
  .empty { padding: 1rem 1.2rem; color: var(--ink-2); }
</style>
