<script module>
  export const palette = $state({ open: false });
</script>

<script>
  import { Search, Globe, Database, Network, Mail, AtSign, HardDriveUpload, Clock, User, FolderOpen, Package, Archive, Cog, CornerDownLeft, ScrollText, ShieldCheck, Code } from '@lucide/svelte';
  import { api } from '../lib/api.js';
  import { t } from '../lib/i18n.svelte.js';
  import { navigate } from '../lib/router.svelte.js';
  import { allItems, visible } from '../lib/nav.js';
  import { session } from '../lib/session.svelte.js';

  const icons = { site: Globe, db: Database, zone: Network, maildomain: Mail, mailbox: AtSign, ftp: HardDriveUpload, cron: Clock, user: User, owner: FolderOpen, plan: Package, backup: Archive, service: Cog, logs: ScrollText, ssl: ShieldCheck, php: Code };

  let q = $state('');
  let index = $state([]);
  let loadedAt = 0;
  let sel = $state(0);
  let input = $state();
  let listEl = $state();

  async function refresh() {
    if (Date.now() - loadedAt < 30000) return;
    try {
      index = await api.get('/search');
      loadedAt = Date.now();
    } catch {
      /* pages still work */
    }
  }

  $effect(() => {
    if (palette.open) {
      q = '';
      sel = 0;
      refresh();
      queueMicrotask(() => input?.focus());
    }
  });

  // Ctrl+K / ⌘K anywhere, "/" outside fields.
  $effect(() => {
    const onKey = (e) => {
      if (!session.user) return;
      const typing = /^(INPUT|TEXTAREA|SELECT)$/.test(document.activeElement?.tagName) || document.activeElement?.isContentEditable;
      if ((e.key === 'k' || e.key === 'K' || e.key === 'л' || e.key === 'Л') && (e.ctrlKey || e.metaKey)) {
        e.preventDefault();
        palette.open = !palette.open;
      } else if (e.key === '/' && !typing && !palette.open) {
        e.preventDefault();
        palette.open = true;
      }
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  });

  const pages = $derived(
    allItems
      .filter((i) => visible(i, session.user))
      .map((i) => ({ type: 'page', label: t('nav.' + i.key), href: i.path, icon: i.icon, keys: i.key === 'backups' ? t('palette.keys.backups') : '' }))
  );
  // Settings inside a page that people look for by name.
  const inner = $derived(
    session.user?.role === 'admin' ? [{ type: 'page', label: t('bk.apps.button'), sub: t('nav.backups'), href: '/backups?setup=cloud', icon: Archive, keys: t('palette.keys.backups') }] : []
  );

  // A site also offers its tabs, so "shop logs" leads to the logs.
  function expand(list) {
    const out = [];
    for (const it of list) {
      out.push(it);
      if (it.type === 'site') {
        out.push({ ...it, type: 'logs', sub: t('palette.logs'), href: it.href + '?tab=logs', tab: true });
        out.push({ ...it, type: 'ssl', sub: 'SSL', href: it.href + '?tab=ssl', tab: true });
        out.push({ ...it, type: 'php', sub: 'PHP', href: it.href + '?tab=php', tab: true });
      }
    }
    return out;
  }

  // Each word must appear; earlier and whole-word matches rank higher.
  function score(it, words) {
    const label = it.label.toLowerCase();
    const hay = (label + ' ' + (it.sub || '') + ' ' + (it.keys || '') + ' ' + t('palette.type.' + it.type)).toLowerCase();
    let sc = 0;
    for (const w of words) {
      const i = hay.indexOf(w);
      if (i < 0) return -1;
      sc += label.startsWith(w) ? 30 : label.includes(w) ? 15 : 5;
    }
    if (it.tab) sc -= words.length > 1 ? 0 : 20;
    if (it.type === 'page') sc += 3;
    return sc;
  }

  const results = $derived.by(() => {
    const words = q.trim().toLowerCase().split(/\s+/).filter(Boolean);
    const all = pages.concat(inner, expand(index));
    if (!words.length) return pages.slice(0, 12);
    return all
      .map((it) => ({ it, sc: score(it, words) }))
      .filter((x) => x.sc >= 0)
      .sort((a, b) => b.sc - a.sc)
      .slice(0, 30)
      .map((x) => x.it);
  });

  $effect(() => {
    results;
    sel = 0;
  });

  function go(it) {
    palette.open = false;
    navigate(it.href);
  }
  function onInputKey(e) {
    if (e.key === 'ArrowDown') {
      e.preventDefault();
      sel = Math.min(sel + 1, results.length - 1);
      scrollSel();
    } else if (e.key === 'ArrowUp') {
      e.preventDefault();
      sel = Math.max(sel - 1, 0);
      scrollSel();
    } else if (e.key === 'Enter' && results[sel]) {
      e.preventDefault();
      go(results[sel]);
    } else if (e.key === 'Escape') {
      palette.open = false;
    }
  }
  function scrollSel() {
    queueMicrotask(() => listEl?.querySelector('[aria-selected="true"]')?.scrollIntoView({ block: 'nearest' }));
  }
</script>

{#if palette.open}
  <div class="backdrop" onclick={() => (palette.open = false)} aria-hidden="true"></div>
  <div class="palette" role="dialog" aria-modal="true" aria-label={t('palette.title')}>
    <div class="field">
      <Search size={18} aria-hidden="true" />
      <input
        bind:this={input}
        bind:value={q}
        onkeydown={onInputKey}
        placeholder={t('palette.placeholder')}
        role="combobox"
        aria-expanded="true"
        aria-controls="palette-list"
        aria-activedescendant={results[sel] ? 'pal-' + sel : undefined}
        autocomplete="off"
        spellcheck="false"
      />
      <kbd>Esc</kbd>
    </div>
    <ul id="palette-list" role="listbox" bind:this={listEl}>
      {#each results as it, i (it.type + it.href + it.label + i)}
        {@const Icon = it.icon || icons[it.type] || Search}
        <!-- svelte-ignore a11y_click_events_have_key_events (the search field above takes the keys) -->
        <li id="pal-{i}" role="option" aria-selected={i === sel} onmousemove={() => (sel = i)} onclick={() => go(it)}>
          <Icon size={17} aria-hidden="true" />
          <span class="label">{it.label}{#if it.tab}<span class="arrow"> › </span>{it.sub}{/if}</span>
          {#if it.sub && !it.tab}<span class="sub muted small">{it.sub}</span>{/if}
          <span class="type muted small">{t('palette.type.' + it.type)}</span>
          {#if i === sel}<CornerDownLeft size={14} class="enter" aria-hidden="true" />{/if}
        </li>
      {:else}
        <li class="none muted">{t('palette.none')}</li>
      {/each}
    </ul>
    <p class="hint muted small">{t('palette.hint')}</p>
  </div>
{/if}

<style>
  .backdrop {
    position: fixed;
    inset: 0;
    background: rgb(0 0 0 / 0.45);
    z-index: 90;
  }
  .palette {
    position: fixed;
    z-index: 91;
    top: 12vh;
    left: 50%;
    transform: translateX(-50%);
    width: min(640px, calc(100vw - 1.5rem));
    max-height: 70vh;
    display: flex;
    flex-direction: column;
    background: var(--surface);
    border: 1px solid var(--line-strong);
    border-radius: var(--r-lg, 14px);
    box-shadow: 0 20px 60px rgb(0 0 0 / 0.35);
    overflow: hidden;
  }
  .field {
    display: flex;
    align-items: center;
    gap: 0.7rem;
    padding: 0.4rem 1rem;
    border-bottom: 1px solid var(--line);
    color: var(--ink-3);
  }
  .field input {
    flex: 1;
    border: 0;
    background: none;
    font-size: 1.05rem;
    padding: 0.6rem 0;
    outline: none;
    color: var(--ink);
  }
  .field input:focus {
    outline: none;
  }
  kbd {
    font-size: 0.72rem;
    border: 1px solid var(--line-strong);
    border-radius: 5px;
    padding: 0.1rem 0.35rem;
  }
  ul {
    list-style: none;
    margin: 0;
    padding: 0.4rem;
    overflow: auto;
  }
  li {
    display: flex;
    align-items: center;
    gap: 0.7rem;
    padding: 0.55rem 0.7rem;
    border-radius: 8px;
    cursor: pointer;
    color: var(--ink-2);
  }
  li[aria-selected='true'] {
    background: var(--brand-soft, var(--surface-2));
    color: var(--ink);
  }
  .label {
    font-weight: 500;
    color: var(--ink);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .arrow {
    color: var(--ink-3);
  }
  .sub {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    min-width: 0;
  }
  .type {
    margin-left: auto;
    white-space: nowrap;
  }
  li :global(.enter) {
    flex: none;
    color: var(--ink-3);
  }
  .none {
    cursor: default;
  }
  .hint {
    margin: 0;
    padding: 0.5rem 1rem;
    border-top: 1px solid var(--line);
  }
  @media (max-width: 560px) {
    .palette {
      top: 0.75rem;
      max-height: 80vh;
    }
    .type {
      display: none;
    }
    .hint {
      display: none;
    }
  }
</style>
