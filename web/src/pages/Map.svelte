<script>
  // Where everything is: every page of the menu in a sentence, with the
  // settings inside it. The settings come from the quick search's list.
  import { Search } from '@lucide/svelte';
  import { palette } from '../components/Palette.svelte';
  import { menu, itemName, itemHint, visible } from '../lib/nav.js';
  import { settings, siteSettings } from '../lib/searchIndex.js';
  import { link } from '../lib/router.svelte.js';
  import { session } from '../lib/session.svelte.js';
  import { t } from '../lib/i18n.svelte.js';

  const inside = $derived.by(() => {
    const m = {};
    for (const s of settings(t, session.user, session.billing, [])) {
      if (!s.key || s.key.startsWith('addon.')) continue;
      const path = s.href.split('?')[0];
      (m[path] ||= []).push({ label: s.label, href: path + '?go=' + s.key });
    }
    return m;
  });
  const groups = $derived(
    menu()
      .map((g) => ({ key: g.key === 'clients' && session.user?.role !== 'admin' ? 'personal' : g.key, items: g.items.filter((i) => i.key !== 'map' && visible(i, session.user)) }))
      .filter((g) => g.items.length)
  );
  // The tabs of a site's page with what is on each.
  const tabs = $derived.by(() => {
    const m = new Map();
    for (const [title, tab] of siteSettings) m.set(tab, [...(m.get(tab) || []), t(title)]);
    return [...m];
  });
</script>

<div class="page">
  <div class="page-head">
    <p>{t('map.intro')}</p>
    <button class="btn" onclick={() => (palette.open = true)}><Search size={16} aria-hidden="true" />{t('palette.title')}</button>
  </div>
  {#each groups as g (g.key)}
    <section>
      <h2>{t('nav.group.' + g.key)}</h2>
      <div class="cards">
        {#each g.items as i (i.path)}
          <div class="panel card">
            <h3><i.icon size={18} strokeWidth={1.75} aria-hidden="true" /> <a href={i.path} use:link>{itemName(i)}</a></h3>
            <p class="muted small">{itemHint(i)}</p>
            {#if inside[i.path]}
              <ul>
                {#each inside[i.path] as s (s.href)}<li><a href={s.href} use:link>{s.label}</a></li>{/each}
              </ul>
            {/if}
            {#if i.key === 'sites'}
              <p class="small"><strong>{t('map.site')}</strong></p>
              <ul class="tabs">
                {#each tabs as [tab, list] (tab)}<li><strong>{t('site.tab.' + tab)}</strong>: {list.join(', ')}</li>{/each}
              </ul>
            {/if}
          </div>
        {/each}
      </div>
    </section>
  {/each}
</div>

<style>
  section > h2 {
    margin: 0 0 0.7rem;
  }
  .cards {
    columns: 3 280px;
    column-gap: 1rem;
  }
  .card {
    break-inside: avoid;
    margin: 0 0 1rem;
    padding: 1rem;
    display: grid;
    gap: 0.5rem;
  }
  h3 {
    margin: 0;
    display: flex;
    align-items: center;
    gap: 0.5rem;
    font-size: 1rem;
  }
  p {
    margin: 0;
  }
  ul {
    list-style: none;
    margin: 0;
    padding: 0;
    display: flex;
    flex-wrap: wrap;
    gap: 0.35rem 0.9rem;
    font-size: 0.875rem;
  }
  .tabs {
    display: grid;
    color: var(--ink-2);
  }
</style>
