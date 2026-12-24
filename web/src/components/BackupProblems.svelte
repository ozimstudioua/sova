<script module>
  // What a backup run could not copy, and how its items are named.
  import { t } from '../lib/i18n.svelte.js';

  export const itemName = (it) => (['db', 'rdb', 'sdb'].includes(it.kind) ? it.db : it.kind === 'docker' ? it.app : it.domain) || '';

  export const itemKind = (it) => it.kind === 'site' || it.kind === 'ssite' ? t('bk.files')
    : it.kind === 'rdir' || it.kind === 'sdir' ? t('bk.src.folder')
    : it.kind === 'mail' || it.kind === 'smail' ? t('nav.mail') : it.kind === 'docker' ? 'Docker'
    : it.engine === 'mysql' ? 'MySQL' : 'PostgreSQL';

  // Failed first, then what had nothing to copy: they get lost among a hundred.
  const rank = (it) => (it.error ? 0 : it.missing ? 1 : 2);
  export const itemsOf = (b, domain) =>
    (b.items || []).filter((it) => !domain || (it.kind === 'site' && it.domain === domain)).sort((x, y) => rank(x) - rank(y));

  const countText = /^(\d+) of (\d+) items failed$/;

  export function reason(e) {
    if (e.includes('connect the account again')) return t('bk.c.reconnect');
    if (e === 'nothing could be backed up') return t('bk.err.nothing');
    let m = e.match(countText);
    if (m) return t('bk.err.count', { n: m[1], all: m[2] });
    m = e.match(/^the site folder (.+) is missing$/);
    return m ? t('bk.err.folder', { p: m[1] }) : e;
  }
</script>

<script>
  let { b, domain = '', open = false } = $props();
  const shown = 5;
  const failed = $derived(itemsOf(b, domain).filter((it) => it.error));
  // On one site's page the count of the whole run says nothing about the site.
  const summary = $derived(b.error && !(domain && countText.test(b.error)) ? reason(b.error) : '');
</script>

{#if summary || (failed.length && !open)}
  <div class="problems small">
    {#if summary}<p>{summary}</p>{/if}
    {#if failed.length && !open}
      <ul>
        {#each failed.slice(0, shown) as it}
          <li><strong>{itemName(it)}</strong> ({itemKind(it)}): {reason(it.error)}</li>
        {/each}
        {#if failed.length > shown}<li>{t('bk.err.more', { n: failed.length - shown })}</li>{/if}
      </ul>
    {/if}
  </div>
{/if}

<style>
  .problems {
    padding: 0 1.1rem 0.5rem 2.6rem;
    color: var(--crit-text);
    overflow-wrap: anywhere;
  }
  p,
  ul {
    margin: 0;
  }
  ul {
    padding: 0;
    list-style: none;
  }
</style>
