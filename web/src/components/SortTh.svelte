<script>
  // A column heading that sorts the table: a click sorts by it, a second
  // click reverses the order.
  let { label, key, sort = $bindable(), class: cls = '' } = $props();
  const on = $derived(sort.key === key);
  function click() {
    sort = on ? { key, dir: -sort.dir } : { key, dir: 1 };
  }
</script>

<th class={cls} aria-sort={on ? (sort.dir > 0 ? 'ascending' : 'descending') : 'none'}>
  <button type="button" class="sort" onclick={click}>
    {label}<span class="arrow" aria-hidden="true">{on ? (sort.dir > 0 ? '↑' : '↓') : ''}</span>
  </button>
</th>

<style>
  .sort {
    all: unset;
    cursor: pointer;
    font: inherit;
    color: inherit;
    display: inline-flex;
    align-items: center;
    gap: 0.25rem;
    white-space: nowrap;
  }
  .sort:hover {
    color: var(--ink);
  }
  .sort:focus-visible {
    outline: 2px solid var(--focus);
    outline-offset: 2px;
    border-radius: 3px;
  }
  .arrow {
    display: inline-block;
    min-width: 0.7em;
  }
</style>
