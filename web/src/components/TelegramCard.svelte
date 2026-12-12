<script>
  import { Send, Link2Off, BellRing, Bot, LoaderCircle } from '@lucide/svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { session } from '../lib/session.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import { confirmAction } from './Confirm.svelte';

  const isAdmin = $derived(session.user?.role === 'admin' && !session.user?.impersonator);

  let me = $state(null);
  let bot = $state(null); // the server's bot, for administrators
  let token = $state('');
  let botError = $state('');
  let busy = $state(false);
  let waiting = $state(false);
  let poll;

  async function load() {
    try {
      me = await api.get('/profile/telegram');
      if (isAdmin) bot = await api.get('/telegram');
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }
  load();
  $effect(() => () => clearInterval(poll));

  async function saveBot(e) {
    e.preventDefault();
    busy = true;
    botError = '';
    try {
      await api.put('/telegram', { token: token.trim() });
      token = '';
      await load();
      toast(t('tg.bot_saved'));
    } catch (err) {
      botError = errorText(err);
    } finally {
      busy = false;
    }
  }
  async function removeBot() {
    if (!(await confirmAction(t('tg.bot_remove_confirm'), t('tg.bot_remove'), true))) return;
    await api.del('/telegram');
    load();
  }

  async function link() {
    try {
      const { url } = await api.post('/profile/telegram/link');
      window.open(url, '_blank', 'noopener');
      waiting = true;
      clearInterval(poll);
      let n = 0;
      poll = setInterval(async () => {
        me = await api.get('/profile/telegram');
        if (me.linked || ++n > 150) {
          clearInterval(poll);
          waiting = false;
        }
      }, 3000);
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }
  async function unlink() {
    if (!(await confirmAction(t('tg.unlink_confirm'), t('tg.unlink'), true))) return;
    await api.del('/profile/telegram');
    load();
  }
  async function test() {
    try {
      await api.post('/profile/telegram/test');
      toast(t('tg.test_sent'));
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }
  async function toggle(cat, on) {
    const muted = new Set(me.muted);
    if (on) muted.delete(cat);
    else muted.add(cat);
    me.muted = [...muted];
    await api.put('/profile/telegram', { muted: me.muted });
  }
</script>

<section class="panel">
  <div class="panel-head"><h2><Send size={17} aria-hidden="true" /> Telegram</h2></div>
  <div class="panel-body body">
    {#if !me}
      <p class="muted">{t('loading')}</p>
    {:else if !me.bot}
      {#if isAdmin}
        <p>{t('tg.setup_intro')}</p>
        <ol class="steps">
          <li>{@html t('tg.setup_1')}</li>
          <li>{t('tg.setup_2')}</li>
          <li>{t('tg.setup_3')}</li>
        </ol>
        <form class="tokenrow" onsubmit={saveBot}>
          <label class="field grow">
            <span>{t('tg.token')}</span>
            <input bind:value={token} required autocomplete="off" spellcheck="false" placeholder="123456789:AA…" />
          </label>
          <button class="btn primary" disabled={busy}>{#if busy}<LoaderCircle size={15} class="spin" aria-hidden="true" />{/if}{t('tg.connect_bot')}</button>
        </form>
        {#if botError}<p class="error" role="alert">{botError}</p>{/if}
      {:else}
        <p class="muted">{t('tg.no_bot')}</p>
      {/if}
    {:else}
      {#if me.linked}
        <p class="ok"><BellRing size={16} aria-hidden="true" /> {t('tg.linked_as', { n: me.linked.name })}</p>
        <fieldset class="cats">
          <legend>{t('tg.cats')}</legend>
          {#each me.cats as c}
            <label class="check">
              <input type="checkbox" checked={!me.muted.includes(c)} onchange={(e) => toggle(c, e.target.checked)} />
              <span><strong>{t('tg.cat.' + c)}</strong> <span class="muted small">{t('tg.cat_hint.' + c)}</span></span>
            </label>
          {/each}
        </fieldset>
        <div class="acts">
          <a class="btn" href="https://t.me/{me.bot}" target="_blank" rel="noopener"><Bot size={15} aria-hidden="true" />@{me.bot}</a>
          <button class="btn" onclick={test}><Send size={15} aria-hidden="true" />{t('tg.test')}</button>
          <button class="btn ghost danger-text" onclick={unlink}><Link2Off size={15} aria-hidden="true" />{t('tg.unlink')}</button>
        </div>
      {:else}
        <p>{t('tg.intro', { b: me.bot })}</p>
        <div class="acts">
          <button class="btn primary" onclick={link}><Send size={15} aria-hidden="true" />{t('tg.link')}</button>
          {#if waiting}<span class="muted small wait"><LoaderCircle size={14} class="spin" aria-hidden="true" />{t('tg.waiting')}</span>{/if}
        </div>
      {/if}
      {#if isAdmin && bot}
        <p class="muted small admin">
          {t('tg.bot_info', { b: bot.bot, n: bot.linked })}
          <button class="linkbtn" onclick={removeBot}>{t('tg.bot_remove')}</button>
        </p>
      {/if}
    {/if}
  </div>
</section>

<style>
  h2 {
    display: inline-flex;
    align-items: center;
    gap: 0.5rem;
  }
  .body {
    display: grid;
    gap: 0.9rem;
  }
  .body p {
    margin: 0;
  }
  .steps {
    margin: 0;
    padding-left: 1.3rem;
    display: grid;
    gap: 0.3rem;
  }
  .tokenrow {
    display: flex;
    gap: 0.8rem;
    align-items: flex-end;
    flex-wrap: wrap;
  }
  .grow {
    flex: 1 1 16rem;
  }
  .ok {
    display: flex;
    align-items: center;
    gap: 0.4rem;
    color: var(--good-text);
  }
  .cats {
    border: 0;
    margin: 0;
    padding: 0;
    display: grid;
    gap: 0.5rem;
  }
  .cats legend {
    font-weight: 600;
    margin-bottom: 0.4rem;
  }
  .check {
    display: flex;
    gap: 0.6rem;
    align-items: flex-start;
  }
  .check input {
    margin-top: 0.2rem;
    width: 16px;
    height: 16px;
    min-height: 16px;
    accent-color: var(--brand);
  }
  .acts {
    display: flex;
    gap: 0.5rem;
    flex-wrap: wrap;
    align-items: center;
  }
  .wait {
    display: inline-flex;
    gap: 0.4rem;
    align-items: center;
  }
  .admin {
    border-top: 1px solid var(--line);
    padding-top: 0.8rem;
  }
  .linkbtn {
    all: unset;
    cursor: pointer;
    color: var(--crit-text);
    margin-left: 0.4rem;
    text-decoration: underline;
  }
  .error {
    color: var(--crit-text);
  }
</style>
