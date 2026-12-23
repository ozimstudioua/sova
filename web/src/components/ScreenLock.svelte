<script>
  // Covers the page until the handle is slid all the way (lib/lock.svelte.js).
  // A <dialog> opened last lies above the dialogs already open.
  import { ChevronsRight, Lock } from '@lucide/svelte';
  import { lock } from '../lib/lock.svelte.js';
  import { t } from '../lib/i18n.svelte.js';

  let el;
  let track = $state();
  let handle = $state();
  let x = $state(0);
  let from = null; // where the finger took the handle
  let pointer = null;
  let dragging = $state(false);
  let keys = $state(false); // moved with a keyboard: only then the focus ring shows
  const room = () => track.clientWidth - handle.offsetWidth - 8;

  $effect(() => {
    if (!lock.on) return;
    x = 0;
    dragging = false;
    pointer = null;
    el.showModal();
    return () => el?.close();
  });

  function down(e) {
    if (!e.isPrimary || pointer !== null) return;
    pointer = e.pointerId;
    from = e.clientX - x;
    dragging = true;
    keys = false;
    handle.setPointerCapture(e.pointerId);
  }
  function move(e) {
    if (e.pointerId === pointer) x = Math.max(0, Math.min(room(), e.clientX - from));
  }
  function up(e) {
    if (e.pointerId !== pointer) return;
    pointer = null;
    dragging = false;
    if (e.type === 'pointerup' && x >= room() * 0.92) unlock();
    else x = 0;
  }
  function key(e) {
    if (e.key !== 'ArrowRight' && e.key !== 'ArrowLeft') return;
    e.preventDefault();
    keys = true;
    x = Math.max(0, Math.min(room(), x + (room() / 4) * (e.key === 'ArrowRight' ? 1 : -1)));
    if (x >= room() * 0.92) unlock();
  }
  // A moment later: the touch that unlocks must not reach the page below.
  function unlock() {
    x = room();
    setTimeout(() => (lock.on = false), 150);
  }
</script>

<!-- "Back" on a phone closes a dialog even when cancel is prevented: it opens again. -->
<dialog bind:this={el} aria-labelledby="lock-title" oncancel={(e) => e.preventDefault()} onclose={() => lock.on && el.showModal()}>
  <div class="card">
    <Lock size={30} aria-hidden="true" />
    <strong id="lock-title">{t('lock.title')}</strong>
    <div class="track" bind:this={track}>
      <div class="trail" class:dragging style:width="{x + 64}px" style:opacity={x > 0 ? 1 : 0}></div>
      <span class="label" aria-hidden="true" style:opacity={x > 12 ? 0 : 1}>{t('lock.slide')}</span>
      <div
        class="handle"
        class:dragging
        class:keys
        bind:this={handle}
        style:transform="translateX({x}px)"
        role="slider"
        tabindex="0"
        aria-label={t('lock.slide')}
        aria-valuemin="0"
        aria-valuemax="100"
        aria-valuenow={track && handle ? Math.round((x / Math.max(1, room())) * 100) : 0}
        onpointerdown={down}
        onpointermove={move}
        onpointerup={up}
        onpointercancel={up}
        onkeydown={key}
      >
        <ChevronsRight size={26} aria-hidden="true" />
      </div>
    </div>
  </div>
</dialog>

<style>
  dialog {
    width: 100vw;
    height: 100dvh;
    max-width: none;
    max-height: none;
    margin: 0;
    padding: 1rem 1rem calc(3rem + env(safe-area-inset-bottom));
    border: 0;
    background: none;
    color: var(--ink);
    touch-action: none;
    overscroll-behavior: contain;
    user-select: none;
    -webkit-user-select: none;
    -webkit-touch-callout: none;
  }
  dialog[open] {
    display: grid;
    align-items: end;
    justify-items: center;
  }
  /* The page stays readable below: a task can be watched while locked. */
  dialog::backdrop {
    background: rgb(17 20 31 / 0.55);
  }
  .card {
    display: grid;
    justify-items: center;
    gap: 0.7rem;
    width: min(400px, 100%);
    padding: 1.25rem;
    border: 1px solid var(--line);
    border-radius: var(--r-lg);
    background: var(--surface);
    box-shadow: var(--shadow-pop);
  }
  .card > :global(svg) {
    color: var(--brand);
  }
  .track {
    position: relative;
    display: flex;
    align-items: center;
    width: 100%;
    height: 64px;
    margin-top: 0.4rem;
    padding: 4px;
    border-radius: 32px;
    background: var(--brand-soft);
  }
  .label {
    position: absolute;
    inset: 0 1rem 0 68px;
    display: grid;
    place-items: center;
    text-align: center;
    line-height: 1.25;
    color: var(--ink-2);
    transition: opacity 0.15s;
  }
  .handle {
    position: relative; /* above the trail */
    display: grid;
    place-items: center;
    width: 56px;
    height: 56px;
    border-radius: 50%;
    background: var(--brand);
    color: var(--brand-ink);
    touch-action: none;
    transition: transform 0.2s ease-out;
  }
  .handle:not(.keys) {
    outline: none;
  }
  /* What the finger has passed, up to the handle's far edge. */
  .trail {
    position: absolute;
    inset: 0 auto 0 0;
    border-radius: 32px;
    background: linear-gradient(to right, color-mix(in srgb, var(--brand) 25%, transparent), color-mix(in srgb, var(--brand) 65%, transparent));
    transition:
      width 0.2s ease-out,
      opacity 0.2s;
  }
  .handle.dragging,
  .trail.dragging {
    transition: none;
  }
</style>
