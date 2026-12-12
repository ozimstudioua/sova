<script>
  // Accounts the server did not let the panel change yet.
  import { CircleAlert } from '@lucide/svelte';
  import { api } from '../lib/api.js';
  import { t } from '../lib/i18n.svelte.js';

  let { tick = 0 } = $props(); // changes when there may be news
  let list = $state([]);
  $effect(() => {
    tick;
    // Changes are applied in the background: look once they had their time.
    let alive = true;
    const look = () => api.get('/access/pending').then((x) => alive && (list = x), () => {});
    look();
    const later = setTimeout(look, 4000);
    return () => {
      alive = false;
      clearTimeout(later);
    };
  });
</script>

{#if list.length}
  <div class="callout crit" role="alert">
    <CircleAlert size={18} aria-hidden="true" />
    <div>
      {t('access.pending')}
      <ul>
        {#each list as o (o.owner)}
          <li>{t('access.pending_row', { o: o.login && o.login !== o.owner ? `${o.owner} (${o.login})` : o.owner, m: t('access.' + o.mode), w: t('access.' + o.wanted) })} <span class="small muted">{o.error}</span></li>
        {/each}
      </ul>
    </div>
  </div>
{/if}

<style>
  ul {
    margin: 6px 0 0;
    padding-left: 18px;
  }
  li {
    overflow-wrap: anywhere;
  }
</style>
