<script>
  // A modal built on <dialog>: focus trapping, Escape and the backdrop come
  // from the browser. On phones it becomes a bottom sheet.
  let { open = $bindable(false), title, children, actions, onclose, wide = false } = $props();
  // Several dialogs are on a page at once: each has its own title.
  const uid = $props.id();
  let el;
  // Only a click that began on the backdrop closes: a text selection dragged
  // out of the box ends there too.
  let down = false;

  $effect(() => {
    if (!el) return;
    if (open && !el.open) el.showModal();
    if (!open && el.open) el.close();
  });
</script>

<dialog
  bind:this={el}
  class:wide
  onclose={() => {
    open = false;
    onclose?.();
  }}
  onpointerdown={(e) => (down = e.target === el)}
  onclick={(e) => down && e.target === el && (open = false)}
  aria-labelledby="{uid}-title"
>
  <div class="box">
    <h2 id="{uid}-title">{title}</h2>
    <div class="content">{@render children?.()}</div>
    {#if actions}
      <div class="actions">{@render actions()}</div>
    {/if}
  </div>
</dialog>

<style>
  dialog {
    padding: 0;
    border: 1px solid var(--line);
    border-radius: var(--r-lg);
    background: var(--surface);
    color: var(--ink);
    width: min(460px, calc(100vw - 32px));
    box-shadow: var(--shadow-pop);
    overflow-x: hidden;
  }
  dialog.wide {
    width: min(760px, calc(100vw - 32px));
  }
  dialog::backdrop {
    background: rgb(17 20 31 / 0.5);
  }
  .box {
    padding: 1.25rem;
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: 1rem;
  }
  .content :global(select),
  .content :global(input),
  .content :global(textarea) {
    max-width: 100%;
    min-width: 0;
  }
  .content {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    min-width: 0;
    gap: 0.9rem;
  }
  .actions {
    display: flex;
    justify-content: flex-end;
    gap: 0.6rem;
    flex-wrap: wrap;
  }
  @media (max-width: 600px) {
    dialog,
    dialog.wide {
      width: 100vw;
      max-width: 100vw;
      margin: auto 0 0;
      border-radius: var(--r-lg) var(--r-lg) 0 0;
      padding-bottom: env(safe-area-inset-bottom);
    }
    .actions {
      flex-direction: column-reverse;
    }
    .actions :global(.btn) {
      width: 100%;
      min-height: 44px;
    }
  }
</style>
