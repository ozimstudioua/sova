<script>
  import OwlMark from './OwlMark.svelte';
  import { brand } from '../lib/brand.svelte.js';
  let { size = 32 } = $props();
</script>

{#if brand.logo}
  <img class="logo" src={brand.logo} alt="" style="height:{size}px;max-width:{size * 4}px" />
{:else}
  <OwlMark {size} />
{/if}

<style>
  .logo {
    display: block;
    flex: none;
    object-fit: contain;
  }
</style>
