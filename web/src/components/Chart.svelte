<script>
  // Time-series chart on uPlot: thin 2px lines, light fills from the
  // baseline, a crosshair with one tooltip listing every series, a live
  // value legend (identity never rests on color alone) and a table view.
  import uPlot from 'uplot';
  import 'uplot/dist/uPlot.min.css';
  import { onDestroy } from 'svelte';
  import { theme, cssVar } from '../lib/theme.svelte.js';
  import { t } from '../lib/i18n.svelte.js';
  import { axisTime, dateTime } from '../lib/format.js';

  let {
    title,
    series, // [{ key, label, color: '--s1' }]
    data, // { ts: [], [key]: [] }
    format = (v) => String(v),
    yMax = null,
    stacked = false,
    spanSec = 3600,
    height = 170,
  } = $props();

  let box = $state();
  let tip = $state();
  let plot = null;
  let hoverIdx = $state(null);
  let showTable = $state(false);

  const empty = $derived(!data?.ts || data.ts.length < 2);
  const lastIdx = $derived(data?.ts ? data.ts.length - 1 : -1);
  const readIdx = $derived(hoverIdx ?? lastIdx);

  function alpha(hex, a) {
    const n = parseInt(hex.replace('#', ''), 16);
    return `rgba(${(n >> 16) & 255}, ${(n >> 8) & 255}, ${n & 255}, ${a})`;
  }

  // For a stacked chart each band is drawn as a cumulative line, top band
  // first so the lower bands paint over it.
  function plotData() {
    const cols = series.map((s) => data[s.key] || []);
    if (!stacked) return [data.ts, ...cols];
    const cum = [];
    cols.forEach((c, i) => cum.push(c.map((v, j) => v + (i ? cum[i - 1][j] : 0))));
    return [data.ts, ...cum.reverse()];
  }

  function orderedSeries() {
    return stacked ? [...series].reverse() : series;
  }

  function niceMax(max) {
    if (!max || max <= 0) return 1;
    const p = Math.pow(10, Math.floor(Math.log10(max)));
    for (const m of [1, 1.5, 2, 2.5, 3, 4, 5, 6, 8, 10]) if (m * p >= max * 1.08) return m * p;
    return 10 * p;
  }

  function build() {
    if (!box || empty) return;
    plot?.destroy();
    const ink3 = cssVar('--ink-3');
    const grid = cssVar('--grid');
    const font = '11px "Onest Variable", system-ui, sans-serif';
    const opts = {
      width: box.clientWidth,
      height,
      padding: [8, 8, 0, 0],
      legend: { show: false },
      cursor: {
        y: false,
        points: { size: 8, width: 2, fill: cssVar('--surface') },
        drag: { x: false, y: false },
      },
      scales: {
        x: { time: false },
        y: { range: (u, min, max) => [0, yMax ?? niceMax(max)] },
      },
      axes: [
        {
          stroke: ink3,
          font,
          grid: { show: false },
          ticks: { stroke: grid, size: 4 },
          space: 70,
          values: (u, splits) => {
            // Short spans would repeat the same minute; drop the repeats.
            const labels = splits.map((v) => axisTime(v, spanSec));
            return labels.map((l, i) => (i > 0 && l === labels[i - 1] ? '' : l));
          },
        },
        {
          stroke: ink3,
          font,
          size: 64,
          grid: { stroke: grid, width: 1 },
          ticks: { show: false },
          splits: (u) => {
            const max = u.scales.y.max;
            return [0, max / 4, max / 2, (3 * max) / 4, max];
          },
          values: (u, splits) => splits.map((v) => format(v, true)),
        },
      ],
      series: [
        {},
        ...orderedSeries().map((s, i, arr) => {
          const c = cssVar(s.color);
          // Stacked: the bottom band fills to the baseline; the others only
          // fill the band between themselves and the series below (bands).
          const fill = !stacked ? alpha(c, 0.1) : i === arr.length - 1 ? alpha(c, 0.22) : undefined;
          return { label: s.label, stroke: c, width: 2, fill, points: { show: false } };
        }),
      ],
      bands: stacked
        ? orderedSeries()
            .slice(0, -1)
            .map((s, i) => ({ series: [i + 1, i + 2], fill: alpha(cssVar(s.color), 0.22) }))
        : undefined,
      hooks: {
        setCursor: [
          (u) => {
            const i = u.cursor.idx;
            hoverIdx = i ?? null;
            if (!tip) return;
            if (i == null || u.cursor.left < 0) {
              tip.style.display = 'none';
              return;
            }
            tip.style.display = 'block';
            const left = u.cursor.left + u.over.offsetLeft;
            const w = tip.offsetWidth;
            const maxLeft = box.clientWidth - w - 4;
            tip.style.left = Math.max(4, Math.min(maxLeft, left + 14)) + 'px';
          },
        ],
      },
    };
    plot = new uPlot(opts, plotData(), box);
  }

  // Rebuild on theme or layout-affecting changes; update data in place otherwise.
  let builtFor = '';
  $effect(() => {
    const key = `${theme.resolved}|${series.map((s) => s.key + s.label).join()}|${empty}|${spanSec}|${yMax}`;
    if (!box) return;
    if (key !== builtFor || !plot) {
      builtFor = key;
      build();
    } else {
      plot.setData(plotData());
    }
    data; // track
  });

  $effect(() => {
    if (!box) return;
    const ro = new ResizeObserver(() => plot?.setSize({ width: box.clientWidth, height }));
    ro.observe(box);
    return () => ro.disconnect();
  });

  onDestroy(() => plot?.destroy());

  function value(s, i) {
    const v = data?.[s.key]?.[i];
    return v == null ? '—' : format(v);
  }
  const tableRows = $derived(
    data?.ts ? data.ts.map((ts, i) => ({ ts, i })).slice(-12).reverse() : []
  );
</script>

<section class="chart">
  <header>
    <h3>{title}</h3>
    {#if !empty}
      <button class="btn ghost sm" aria-pressed={showTable} onclick={() => (showTable = !showTable)}>
        {showTable ? t('dash.show_chart') : t('dash.show_table')}
      </button>
    {/if}
  </header>

  {#if empty}
    <p class="empty muted small">{data?.ts?.length === 1 ? t('dash.collecting') : t('dash.no_data')}</p>
  {:else if showTable}
    <div class="table-wrap">
      <table class="mini">
        <thead>
          <tr>
            <th>{t('dash.time')}</th>
            {#each series as s}<th>{s.label}</th>{/each}
          </tr>
        </thead>
        <tbody>
          {#each tableRows as r}
            <tr>
              <td>{dateTime(r.ts)}</td>
              {#each series as s}<td class="num">{value(s, r.i)}</td>{/each}
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
  {/if}

  <div class="plot" class:hidden={empty || showTable} bind:this={box}>
    <div class="tip" bind:this={tip}>
      {#if hoverIdx != null && data?.ts?.[hoverIdx]}
        <div class="tip-time">{dateTime(data.ts[hoverIdx])}</div>
        {#each series as s}
          <div class="tip-row">
            <span class="key" style:background="var({s.color})"></span>
            <strong class="num">{value(s, hoverIdx)}</strong>
            <span>{s.label}</span>
          </div>
        {/each}
      {/if}
    </div>
  </div>

  {#if !empty && !showTable && series.length > 0}
    <ul class="legend" aria-label={title}>
      {#each series as s}
        <li>
          <span class="key" style:background="var({s.color})" aria-hidden="true"></span>
          <span class="muted">{s.label}</span>
          <strong class="num">{value(s, readIdx)}</strong>
        </li>
      {/each}
    </ul>
  {/if}
</section>

<style>
  .chart {
    min-width: 0;
    display: grid;
    gap: 0.5rem;
    align-content: start;
  }
  header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
    min-height: 32px;
  }
  h3 {
    font-weight: 600;
    font-size: 0.875rem;
    color: var(--ink-2);
  }
  .plot {
    position: relative;
    width: 100%;
  }
  .plot.hidden {
    display: none;
  }
  .empty {
    padding: 2.5rem 0.5rem;
    text-align: center;
    border: 1px dashed var(--line);
    border-radius: var(--r-md);
  }
  .tip {
    display: none;
    position: absolute;
    top: 6px;
    z-index: 5;
    pointer-events: none;
    padding: 0.5rem 0.65rem;
    background: var(--surface);
    border: 1px solid var(--line-strong);
    border-radius: var(--r-sm);
    box-shadow: var(--shadow-pop);
    font-size: 0.8125rem;
    white-space: nowrap;
  }
  .tip-time {
    color: var(--ink-3);
    margin-bottom: 0.2rem;
  }
  .tip-row {
    display: flex;
    align-items: center;
    gap: 0.45rem;
  }
  .key {
    display: inline-block;
    width: 12px;
    height: 2px;
    border-radius: 1px;
    flex: none;
  }
  .legend {
    list-style: none;
    margin: 0;
    padding: 0;
    display: flex;
    flex-wrap: wrap;
    gap: 0.25rem 1.25rem;
    font-size: 0.8125rem;
  }
  .legend li {
    display: flex;
    align-items: center;
    gap: 0.45rem;
  }
  .table-wrap {
    max-height: 240px;
    overflow: auto;
    border: 1px solid var(--line);
    border-radius: var(--r-md);
  }
  table.mini {
    width: 100%;
    border-collapse: collapse;
    font-size: 0.8125rem;
  }
  .mini th,
  .mini td {
    padding: 0.35rem 0.6rem;
    text-align: right;
    border-bottom: 1px solid var(--line);
  }
  .mini th:first-child,
  .mini td:first-child {
    text-align: left;
  }
  .mini th {
    position: sticky;
    top: 0;
    background: var(--surface-2);
    font-weight: 500;
    color: var(--ink-3);
  }
  :global(.u-over) {
    cursor: crosshair;
  }
  :global(.u-cursor-x) {
    border-right: 1px solid var(--ink-3) !important;
  }
</style>
