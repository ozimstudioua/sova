<script>
  // Which notices come to this user and where. All of them on the page
  // Notifications; on other pages only those about that page (cats).
  import { BellRing } from '@lucide/svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { link } from '../lib/router.svelte.js';
  import { session } from '../lib/session.svelte.js';
  import { toast } from '../lib/toast.svelte.js';

  let { cats = null } = $props();

  const isAdmin = $derived(session.user?.role === 'admin');
  // Where each is dealt with, and those that only administrators get.
  const pages = { security: '/profile', sites: '/sites', files: '/watch', deploy: '/sites', server: '/services', backups: '/backups', ssl: '/ssl', updates: '/update', billing: '/billing' };
  const forAdmin = ['server', 'updates'];

  let tg = $state(null);
  let mail = $state(null);
  async function load() {
    try {
      [tg, mail] = await Promise.all([api.get('/profile/telegram'), api.get('/profile/mail')]);
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }
  load();

  const rows = $derived((tg?.cats || []).filter((c) => (cats ? cats.includes(c) : true) && (isAdmin || !forAdmin.includes(c))));
  const byMail = $derived(!!(mail?.available && mail.email));
  const hint = (c) => t(c === 'security' && isAdmin ? 'tg.cat_hint.security_admin' : 'tg.cat_hint.' + c);
  const href = (c) => (c === 'billing' && !isAdmin ? (session.user?.role === 'reseller' ? '/billingpro' : '/payment') : pages[c]);

  async function setTg(c, on) {
    const muted = new Set(tg.muted);
    on ? muted.delete(c) : muted.add(c);
    tg.muted = [...muted];
    await save('/profile/telegram', { muted: tg.muted });
  }
  async function setMail(c, on) {
    const set = new Set(mail.on);
    on ? set.add(c) : set.delete(c);
    mail.on = [...set];
    await save('/profile/mail', { on: mail.on });
  }
  async function save(path, body) {
    try {
      await api.put(path, body);
    } catch (e) {
      toast(errorText(e), 'error');
      load();
    }
  }
</script>

{#if tg && mail && rows.length}
  <section class="panel" data-aside={cats ? '' : undefined}>
    <div class="panel-head">
      <h2><BellRing size={17} aria-hidden="true" /> {cats ? t('ntc.here') : t('ntc.title')}</h2>
      {#if cats}<a class="small" href="/notices" use:link>{t('ntc.all')}</a>{/if}
    </div>
    <div class="panel-body">
      <table>
        <thead>
          <tr>
            <th scope="col"><span class="sr-only">{t('ntc.about')}</span></th>
            <th scope="col">Telegram</th>
            <th scope="col">{t('nav.mail')}</th>
          </tr>
        </thead>
        <tbody>
          {#each rows as c (c)}
            <tr>
              <th scope="row">
                {#if cats}<strong>{t('tg.cat.' + c)}</strong>{:else}<a href={href(c)} use:link>{t('tg.cat.' + c)}</a>{/if}
                <span class="muted small">{hint(c)}</span>
              </th>
              <td><input type="checkbox" disabled={!tg.linked} checked={!!tg.linked && !tg.muted.includes(c)} onchange={(e) => setTg(c, e.target.checked)} aria-label="{t('tg.cat.' + c)}: Telegram" /></td>
              <td><input type="checkbox" disabled={!byMail} checked={byMail && mail.on.includes(c)} onchange={(e) => setMail(c, e.target.checked)} aria-label="{t('tg.cat.' + c)}: {t('nav.mail')}" /></td>
            </tr>
          {/each}
        </tbody>
      </table>
      {#if !tg.linked || !byMail}
        <p class="muted small off">
          {#if !tg.linked}<a href="/notices?go=telegram" use:link>{t('ntc.no_tg')}</a>{/if}
          {#if !byMail}<a href="/notices?go=mailn.title" use:link>{t('ntc.no_mail')}</a>{/if}
        </p>
      {/if}
    </div>
  </section>
{/if}

<style>
  h2 {
    display: inline-flex;
    align-items: center;
    gap: 0.5rem;
  }
  table {
    width: 100%;
    border-collapse: collapse;
  }
  th,
  td {
    padding: 0.55rem 0;
    border-top: 1px solid var(--line);
    text-align: center;
    font-weight: 400;
  }
  thead th {
    border-top: 0;
    padding-top: 0;
    width: 5.5rem;
    font-size: 0.8125rem;
    color: var(--ink-3);
  }
  thead th:first-child {
    width: auto;
  }
  tbody th {
    text-align: left;
    padding-right: 0.75rem;
  }
  tbody th .small {
    display: block;
  }
  input {
    width: 18px;
    height: 18px;
    min-height: 18px;
    accent-color: var(--brand);
  }
  .off {
    display: flex;
    flex-wrap: wrap;
    gap: 0.3rem 1.2rem;
    margin: 0.6rem 0 0;
  }
  @media (max-width: 480px) {
    thead th {
      width: 4.2rem;
    }
  }
</style>
