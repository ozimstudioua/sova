<script>
  // A thin usage bar. Past the thresholds it changes color, and the caller
  // shows the number next to it, so color never carries meaning alone.
  let { value = 0, max = 100, warn = 85, crit = 95, label = '' } = $props();
  const p = $derived(max > 0 ? Math.min(100, Math.max(0, (value / max) * 100)) : 0);
  const level = $derived(p >= crit ? 'crit' : p >= warn ? 'warn' : 'ok');
</script>

<div class="meter {level}" role="meter" aria-valuemin="0" aria-valuemax="100" aria-valuenow={Math.round(p)} aria-label={label}>
  <div class="fill" style:width="{p}%"></div>
</div>

<style>
  .meter {
    height: 6px;
    border-radius: 3px;
    background: var(--grid);
    overflow: hidden;
  }
  .fill {
    height: 100%;
    border-radius: 3px;
    background: var(--brand);
    transition: width 0.4s ease;
  }
  .warn .fill {
    background: var(--warn);
  }
  .crit .fill {
    background: var(--crit);
  }
</style>
