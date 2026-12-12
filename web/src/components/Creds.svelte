<script>
  import { Copy } from '@lucide/svelte';
  import { t } from '../lib/i18n.svelte.js';
  import { toast } from '../lib/toast.svelte.js';

  // How to sign in to the files: SFTP (or SSH) and FTP, with one password.
  let { login, password = '', mode = 'sftp', port = 22, ftp = false } = $props();

  const rows = $derived([
    [t('db.host'), location.hostname],
    ...(mode !== 'none' ? [[mode === 'shell' ? 'SSH / SFTP' : 'SFTP', String(port), t('db.port')]] : []),
    ...(ftp ? [['FTP', '21', t('db.port')]] : []),
    [t('db.user'), login],
    ...(password ? [[t('db.password'), password]] : []),
  ]);
  async function copy(v) {
    try {
      await navigator.clipboard.writeText(v);
      toast(t('copied'));
    } catch {
      /* clipboard needs HTTPS; the value stays visible */
    }
  }
</script>

<dl class="creds">
  {#each rows as [k, v, pre]}
    <div>
      <dt>{k}</dt>
      <dd>{#if pre}<span class="muted small">{pre}</span>{/if}<code>{v}</code><button type="button" class="btn ghost sm icon" onclick={() => copy(v)} aria-label="{t('copy')}: {k}"><Copy size={14} aria-hidden="true" /></button></dd>
    </div>
  {/each}
</dl>
{#if password}<p class="callout small">{t('db.creds_once')}</p>{/if}

<style>
  .creds {
    display: grid;
    gap: 0.35rem;
    margin: 0;
  }
  .creds div {
    display: grid;
    grid-template-columns: 7.5rem 1fr;
    align-items: center;
    gap: 0.5rem;
  }
  dt {
    color: var(--ink-2);
    font-size: 0.875rem;
  }
  dd {
    display: flex;
    align-items: center;
    gap: 0.4rem;
    margin: 0;
  }
  code {
    overflow-wrap: anywhere;
  }
</style>
