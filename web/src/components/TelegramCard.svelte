<script>
  import { Send, Link2Off, BellRing, Bot, LoaderCircle } from '@lucide/svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { session } from '../lib/session.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import { confirmAction } from './Confirm.svelte';

  // cats: the list of notices here too; onlink: the chat was linked or unlinked.
  let { cats = true, onlink } = $props();

  const isAdmin = $derived(session.user?.role === 'admin' && !session.user?.impersonator);

  let me = $state(null);
  let bot = $state(null); // the server's bot, for administrators
  let token = $state('');
  let name = $state('');
  let sendOnly = $state(false);
  let chat = $state('');
  let code = $state('');
  let codeSent = $state(false);
  let linkError = $state('');
  let botError = $state('');
  let busy = $state(false);
  let waiting = $state(false);
  let poll;

  async function load() {
    try {
      me = await api.get('/profile/telegram');
      if (isAdmin) {
        bot = await api.get('/telegram');
        name = bot.name || bot.host;
        sendOnly = bot.send_only;
      }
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
      const fresh = !me.bot;
      // The host's own name is not stored: it follows the server.
      await api.put('/telegram', { token: token.trim(), name: name.trim() === bot.host ? '' : name.trim(), send_only: sendOnly });
      token = '';
      await load();
      toast(t(fresh ? 'tg.bot_saved' : 'tg.settings_saved'));
    } catch (err) {
      botError = errorText(err);
    } finally {
      busy = false;
    }
  }
  async function removeBot() {
    if (!(await confirmAction(t('tg.bot_remove_confirm'), t('tg.bot_remove'), true))) return;
    await api.del('/telegram');
    await load();
    onlink?.();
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
          if (me.linked) onlink?.();
        }
      }, 3000);
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }
  async function sendCode(e) {
    e.preventDefault();
    busy = true;
    linkError = '';
    try {
      await api.post('/profile/telegram/code', { chat: chat.trim() });
      code = '';
      codeSent = true;
    } catch (err) {
      linkError = errorText(err);
    } finally {
      busy = false;
    }
  }
  async function confirmCode(e) {
    e.preventDefault();
    busy = true;
    linkError = '';
    try {
      await api.post('/profile/telegram/confirm', { code: code.trim() });
      codeSent = false;
      await load();
      onlink?.();
    } catch (err) {
      linkError = errorText(err);
    } finally {
      busy = false;
    }
  }
  async function unlink() {
    if (!(await confirmAction(t('tg.unlink_confirm'), t('tg.unlink'), true))) return;
    await api.del('/profile/telegram');
    await load();
    onlink?.();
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

{#snippet shared()}
  <label class="field">
    <span>{t('tg.name')}</span>
    <input bind:value={name} maxlength="60" autocomplete="off" />
  </label>
  <label class="check">
    <input type="checkbox" bind:checked={sendOnly} />
    <span><strong>{t('tg.send_only')}</strong> <span class="muted small">{t('tg.send_only_hint')}</span></span>
  </label>
{/snippet}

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
        <form class="botform" onsubmit={saveBot}>
          <label class="field">
            <span>{t('tg.token')}</span>
            <input bind:value={token} required autocomplete="off" spellcheck="false" placeholder="123456789:AA…" />
          </label>
          {@render shared()}
          <button class="btn primary" disabled={busy}>{#if busy}<LoaderCircle size={15} class="spin" aria-hidden="true" />{/if}{t('tg.connect_bot')}</button>
        </form>
        {#if botError}<p class="error" role="alert">{botError}</p>{/if}
      {:else}
        <p class="muted">{t('tg.no_bot')}</p>
      {/if}
    {:else}
      {#if me.linked}
        <p class="ok"><BellRing size={16} aria-hidden="true" /> {t('tg.linked_as', { n: me.linked.name })}</p>
        {#if cats}
        <fieldset class="cats">
          <legend>{t('tg.cats')}</legend>
          {#each me.cats as c}
            <label class="check">
              <input type="checkbox" checked={!me.muted.includes(c)} onchange={(e) => toggle(c, e.target.checked)} />
              <span><strong>{t('tg.cat.' + c)}</strong> <span class="muted small">{t('tg.cat_hint.' + c)}</span></span>
            </label>
          {/each}
        </fieldset>
        {/if}
        <div class="acts">
          <a class="btn" href="https://t.me/{me.bot}" target="_blank" rel="noopener"><Bot size={15} aria-hidden="true" />@{me.bot}</a>
          <button class="btn" onclick={test}><Send size={15} aria-hidden="true" />{t('tg.test')}</button>
          <button class="btn ghost danger-text" onclick={unlink}><Link2Off size={15} aria-hidden="true" />{t('tg.unlink')}</button>
        </div>
      {:else if me.send_only}
        <ol class="steps">
          <li>{t('tg.only_1', { b: me.bot })}</li>
          <li>{t('tg.only_2')}</li>
        </ol>
        <form class="tokenrow" onsubmit={sendCode}>
          <label class="field grow"><span>{t('tg.chat')}</span><input bind:value={chat} required inputmode="numeric" autocomplete="off" placeholder="123456789" /></label>
          <button class="btn" class:primary={!codeSent} disabled={busy}>{t('tg.send_code')}</button>
        </form>
        {#if codeSent}
          <form class="tokenrow" onsubmit={confirmCode}>
            <label class="field grow"><span>{t('tg.code')}</span><input bind:value={code} required inputmode="numeric" autocomplete="one-time-code" maxlength="6" /></label>
            <button class="btn primary" disabled={busy}>{t('tg.confirm')}</button>
          </form>
        {/if}
        {#if linkError}<p class="error" role="alert">{linkError}</p>{/if}
      {:else}
        <p>{t('tg.intro', { b: me.bot })}</p>
        <div class="acts">
          <button class="btn primary" onclick={link}><Send size={15} aria-hidden="true" />{t('tg.link')}</button>
          {#if waiting}<span class="muted small wait"><LoaderCircle size={14} class="spin" aria-hidden="true" />{t('tg.waiting')}</span>{/if}
        </div>
      {/if}
      {#if isAdmin && bot}
        {#if bot.conflict}<div class="callout warn" role="alert">{t('tg.conflict')}</div>{/if}
        <form class="botform admin" onsubmit={saveBot}>
          {@render shared()}
          <button class="btn" disabled={busy}>{t('save')}</button>
          {#if botError}<p class="error" role="alert">{botError}</p>{/if}
        </form>
        <p class="muted small">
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
  .botform {
    display: grid;
    gap: 0.9rem;
    justify-items: start;
  }
  .botform .field {
    width: 100%;
    max-width: 32rem;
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
