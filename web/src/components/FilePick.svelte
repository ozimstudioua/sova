<script module>
  const read = (file) =>
    new Promise((done, fail) => {
      const r = new FileReader();
      r.onload = () => done(String(r.result).split(',')[1] || '');
      r.onerror = () => fail(r.error);
      r.readAsDataURL(file);
    });
  // The files as the panel takes them, in base64.
  export const packed = (files) => Promise.all(files.map(async (f) => ({ name: f.name, data: await read(f) })));
</script>

<script>
  // Files for a message to support: picked, dropped on the block or pasted
  // while writing in it. children is the field they belong to.
  import { Paperclip, X } from '@lucide/svelte';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { bytes } from '../lib/format.js';
  import { toast } from '../lib/toast.svelte.js';

  let { files = $bindable([]), children, max = 5, size = 8 << 20 } = $props();
  let over = $state(false);
  let input;

  function add(list) {
    // A pasted picture is always "image.png": told apart by a number.
    const more = [...list].map((f, i) => (f.name === 'image.png' ? new File([f], `screenshot-${files.length + i + 1}.png`, { type: f.type }) : f));
    const all = [...files, ...more];
    if (all.length > max || all.reduce((n, f) => n + f.size, 0) > size || more.some((f) => !f.size)) {
      toast(errorText({ code: 'ticket_files' }), 'error', 7000);
      return;
    }
    files = all;
  }
  function paste(e) {
    const list = e.clipboardData?.files;
    if (!list?.length) return;
    e.preventDefault();
    add(list);
  }
  const carries = (e) => e.dataTransfer?.types.includes('Files');
</script>

<!-- svelte-ignore a11y_no_static_element_interactions -->
<div
  class="pick"
  class:over
  onpaste={paste}
  ondragover={(e) => carries(e) && (e.preventDefault(), (over = true))}
  ondragleave={(e) => !e.currentTarget.contains(e.relatedTarget) && (over = false)}
  ondrop={(e) => {
    if (!carries(e)) return;
    e.preventDefault();
    over = false;
    add(e.dataTransfer.files);
  }}
>
  {@render children?.()}
  {#if files.length}
    <ul>
      {#each files as f, i (f)}
        <li>
          <span class="name">{f.name}</span><span class="muted small">{bytes(f.size)}</span>
          <button type="button" class="btn ghost icon sm" onclick={() => (files = files.filter((_, n) => n !== i))} aria-label={t('sup.unattach', { f: f.name })}><X size={14} aria-hidden="true" /></button>
        </li>
      {/each}
    </ul>
  {/if}
  <div class="foot">
    <button type="button" class="btn sm" onclick={() => input.click()} disabled={files.length >= max}><Paperclip size={15} aria-hidden="true" />{t('sup.attach')}</button>
    <span class="muted small">{t('sup.attach_hint', { n: max, s: bytes(size, 0) })}</span>
    <input bind:this={input} type="file" multiple hidden onchange={(e) => (add(e.currentTarget.files), (e.currentTarget.value = ''))} />
  </div>
</div>

<style>
  .pick {
    display: grid;
    grid-template-columns: minmax(0, 1fr); /* a long file name must not widen the form */
    gap: 0.6rem;
    border-radius: var(--r-md);
  }
  .over {
    outline: 2px dashed var(--brand);
    outline-offset: 6px;
  }
  ul {
    list-style: none;
    margin: 0;
    padding: 0;
    display: flex;
    flex-wrap: wrap;
    gap: 0.4rem;
  }
  li {
    display: flex;
    align-items: center;
    gap: 0.45rem;
    min-width: 0;
    max-width: 100%;
    padding: 0.1rem 0.15rem 0.1rem 0.65rem;
    border: 1px solid var(--line);
    border-radius: var(--r-md);
    background: var(--surface-2);
  }
  li > :not(.name) {
    flex: none;
  }
  .name {
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    font-size: 0.875rem;
  }
  .foot {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.4rem 0.8rem;
  }
</style>
