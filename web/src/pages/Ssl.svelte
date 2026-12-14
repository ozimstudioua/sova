<script>
  import NoticeTable from '../components/NoticeTable.svelte';
  import { ShieldCheck, ShieldOff, ShieldAlert, Clock } from '@lucide/svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { link } from '../lib/router.svelte.js';
  import { dateTime } from '../lib/format.js';

  let list = $state(null);
  let error = $state(null);
  api
    .get('/certificates')
    .then((l) => (list = l))
    .catch((e) => (error = e));

  function certState(c) {
    if (!c) return 'none';
    if (c.status === 'awaiting_dns') return 'dns';
    if (c.status === 'pending' || c.status === 'removing') return 'pending';
    if (c.not_after > 0) {
      const days = (c.not_after * 1000 - Date.now()) / 86400000;
      if (days < 0) return 'expired';
      if (days < 14 || c.status === 'error') return 'attention';
      return 'ok';
    }
    return c.status === 'error' ? 'failed' : 'none';
  }
  const days = (c) => Math.floor((c.not_after * 1000 - Date.now()) / 86400000);
  const icons = { ok: ShieldCheck, attention: ShieldAlert, expired: ShieldAlert, failed: ShieldAlert, dns: Clock, pending: Clock, none: ShieldOff };
  const counts = $derived(
    list ? { ok: list.filter((x) => certState(x.certificate) === 'ok').length, total: list.length } : null
  );
</script>

<div class="page">
  <div class="page-head">
    <p>{t('ssl.intro')}</p>
  </div>
  {#if error}<div class="callout crit" role="alert">{errorText(error)}</div>{/if}
  {#if list && list.length === 0}
    <div class="panel panel-body muted">{t('ssl.no_sites')}</div>
  {:else if list}
    <p class="summary">{t('ssl.summary', { n: counts.ok, total: counts.total })}</p>
    <div class="panel">
      <table class="table">
        <thead>
          <tr>
            <th>{t('sites.col.domain')}</th>
            <th>{t('sites.col.status')}</th>
            <th>{t('ssl.col.issuer')}</th>
            <th>{t('ssl.col.until')}</th>
          </tr>
        </thead>
        <tbody>
          {#each list as it (it.site_id)}
            {@const st = certState(it.certificate)}
            {@const Icon = icons[st]}
            <tr>
              <td><a class="domain" href="/sites/{it.site_id}?tab=ssl" use:link>{it.domain}</a></td>
              <td data-label={t('sites.col.status')}>
                <span class="st {st}"><Icon size={16} aria-hidden="true" />{t('ssl.state.' + st)}</span>
              </td>
              <td data-label={t('ssl.col.issuer')}>
                {#if it.certificate?.not_after > 0}{it.certificate.kind === 'letsencrypt' ? "Let's Encrypt" : it.certificate.issuer || t('ssl.custom')}{:else}<span class="muted">—</span>{/if}
              </td>
              <td data-label={t('ssl.col.until')}>
                {#if it.certificate?.not_after > 0}
                  {dateTime(it.certificate.not_after)} <span class="muted small">({t('ssl.days_left', { n: days(it.certificate) })})</span>
                {:else}<span class="muted">—</span>{/if}
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
  {:else if !error}
    <p class="muted">{t('loading')}</p>
  {/if}
  <NoticeTable cats={['ssl']} />
</div>

<style>
  .summary {
    color: var(--ink-2);
  }
  .domain {
    font-weight: 600;
    color: var(--ink);
    text-decoration: none;
    overflow-wrap: anywhere;
  }
  .domain:hover {
    color: var(--brand);
    text-decoration: underline;
  }
  .st {
    display: inline-flex;
    align-items: center;
    gap: 0.4rem;
    font-weight: 500;
    color: var(--ink-3);
  }
  .st.ok {
    color: var(--good-text);
  }
  .st.attention,
  .st.dns {
    color: var(--warn-text);
  }
  .st.expired,
  .st.failed {
    color: var(--crit-text);
  }
</style>
