<script>
  import { onDestroy, tick } from 'svelte';
  import { ArrowLeft, Send, LoaderCircle, Check, FileDown, LifeBuoy } from '@lucide/svelte';
  import FilePick, { packed } from './FilePick.svelte';
  import TicketTell from './TicketTell.svelte';
  import TicketStatus from './TicketStatus.svelte';
  import { confirmAction } from './Confirm.svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { dateTime, bytes } from '../lib/format.js';
  import { link } from '../lib/router.svelte.js';
  import { session } from '../lib/session.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import { refreshSystem } from '../lib/health.svelte.js';

  let { id } = $props();
  let data = $state(null);
  let error = $state('');
  let body = $state('');
  let files = $state([]);
  let busy = $state(false);
  let tg = $state(false);
  let mail = $state(false);
  let end;
  let count = 0;

  async function load() {
    try {
      const d = await api.get('/support/' + id);
      if (!data) {
        tg = d.ticket.notify_tg;
        mail = d.ticket.notify_mail;
      }
      data = d;
      error = '';
      if (d.ticket.unread) refreshSystem(); // the number in the menu goes
      if (count && d.messages.length > count) tick().then(() => end?.scrollIntoView({ block: 'nearest', behavior: 'smooth' }));
      count = d.messages.length;
    } catch (e) {
      error = errorText(e);
    }
  }
  // Quicker while something of ours is on its way.
  let turn = 0;
  const timer = setInterval(() => {
    if (document.hidden) return;
    const waits = data?.messages.some((m) => m.state === 'sending') && !data.ticket.error;
    if (++turn % (waits ? 1 : 5) === 0) load();
  }, 2000);
  onDestroy(() => clearInterval(timer));
  load();

  const ticket = $derived(data?.ticket);
  const problem = $derived(!ticket?.error ? '' : ['offline', 'too_many'].includes(ticket.error) ? ticket.error : 'refused');
  const picture = (f) => /\.(png|jpe?g|gif|webp)$/i.test(f.name);
  // Addresses in plain text, as links.
  const parts = (s) => s.split(/(https?:\/\/[^\s<>"]*[^\s<>".,;:!?)])/);

  async function send(e) {
    e.preventDefault();
    busy = true;
    try {
      await api.post(`/support/${id}/messages`, { body, files: await packed(files) });
      body = '';
      files = [];
      await load();
    } catch (e) {
      toast(errorText(e), 'error', 7000);
    }
    busy = false;
  }
  async function close() {
    if (!(await confirmAction(t('sup.close_confirm'), t('sup.close')))) return;
    try {
      await api.post(`/support/${id}/close`);
      toast(t('sup.closed'));
    } catch (e) {
      toast(errorText(e), 'error', 7000);
    }
    load();
  }
  async function tell() {
    try {
      await api.patch('/support/' + id, { notify_tg: tg, notify_mail: mail });
      toast(t('saved'));
    } catch (e) {
      toast(errorText(e), 'error', 7000);
    }
  }
</script>

<a class="back" href="/support" use:link><ArrowLeft size={16} aria-hidden="true" />{t('sup.back')}</a>

{#if error}<div class="callout crit" role="alert">{error}</div>{/if}
{#if ticket}
  <section class="panel">
    <div class="panel-head">
      <div class="title">
        <h2>{ticket.subject}</h2>
        <p class="muted small">
          {ticket.number ? `№${ticket.number} · ` : ''}{t('sup.k.' + ticket.kind)}{ticket.area_name ? ' · ' + ticket.area_name : ''} · {dateTime(ticket.created_at)}
        </p>
      </div>
      <div class="acts">
        <TicketStatus {ticket} />
        {#if ticket.status !== 'closed'}<button class="btn sm" onclick={close}><Check size={15} aria-hidden="true" />{t('sup.close')}</button>{/if}
      </div>
    </div>
    {#if problem}<div class="callout warn note" role="status">{t('sup.e.' + problem)}</div>{/if}

    <ol class="talk" aria-live="polite">
      {#each data.messages as m (m.id)}
        <li class:theirs={m.side === 'support'}>
          <div class="who small">
            {#if m.side === 'support'}<LifeBuoy size={14} aria-hidden="true" /><strong>{t('sup.support')}</strong>{:else}<strong>{m.login === session.user?.login ? t('sup.me') : m.login}</strong>{/if}
            <span class="muted">{m.state === 'sent' ? dateTime(m.created_at) : t('sup.m.' + m.state)}</span>
          </div>
          <div class="bubble">
            {#if m.body}<p>{#each parts(m.body) as p, i}{#if i % 2}<a href={p} target="_blank" rel="noopener noreferrer nofollow">{p}</a>{:else}{p}{/if}{/each}</p>{/if}
            {#each m.files as f (f.id)}
              {#if picture(f)}
                <a href="/api/support/files/{f.id}" target="_blank" rel="noopener"><img src="/api/support/files/{f.id}" alt={f.name} loading="lazy" /></a>
              {:else}
                <a class="file" href="/api/support/files/{f.id}" download={f.name}><FileDown size={16} aria-hidden="true" /><span>{f.name}</span><span class="muted small">{bytes(f.size)}</span></a>
              {/if}
            {/each}
          </div>
        </li>
      {/each}
      <li class="end" bind:this={end} aria-hidden="true"></li>
    </ol>

    <form class="reply" onsubmit={send}>
      <FilePick bind:files>
        <label class="field">
          <span>{t('sup.reply')}</span>
          <textarea bind:value={body} maxlength="10000" rows="4" required={!files.length}></textarea>
          <span class="hint">{ticket.status === 'closed' ? t('sup.reply_closed') : t('sup.secret')}</span>
        </label>
      </FilePick>
      <button class="btn primary" disabled={busy}>
        {#if busy}<LoaderCircle size={16} class="spin" aria-hidden="true" />{:else}<Send size={16} aria-hidden="true" />{/if}{t('sup.send')}
      </button>
    </form>
  </section>
  {#if ticket.mine}
    <section class="panel panel-body"><TicketTell channels={data.channels} bind:tg bind:mail onchange={tell} /></section>
  {/if}
{:else if !error}
  <p class="muted">{t('loading')}</p>
{/if}

<style>
  .back {
    display: inline-flex;
    align-items: center;
    gap: 0.4rem;
    justify-self: start;
  }
  .title {
    flex: 1 1 16rem;
    min-width: 0;
  }
  .title h2 {
    overflow-wrap: anywhere;
  }
  .title p {
    margin: 0.2rem 0 0;
  }
  .acts {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.6rem;
  }
  .note {
    margin: 1rem 1.1rem 0;
  }
  .talk {
    list-style: none;
    margin: 0;
    padding: 1.1rem;
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: 1rem;
  }
  li {
    display: grid;
    gap: 0.3rem;
    justify-items: end;
    justify-self: end;
    max-width: min(42rem, 88%);
    min-width: 0;
  }
  li.theirs {
    justify-items: start;
    justify-self: start;
  }
  li.end {
    height: 0;
    margin-top: -1rem;
  }
  .who {
    display: flex;
    align-items: center;
    gap: 0.4rem;
  }
  .bubble {
    display: grid;
    gap: 0.6rem;
    min-width: 0;
    max-width: 100%;
    padding: 0.7rem 0.95rem;
    border-radius: var(--r-lg) var(--r-sm) var(--r-lg) var(--r-lg);
    background: var(--brand-soft);
  }
  .theirs .bubble {
    border-radius: var(--r-sm) var(--r-lg) var(--r-lg) var(--r-lg);
    background: var(--surface-2);
    border: 1px solid var(--line);
  }
  .bubble p {
    margin: 0;
    white-space: pre-wrap;
    overflow-wrap: anywhere;
    line-height: 1.5;
  }
  img {
    display: block;
    max-width: 100%;
    max-height: 18rem;
    border-radius: var(--r-md);
  }
  .file {
    display: flex;
    align-items: center;
    gap: 0.45rem;
    overflow-wrap: anywhere;
  }
  .file :global(svg) {
    flex: none;
  }
  .reply {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: 0.9rem;
    padding: 1.1rem;
    border-top: 1px solid var(--line);
  }
  .reply > .btn {
    justify-self: start;
  }
  textarea {
    resize: vertical;
    line-height: 1.5;
  }
</style>
