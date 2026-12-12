<script>
  import { HardDrive, Server, Cloud } from '@lucide/svelte';
  let { type, size = 20 } = $props();
  const Icon = $derived({ local: HardDrive, sftp: Server }[type] || Cloud);
</script>

{#if type === 'dropbox'}
  <svg width={size} height={size} viewBox="0 0 24 24" aria-hidden="true" fill="#0061ff"><path d="M6 2 0 6l6 4 6-4zM18 2l-6 4 6 4 6-4zM0 14l6 4 6-4-6-4zM18 10l-6 4 6 4 6-4zM6 19.3l6 4 6-4-6-4z" /></svg>
{:else if type === 'gdrive'}
  <svg width={size} height={size} viewBox="0 0 24 24" aria-hidden="true"><path fill="#0f9d58" d="M8 2.5 0 16.3l4 6.9 8-13.8z" /><path fill="#ffcd40" d="M8 2.5h8l8 13.8h-8z" /><path fill="#4285f4" d="M8 16.3h16l-4 6.9H4z" /></svg>
{:else}
  <Icon {size} aria-hidden="true" />
{/if}

<style>
  svg {
    flex: none;
  }
</style>
