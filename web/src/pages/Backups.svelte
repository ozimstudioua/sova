<script>
  import AdminBackups from './AdminBackups.svelte';
  import ClientBackups from './ClientBackups.svelte';
  import { session } from '../lib/session.svelte.js';
</script>

{#if session.user?.role === 'admin'}<AdminBackups />{:else}<ClientBackups />{/if}
