<script>
  import { onMount } from 'svelte';
  import { ArrowLeft, Send, LoaderCircle, ShieldCheck } from '@lucide/svelte';
  import FilePick, { packed } from './FilePick.svelte';
  import TicketTell from './TicketTell.svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { menu, menuItems, itemName, visible } from '../lib/nav.js';
  import { route, link, navigate } from '../lib/router.svelte.js';
  import { session } from '../lib/session.svelte.js';
  import { toast } from '../lib/toast.svelte.js';

  let { kinds } = $props();

  // What is typed stays while the person goes to look something up.
  const KEY = 'sova-ticket';
  const kept = (() => {
    try {
      return JSON.parse(sessionStorage.getItem(KEY)) || {};
    } catch {
      return {};
    }
  })();
  const q = new URLSearchParams(route.search);
  const from = q.get('from') || '';
  const asked = q.get('kind');

  let kind = $state(kinds.some((k) => k.key === asked) ? asked : kept.kind || 'bug');
  let area = $state(menuItems().some((i) => i.key === from) ? from : kept.area || '');
  let subject = $state(kept.subject || '');
  let body = $state(kept.body || '');
  let diag = $state(true);
  let tg = $state(false);
  let mail = $state(false);
  let files = $state([]);
  let form = $state(null);
  let error = $state('');
  let busy = $state(false);

  $effect(() => sessionStorage.setItem(KEY, JSON.stringify({ kind, area, subject, body })));

  const view = `${innerWidth}×${innerHeight}, ${document.documentElement.dataset.theme || 'light'}`;
  const page = from ? '/' + from : '';
  onMount(async () => {
    try {
      form = await api.get(`/support/new?page=${encodeURIComponent(page)}&view=${encodeURIComponent(view)}`);
      tg = !!form.channels.telegram;
      mail = !!form.channels.mail && !tg;
    } catch (e) {
      error = errorText(e);
    }
  });

  const groups = $derived(
    menu()
      .map((g) => ({ key: g.key, items: g.items.filter((i) => !['support', 'map', 'setup'].includes(i.key) && visible(i, session.user)) }))
      .filter((g) => g.items.length),
  );
  const bug = $derived(kind === 'bug');

  async function send(e) {
    e.preventDefault();
    busy = true;
    error = '';
    try {
      const at = menuItems().find((i) => i.key === area);
      const r = await api.post('/support', {
        kind,
        area,
        area_name: at ? itemName(at) : t('sup.area_other'),
        subject,
        body,
        files: await packed(files),
        diag,
        page,
        view,
        notify_tg: tg,
        notify_mail: mail,
      });
      sessionStorage.removeItem(KEY);
      toast(t('sup.sent'));
      navigate('/support/' + r.id, true);
    } catch (e) {
      error = errorText(e);
      busy = false;
    }
  }
</script>

<a class="back" href="/support" use:link><ArrowLeft size={16} aria-hidden="true" />{t('sup.back')}</a>

<form class="panel" onsubmit={send}>
  <div class="panel-head"><h2>{t('sup.new')}</h2></div>
  <div class="panel-body body">
    <div class="kinds" role="group" aria-label={t('sup.new')}>
      {#each kinds as k (k.key)}
        <button type="button" aria-pressed={kind === k.key} onclick={() => (kind = k.key)}><k.icon size={17} aria-hidden="true" />{t('sup.k.' + k.key)}</button>
      {/each}
    </div>

    <label class="field">
      <span>{t(bug ? 'sup.area' : 'sup.area_about')}</span>
      <select bind:value={area} required>
        <option value="" disabled>{t('sup.area_none')}</option>
        {#each groups as g (g.key)}
          <optgroup label={t('nav.group.' + g.key)}>
            {#each g.items as i (i.key)}<option value={i.key}>{itemName(i)}</option>{/each}
          </optgroup>
        {/each}
        <option value="other">{t('sup.area_other')}</option>
      </select>
    </label>

    <label class="field">
      <span>{t('sup.subject')}</span>
      <input bind:value={subject} required minlength="3" maxlength="120" placeholder={t(bug ? 'sup.subject_bug' : 'sup.subject_any')} />
    </label>

    <FilePick bind:files>
      <label class="field">
        <span>{t('sup.body')}</span>
        <textarea bind:value={body} required maxlength="10000" rows="8" placeholder={t(bug ? 'sup.body_bug' : 'sup.body_any')}></textarea>
        <span class="hint">{t('sup.secret')}</span>
      </label>
    </FilePick>

    <div class="share">
      <label class="check">
        <input type="checkbox" bind:checked={diag} />
        <span><strong>{t('sup.diag')}</strong> <span class="muted small block">{t('sup.diag_hint')}</span></span>
      </label>
      {#if diag && form}
        <details>
          <summary>{t('sup.diag_show')}</summary>
          <!-- svelte-ignore a11y_no_noninteractive_tabindex -->
          <pre tabindex="0">{JSON.stringify(form.diag, null, 2)}</pre>
        </details>
      {/if}
      <p class="muted small always"><ShieldCheck size={15} aria-hidden="true" />{t('sup.always')}</p>
    </div>

    {#if form}<TicketTell channels={form.channels} bind:tg bind:mail />{/if}

    {#if error}<div class="callout crit" role="alert">{error}</div>{/if}
    <button class="btn primary" disabled={busy}>
      {#if busy}<LoaderCircle size={16} class="spin" aria-hidden="true" />{:else}<Send size={16} aria-hidden="true" />{/if}{t('sup.send')}
    </button>
  </div>
</form>

<style>
  .back {
    display: inline-flex;
    align-items: center;
    gap: 0.4rem;
    justify-self: start;
  }
  .body {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: 1.1rem;
  }
  .body > .btn {
    justify-self: start;
  }
  .kinds {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(8.5rem, 1fr));
    gap: 0.5rem;
  }
  .kinds button {
    display: flex;
    align-items: center;
    justify-content: center;
    gap: 0.5rem;
    min-height: 42px;
    border: 1px solid var(--line-strong);
    border-radius: var(--r-md);
    background: var(--surface);
    color: var(--ink-2);
    font: inherit;
    font-weight: 500;
    cursor: pointer;
  }
  .kinds button:hover {
    background: var(--surface-2);
  }
  .kinds button[aria-pressed='true'] {
    border-color: var(--brand);
    background: var(--brand-soft);
    color: var(--brand);
  }
  textarea {
    resize: vertical;
    line-height: 1.5;
  }
  .share {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: 0.7rem;
    padding: 0.9rem 1rem;
    border: 1px solid var(--line);
    border-radius: var(--r-md);
    background: var(--surface-2);
  }
  summary {
    cursor: pointer;
    font-size: 0.875rem;
    color: var(--brand);
  }
  pre {
    max-height: 20rem;
    overflow: auto;
    margin: 0.6rem 0 0;
    padding: 0.8rem;
    border: 1px solid var(--line);
    border-radius: var(--r-sm);
    background: var(--surface);
    font-size: 0.78rem;
    line-height: 1.45;
  }
  .always {
    display: flex;
    gap: 0.45rem;
    margin: 0;
  }
  .always :global(svg) {
    flex: none;
    margin-top: 0.1rem;
  }
</style>
