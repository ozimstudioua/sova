<script>
  // The list of pages: in the sidebar, and in the sheet on a phone (touch).
  // Blocks are dragged by their titles. While editing, pages get checkboxes
  // and stars, and favourites are dragged too.
  import { flip } from 'svelte/animate';
  import { Star, GripVertical, RotateCcw, Check } from '@lucide/svelte';
  import { itemName, itemHint } from '../lib/nav.js';
  import { prefs, blocks, isHidden, isFav, setShown, toggleFav, moveBlock, moveFav, changed, resetMenu } from '../lib/menu.svelte.js';
  import { confirmAction } from './Confirm.svelte';
  import { route, link } from '../lib/router.svelte.js';
  import { session } from '../lib/session.svelte.js';
  import { t } from '../lib/i18n.svelte.js';
  import { waiting } from '../lib/health.svelte.js';

  let { touch = false } = $props();

  const user = $derived(session.user);
  const editable = $derived(!user?.guest); // a guest's few pages stay as they are
  const editing = $derived(prefs.editing && editable);
  const isActive = (path) => (path === '/' ? route.path === '/' : route.path === path || route.path.startsWith(path + '/'));
  const shownItems = (g) => (editing || g.key === 'fav' ? g.items : g.items.filter((i) => !isHidden(i.key)));
  const list = $derived(
    blocks(user)
      .map((g) => ({ ...g, shown: shownItems(g) }))
      .filter((g) => g.shown.length || (editing && g.key === 'fav'))
  );
  const waits = $derived(waiting());
  const title = (g) => t('nav.group.' + (g.key === 'clients' && user?.role === 'user' ? 'personal' : g.key));
  const calm = matchMedia('(prefers-reduced-motion: reduce)').matches;

  // ---- dragging. The place is marked with a line; nothing moves until the drop.
  let drag = $state(null); // { kind, key, label, x, y, over, after }
  let stop = null;
  $effect(() => () => stop?.());

  function grab(e, kind, key, label) {
    // Outside editing a finger on a title scrolls the menu.
    if (e.button !== 0 || !editable || stop || (e.pointerType !== 'mouse' && !editing)) return;
    if (kind === 'fav' && e.target.closest('button')) return;
    const el = e.currentTarget;
    const nav = el.closest('nav');
    const id = e.pointerId;
    const from = { x: e.clientX, y: e.clientY };
    let at = from;
    let frame = 0;

    const place = () => {
      const all = [...nav.querySelectorAll(`[data-${kind}]`)];
      let over = null;
      let after = false;
      for (const row of all) {
        const r = row.getBoundingClientRect();
        if (over === null || at.y > r.top + r.height / 2) {
          over = row.dataset[kind];
          after = at.y > r.top + r.height / 2;
        }
      }
      drag = { kind, key, label, x: at.x, y: at.y, over, after };
    };
    const scroll = () => {
      const r = nav.getBoundingClientRect();
      const by = at.y < r.top + 36 ? -7 : at.y > r.bottom - 36 ? 7 : 0;
      if (by) {
        nav.scrollTop += by;
        place();
      }
      frame = requestAnimationFrame(scroll);
    };
    const move = (ev) => {
      if (ev.pointerId !== id) return;
      at = { x: ev.clientX, y: ev.clientY };
      if (!drag) {
        if (Math.hypot(at.x - from.x, at.y - from.y) < 5) return;
        frame = requestAnimationFrame(scroll);
      }
      ev.preventDefault();
      place();
    };
    const finish = (ev) => {
      if (ev.pointerId !== id) return;
      const d = drag;
      stop();
      if (d && ev.type === 'pointerup') (kind === 'fav' ? moveFav : moveBlock)(d.key, d.over, d.after);
    };
    const key_ = (ev) => {
      if (ev.key !== 'Escape' || !drag) return;
      ev.preventDefault();
      ev.stopPropagation();
      stop();
    };
    stop = () => {
      cancelAnimationFrame(frame);
      window.removeEventListener('pointermove', move);
      window.removeEventListener('pointerup', finish);
      window.removeEventListener('pointercancel', finish);
      window.removeEventListener('keydown', key_, true);
      drag = null;
      stop = null;
    };
    window.addEventListener('pointermove', move);
    window.addEventListener('pointerup', finish);
    window.addEventListener('pointercancel', finish);
    window.addEventListener('keydown', key_, true);
  }

  // The same from the keyboard: arrows on a block's title or a favourite.
  function arrows(e, kind, keys, key) {
    const d = e.key === 'ArrowUp' ? -1 : e.key === 'ArrowDown' ? 1 : 0;
    if (!d) return;
    e.preventDefault();
    const target = keys[keys.indexOf(key) + d];
    if (!target) return;
    const el = e.currentTarget;
    (kind === 'fav' ? moveFav : moveBlock)(key, target, d > 0);
    requestAnimationFrame(() => el.focus());
  }

  const mark = (kind, key) => (drag?.kind === kind && drag.over === key && drag.key !== key ? (drag.after ? 'after' : 'before') : '');

  async function reset() {
    if (await confirmAction(t('menu.reset_text'), t('menu.reset'))) resetMenu();
  }
</script>

{#if editing}
  <div class="bar">
    <p>{t('menu.hint')}</p>
    <div class="bar-btns">
      <button class="btn sm primary" onclick={() => (prefs.editing = false)}><Check size={15} aria-hidden="true" />{t('w.done')}</button>
      {#if changed()}
        <button class="btn sm ghost icon" onclick={reset} title={t('menu.reset')} aria-label={t('menu.reset')}><RotateCcw size={15} aria-hidden="true" /></button>
      {/if}
    </div>
  </div>
{/if}

<nav class:touch class:editing class:dragging={!!drag} aria-label={t('nav.main')}>
  {#each list as g (g.key)}
    {@const on = g.items.filter((i) => !isHidden(i.key)).length}
    <div class="group {mark('block', g.key)}" class:lifted={drag?.kind === 'block' && drag.key === g.key} data-block={g.key} animate:flip={{ duration: calm ? 0 : 180 }}>
      <div class="head">
        {#if editing && g.key !== 'fav'}
          <input
            type="checkbox"
            checked={on === g.items.length}
            indeterminate={on > 0 && on < g.items.length}
            onchange={(e) => setShown(g.items.map((i) => i.key), e.currentTarget.checked)}
            aria-label={t('menu.show_block', { s: title(g) })}
          />
        {/if}
        {#if editing}
          <button
            class="group-title"
            onpointerdown={(e) => grab(e, 'block', g.key, title(g))}
            onkeydown={(e) => arrows(e, 'block', list.map((x) => x.key), g.key)}
            title={t('menu.drag')}
            aria-label="{title(g)}: {t('menu.drag_keys')}"
          >
            <span>{title(g)}</span><GripVertical size={15} aria-hidden="true" />
          </button>
        {:else}
          <!-- svelte-ignore a11y_no_static_element_interactions -->
          <div class="group-title" class:grab={editable && !touch} onpointerdown={(e) => grab(e, 'block', g.key, title(g))} title={editable && !touch ? t('menu.drag') : undefined}>
            <span>{title(g)}</span>
            {#if editable && !touch}<GripVertical size={14} aria-hidden="true" />{/if}
          </div>
        {/if}
      </div>
      {#each g.shown as item (item.key)}
        {#if !editing}
          <a href={item.path} use:link class="item" class:soon={item.stage} aria-current={isActive(item.path) ? 'page' : undefined} title={itemHint(item)}>
            <item.icon size={18} strokeWidth={1.75} aria-hidden="true" />
            <span>{itemName(item)}</span>
            {#if item.stage}<span class="badge">{t('nav.soon')}</span>{/if}
            {#if waits[item.key]}
              {@const w = waits[item.key]}
              <span class="count" class:crit={w.crit} title={w.text}><span aria-hidden="true">{w.n > 99 ? '99+' : w.n}</span><span class="sr-only">{w.text}</span></span>
            {/if}
          </a>
        {:else if g.key === 'fav'}
          <!-- svelte-ignore a11y_no_static_element_interactions -->
          <div class="row fav {mark('fav', item.key)}" class:lifted={drag?.kind === 'fav' && drag.key === item.key} data-fav={item.key} onpointerdown={(e) => grab(e, 'fav', item.key, itemName(item))}>
            <!-- svelte-ignore a11y_no_noninteractive_tabindex -->
            <div class="item" role="group" tabindex="0" onkeydown={(e) => arrows(e, 'fav', g.shown.map((x) => x.key), item.key)} aria-label="{itemName(item)}: {t('menu.drag_keys')}">
              <GripVertical size={18} aria-hidden="true" />
              <item.icon size={18} strokeWidth={1.75} aria-hidden="true" />
              <span>{itemName(item)}</span>
            </div>
            {@render star(item)}
          </div>
        {:else}
          <div class="row" class:off={isHidden(item.key)}>
            <label class="item">
              <input type="checkbox" checked={!isHidden(item.key)} onchange={(e) => setShown([item.key], e.currentTarget.checked)} />
              <item.icon size={18} strokeWidth={1.75} aria-hidden="true" />
              <span>{itemName(item)}</span>
            </label>
            {@render star(item)}
          </div>
        {/if}
      {:else}
        <p class="empty">{t('menu.fav_empty')}</p>
      {/each}
    </div>
  {:else}
    <p class="empty">{t('menu.all_hidden')}</p>
  {/each}
</nav>

{#if drag}
  <div class="carry" style:left="{drag.x + 12}px" style:top="{drag.y - 14}px" aria-hidden="true"><GripVertical size={14} />{drag.label}</div>
{/if}

{#snippet star(item)}
  <button class="star" class:on={isFav(item.key)} onclick={() => toggleFav(item.key)} aria-pressed={isFav(item.key)} aria-label="{t('menu.fav')}: {itemName(item)}" title={t(isFav(item.key) ? 'menu.fav_del' : 'menu.fav_add')}>
    <Star size={16} aria-hidden="true" />
  </button>
{/snippet}

<style>
  nav {
    flex: 1;
    overflow-y: auto;
    padding: 0.25rem 0.75rem 0.4rem;
  }
  nav.touch {
    padding-top: 0;
  }
  nav.dragging {
    user-select: none;
    cursor: grabbing;
  }
  .group {
    position: relative;
  }
  .group + .group {
    margin-top: 0.55rem;
    padding-top: 0.5rem;
    border-top: 1px solid var(--line);
  }
  .head {
    display: flex;
    align-items: center;
    gap: 0.7rem;
  }
  .editing .head {
    padding-left: 0.6rem;
  }
  .group-title {
    flex: 1;
    min-width: 0;
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: 0 0.6rem 0.3rem;
    border: 0;
    background: none;
    font: inherit;
    font-size: 0.75rem;
    font-weight: 500;
    color: var(--ink-3);
    text-align: left;
  }
  .group-title.grab {
    cursor: grab;
    user-select: none;
  }
  .group-title.grab :global(svg) {
    opacity: 0;
    transition: opacity 0.12s;
  }
  .group-title.grab:hover {
    color: var(--ink-2);
  }
  .group-title.grab:hover :global(svg) {
    opacity: 1;
  }
  .editing .group-title {
    min-height: 28px;
    padding: 0 0.5rem 0 0;
    border-radius: var(--r-sm);
    font-weight: 600;
    color: var(--ink-2);
    cursor: grab;
    user-select: none;
    touch-action: none;
  }
  .editing .group-title:hover {
    color: var(--ink);
  }
  .dragging :is(.group-title, .item) {
    cursor: grabbing !important;
  }

  .item {
    display: flex;
    align-items: center;
    gap: 0.7rem;
    min-height: 34px;
    font-size: 0.89rem;
    padding: 0 0.6rem;
    border-radius: var(--r-md);
    color: var(--ink-2);
    text-decoration: none;
    font-weight: 500;
    position: relative;
  }
  .item > :global(svg) {
    flex: none;
  }
  .item:hover {
    background: var(--surface-2);
    color: var(--ink);
  }
  .item[aria-current='page'] {
    background: var(--brand-soft);
    color: var(--brand);
  }
  .item[aria-current='page']::before {
    content: '';
    position: absolute;
    left: -0.75rem;
    top: 8px;
    bottom: 8px;
    width: 3px;
    border-radius: 0 3px 3px 0;
    background: var(--amber);
  }
  .item.soon {
    color: var(--ink-3);
  }
  .count {
    margin-left: auto;
    min-width: 1.25rem;
    padding: 0 0.35rem;
    border-radius: 999px;
    background: var(--brand);
    color: var(--brand-ink);
    font-size: 0.72rem;
    font-weight: 700;
    line-height: 1.25rem;
    text-align: center;
  }
  .count.crit {
    background: var(--crit);
    color: #fff;
  }
  .badge {
    margin-left: auto;
    font-size: 0.6875rem;
    padding: 0 0.4rem;
    border-radius: 999px;
    border: 1px solid var(--line);
    color: var(--ink-3);
  }
  @media (min-width: 961px) and (max-height: 1090px) {
    .item {
      min-height: 28px;
      font-size: 0.85rem;
    }
    .group + .group {
      margin-top: 0.24rem;
      padding-top: 0.24rem;
    }
    .group-title {
      padding-bottom: 0.1rem;
    }
  }

  /* ---------- editing ---------- */
  .bar {
    margin: 0 0.75rem 0.6rem;
    padding: 0.65rem 0.7rem;
    display: grid;
    gap: 0.55rem;
    border-radius: var(--r-md);
    background: var(--brand-soft);
  }
  .bar p {
    font-size: 0.78rem;
    line-height: 1.4;
    color: var(--ink-2);
  }
  .bar-btns {
    display: flex;
    justify-content: space-between;
    gap: 0.4rem;
  }
  .bar-btns .primary {
    flex: 1;
  }
  .row {
    position: relative;
    display: flex;
    align-items: center;
    border-radius: var(--r-md);
  }
  .row .item {
    flex: 1;
    min-width: 0;
    gap: 0.55rem;
    padding-right: 0;
    cursor: pointer;
    transition: opacity 0.12s;
  }
  .row .item span {
    min-width: 0;
    line-height: 1.2;
  }
  .row.off .item > :not(input) {
    opacity: 0.45;
  }
  .row.off .item span {
    text-decoration: line-through;
    text-decoration-thickness: 1px;
  }
  .row.fav .item {
    cursor: grab;
    user-select: none;
    touch-action: none;
  }
  .row.fav .item > :global(svg:first-child) {
    color: var(--ink-3);
  }
  .editing input[type='checkbox'] {
    appearance: none;
    flex: none;
    display: grid;
    place-items: center;
    width: 18px;
    height: 18px;
    margin: 0;
    border: 1.5px solid var(--line-strong);
    border-radius: 5px;
    background: var(--surface);
    cursor: pointer;
    transition:
      background 0.12s,
      border-color 0.12s;
  }
  .editing input[type='checkbox']:is(:checked, :indeterminate) {
    background: var(--brand);
    border-color: var(--brand);
  }
  .editing input[type='checkbox']:checked::after {
    content: '';
    width: 5px;
    height: 9px;
    margin-top: -2px;
    border: solid var(--brand-ink);
    border-width: 0 2px 2px 0;
    transform: rotate(45deg);
  }
  .editing input[type='checkbox']:indeterminate::after {
    content: '';
    width: 8px;
    height: 2px;
    background: var(--brand-ink);
  }
  .star {
    flex: none;
    display: grid;
    place-items: center;
    width: 30px;
    height: 28px;
    padding: 0;
    border: 0;
    border-radius: var(--r-sm);
    background: none;
    color: var(--ink-3);
    cursor: pointer;
  }
  .star:hover {
    background: var(--surface-2);
    color: var(--amber);
  }
  .star.on {
    color: var(--amber);
  }
  .star.on :global(svg) {
    fill: currentColor;
  }
  .empty {
    padding: 0.2rem 0.6rem 0.4rem;
    font-size: 0.8rem;
    line-height: 1.4;
    color: var(--ink-3);
  }
  .touch .item {
    min-height: 44px;
  }
  .touch .item[aria-current='page']::before {
    display: none;
  }
  .touch .star {
    width: 44px;
    height: 44px;
  }
  .touch.editing .group-title {
    min-height: 40px;
  }

  /* ---------- dragging ---------- */
  .lifted {
    opacity: 0.4;
  }
  .before::after,
  .after::after {
    content: '';
    position: absolute;
    z-index: 1;
    left: 0;
    right: 0;
    height: 3px;
    border-radius: 3px;
    background: var(--amber);
    pointer-events: none;
  }
  .before::after {
    top: -2px;
  }
  .after::after {
    bottom: -2px;
  }
  .group.after::after {
    bottom: -0.3rem;
  }
  .group:last-child.after::after {
    bottom: 0;
  }
  .carry {
    position: fixed;
    z-index: 90;
    display: flex;
    align-items: center;
    gap: 0.35rem;
    padding: 0.35rem 0.7rem 0.35rem 0.45rem;
    border: 1px solid var(--line-strong);
    border-radius: var(--r-md);
    background: var(--surface);
    color: var(--ink);
    box-shadow: var(--shadow-pop);
    font-size: 0.85rem;
    font-weight: 600;
    pointer-events: none;
    white-space: nowrap;
  }
</style>
