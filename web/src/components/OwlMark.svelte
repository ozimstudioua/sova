<script>
  let { size = 32, title = '' } = $props();
</script>

<svg
  class="owl"
  width={size}
  height={size}
  viewBox="0 0 32 32"
  role={title ? 'img' : 'presentation'}
  aria-label={title || undefined}
  aria-hidden={title ? undefined : 'true'}
>
  <path class="head" d="M6 4l5 5h10l5-5v14a10 10 0 0 1-10 10A10 10 0 0 1 6 18z" />
  <circle class="iris" cx="11.5" cy="16" r="4.2" />
  <circle class="iris" cx="20.5" cy="16" r="4.2" />
  <circle class="pupil" cx="11.5" cy="16" r="1.8" />
  <circle class="pupil" cx="20.5" cy="16" r="1.8" />
  <path class="iris" d="M14.6 21.5L16 24l1.4-2.5z" />
</svg>

<style>
  .owl {
    display: block;
    flex: none;
  }
  .head {
    fill: var(--brand);
  }
  .iris {
    fill: var(--amber);
  }
  .pupil {
    fill: #1b2333;
  }
</style>
