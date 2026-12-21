<script>
  // Loads the interface of installed modules (their ui/main.js, from the
  // package the agent checked) and tells them where the user is.
  //
  //   export default function mount({ root, name, api, lang, path, navigate, toast, errorText }) {
  //     return { update({ lang, path }) {}, destroy() {} };
  //   }
  //
  // root is a shadow root: styles do not mix, the panel's CSS variables work.
  // A module asks its own process at /api/modules/NAME/app/…
  import { api } from '../lib/api.js';
  import { i18n, errorText, t } from '../lib/i18n.svelte.js';
  import { route, navigate } from '../lib/router.svelte.js';
  import { session } from '../lib/session.svelte.js';
  import { toast } from '../lib/toast.svelte.js';

  import { modulePage } from '../lib/siteModules.js';
  let { page = '', embedded = null } = $props();
  let failed = $state(false);
  let loading = $state(true);
  let host;
  const live = new Map(); // name@version -> { el, app }

  $effect(() => {
    const want = new Set((session.modules || []).filter(m => page ? m.name === page && modulePage(m) : !modulePage(m)).map((m) => `${m.name}@${m.version}`));
    for (const [key, m] of live) {
      if (want.has(key)) continue;
      m.gone = true;
      m.app?.destroy?.();
      m.el.remove();
      live.delete(key);
    }
    for (const key of want) if (!live.has(key)) start(key);
  });

  async function start(key) {
    failed = false;
    const [name, version] = key.split('@');
    const m = { el: document.createElement('div'), app: null, gone: false };
    live.set(key, m);
    host.append(m.el);
    try {
      const mod = await import(/* @vite-ignore */ `/api/modules/${name}/app/ui/main.js?v=${version}`);
      if (m.gone) return;
      m.app = mod.default({ root: m.el.attachShadow({ mode: 'open' }), name, api, embedded, lang: i18n.lang, path: route.path + route.search, navigate, toast, errorText });
    } catch (e) {
      if (!m.gone) failed = true;
      console.error('module ' + name, e); // the panel works without it
    }
    if (!m.gone) loading = false;
  }

  $effect(() => {
    const at = { lang: i18n.lang, path: route.path + route.search };
    for (const m of live.values()) m.app?.update?.(at);
  });
  $effect(() => () => {
    for (const m of live.values()) {
      m.gone = true;
      m.app?.destroy?.();
    }
    live.clear();
  });
</script>

{#if failed && page}<p class="page" role="alert">{i18n.lang === 'uk' ? 'Не вдалося відкрити модуль. Оновіть сторінку.' : 'Could not open the module. Reload this page.'}</p>{/if}
{#if loading && page}<p class="page muted" role="status">{t('loading')}</p>{/if}
<div class:page={page && !embedded} bind:this={host}></div>
