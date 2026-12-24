<script>
  // Writing to SOVA's developer: the list of requests, a new one
  // (/support/new) and the talk in one of them (/support/ID).
  import { onDestroy } from 'svelte';
  import { Bug, CircleQuestionMark, Lightbulb, MessageCircle, ChevronRight, LifeBuoy } from '@lucide/svelte';
  import TicketForm from '../components/TicketForm.svelte';
  import TicketView from '../components/TicketView.svelte';
  import TicketStatus from '../components/TicketStatus.svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { relative } from '../lib/format.js';
  import { route, link } from '../lib/router.svelte.js';

  const kinds = [
    { key: 'bug', icon: Bug },
    { key: 'question', icon: CircleQuestionMark },
    { key: 'idea', icon: Lightbulb },
    { key: 'other', icon: MessageCircle },
  ];
  const icons = Object.fromEntries(kinds.map((k) => [k.key, k.icon]));
  const sub = $derived(route.path.split('/')[2] || '');

  let list = $state(null);
  let error = $state('');
  async function load() {
    try {
      list = (await api.get('/support')).tickets;
      error = '';
    } catch (e) {
      error = errorText(e);
    }
  }
  $effect(() => {
    if (!sub) load();
  });
  const timer = setInterval(() => !document.hidden && !sub && load(), 10000);
  onDestroy(() => clearInterval(timer));
</script>

<div class="page narrow">
  {#if sub === 'new'}
    <TicketForm {kinds} />
  {:else if /^\d+$/.test(sub)}
    {#key sub}<TicketView id={sub} />{/key}
  {:else}
    <div class="page-head"><p>{t('sup.intro')}</p></div>

    <section>
      <h2>{t('sup.new')}</h2>
      <div class="kinds">
        {#each kinds as k (k.key)}
          <a class="panel kind" href="/support/new?kind={k.key}" use:link>
            <span class="mark"><k.icon size={20} strokeWidth={1.75} aria-hidden="true" /></span>
            <span><strong>{t('sup.k.' + k.key)}</strong><span class="muted small block">{t('sup.kh.' + k.key)}</span></span>
          </a>
        {/each}
      </div>
    </section>

    {#if error}<div class="callout crit" role="alert">{error}</div>{/if}
    <section>
      <h2>{t('sup.mine')}</h2>
      {#if list?.length}
        <ul class="panel list">
          {#each list as x (x.id)}
            {@const Icon = icons[x.kind] || MessageCircle}
            <li>
              <a href="/support/{x.id}" use:link class:unread={x.unread}>
                <Icon size={18} strokeWidth={1.75} aria-hidden="true" />
                <span class="what">
                  <strong>{x.subject}</strong>
                  <span class="muted small block">{x.number ? `№${x.number} · ` : ''}{x.area_name || t('sup.k.' + x.kind)} · {relative(x.updated_at)}{x.mine ? '' : ' · ' + x.login}</span>
                </span>
                <TicketStatus ticket={x} />
                <span class="go"><ChevronRight size={17} aria-hidden="true" /></span>
              </a>
            </li>
          {/each}
        </ul>
      {:else if list}
        <div class="panel panel-body empty">
          <LifeBuoy size={26} aria-hidden="true" />
          <p>{t('sup.none')}</p>
        </div>
      {:else if !error}
        <p class="muted">{t('loading')}</p>
      {/if}
    </section>
  {/if}
</div>

<style>
  .narrow {
    max-width: 860px;
  }
  section {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: 0.8rem;
  }
  .kinds {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(100%, 18rem), 1fr));
    gap: 0.8rem;
  }
  .kind {
    display: flex;
    align-items: center;
    gap: 0.9rem;
    padding: 0.95rem 1.1rem;
    color: var(--ink);
    text-decoration: none;
  }
  .kind:hover {
    border-color: var(--brand);
  }
  .mark {
    display: grid;
    place-items: center;
    flex: none;
    width: 40px;
    height: 40px;
    border-radius: var(--r-md);
    background: var(--brand-soft);
    color: var(--brand);
  }
  .list {
    list-style: none;
    margin: 0;
    padding: 0;
    overflow: hidden;
  }
  li + li {
    border-top: 1px solid var(--line);
  }
  li a {
    display: flex;
    align-items: center;
    gap: 0.8rem;
    padding: 0.8rem 1.1rem;
    color: var(--ink);
    text-decoration: none;
  }
  li a:hover {
    background: var(--surface-2);
  }
  li a > :global(svg),
  .go {
    flex: none;
    display: flex;
    color: var(--ink-3);
  }
  .what {
    flex: 1;
    min-width: 0;
  }
  .what strong {
    font-weight: 500;
    overflow-wrap: anywhere;
  }
  .unread .what strong {
    font-weight: 700;
  }
  .unread {
    box-shadow: inset 3px 0 0 var(--amber);
  }
  .empty {
    display: grid;
    justify-items: center;
    gap: 0.6rem;
    text-align: center;
    color: var(--ink-3);
  }
  @media (max-width: 600px) {
    li a {
      flex-wrap: wrap;
    }
    .what {
      flex-basis: calc(100% - 2rem);
    }
    li a > :global(.st) {
      margin-left: 1.95rem;
    }
    .go {
      display: none;
    }
  }
</style>
