<script>
  import { ArrowLeft, Globe, Pencil, Wallet, FolderOpen } from '@lucide/svelte';
  import { api } from '../lib/api.js';
  import { link } from '../lib/router.svelte.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { dateTime, fullName, relative } from '../lib/format.js';
  import SiteStatus from './SiteStatus.svelte';

  let { user, plan, onedit } = $props();
  let sites = $state(null);
  let payments = $state(null);
  let siteError = $state(null);
  let paymentError = $state(null);

  $effect(() => {
    const id = user.id;
    let active = true;
    Promise.all([api.get('/sysusers'), api.get('/sites')])
      .then(([owners, list]) => {
        const owned = new Set(owners.filter(o => o.panel_user_id === id).map(o => o.id));
        if (active) sites = list.filter(s => owned.has(s.owner_id));
      })
      .catch(e => { if (active) siteError = e; });
    api.get('/billing/clients/' + id + '/payments')
      .then(p => { if (active) payments = p; })
      .catch(e => { if (active) paymentError = e; });
    return () => { active = false; };
  });
</script>

<div class="page">
  <a href="/users" use:link class="back"><ArrowLeft size={16}/>{t('nav.users')}</a>
  <div class="page-head">
    <div>
      <h2>{fullName(user) || user.login}</h2>
      <div class="small muted">{[user.login, user.role === 'reseller' && t('users.role.reseller'), user.email, user.phone].filter(Boolean).join(' · ')}</div>
    </div>
    <button class="btn" onclick={onedit}><Pencil size={16}/>{t('users.edit')}</button>
  </div>
  <div class="layout">
    <section class="panel">
      <div class="panel-head"><h2><Globe size={18}/>{t('ui.client_sites')}</h2></div>
      <div class="panel-body">
        {#if siteError}<div class="callout crit">{errorText(siteError)}</div>
        {:else if !sites}{t('loading')}
        {:else}
          {#each sites as site (site.id)}
            <div class="entry">
              <a href="/sites/{site.id}" use:link>{site.domain}</a>
              <SiteStatus {site}/>
              <a class="btn ghost icon sm" aria-label={t('ui.files') + ' · ' + site.domain} use:link
                href={`/files?owner=${encodeURIComponent(site.owner)}&path=${encodeURIComponent('www/' + site.doc_root)}`}><FolderOpen size={17}/></a>
            </div>
          {:else}<span class="muted">{t('ui.no_sites')}</span>{/each}
        {/if}
      </div>
    </section>
    <section class="panel">
      <div class="panel-head"><h2>{t('ui.resources')}</h2></div>
      <div class="panel-body">
        <div class="entry"><span>{t('plans.col.plan')}</span><strong>{plan?.name || '—'}</strong></div>
        <div class="entry"><span>{t('users.col.status')}</span>{t('users.status.' + user.status)}</div>
        <div class="entry"><span>{t('users.col.last')}</span>{relative(user.last_login_at)}</div>
      </div>
    </section>
  </div>
  <section class="panel">
    <div class="panel-head">
      <h2><Wallet size={18}/>{t('bill.history')}</h2>
      <a class="btn sm" href="/billing?client={user.id}" use:link>{t('nav.billing')}</a>
    </div>
    <div class="panel-body">
      {#if paymentError}<div class="callout crit">{errorText(paymentError)}</div>
      {:else if !payments}{t('loading')}
      {:else}
        {#each payments.slice(0, 5) as p}
          <div class="entry"><span>{dateTime(p.created_at)}</span><strong>{(p.amount / 100).toFixed(2)} {p.currency}</strong></div>
        {:else}<span class="muted">{t('bill.no_payments')}</span>{/each}
      {/if}
    </div>
  </section>
</div>
<style>
  .panel-head h2,.back,.entry {display:flex;align-items:center;gap:.65rem}
  .page-head h2 {font:700 1.4rem var(--font-display)}
  .layout {display:grid;grid-template-columns:minmax(0,1.6fr) minmax(0,1fr);gap:1rem}
  .entry {flex-wrap:wrap;min-height:42px;overflow-wrap:anywhere}
  .entry + .entry {border-top:1px solid var(--line)}
  .entry > :first-child {margin-right:auto}
  .page-head {overflow-wrap:anywhere}
  @media(max-width:1100px){.layout {grid-template-columns: minmax(0,1fr)}}
</style>
