<script>
  import { onMount } from 'svelte';
  import { Copy, Send, CircleAlert, Check, ArrowUp, ArrowDown, BellOff, CreditCard, LoaderCircle } from '@lucide/svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import { dateTime } from '../lib/format.js';
  import { confirmAction } from './Confirm.svelte';
  import PlanCard from './PlanCard.svelte';

  // A client's plan, invoices and how to pay; the plans to change to.
  // Shared by the panel's Payment page and the billing site.
  let { data, reload, profileHref = '/notices', portal = false, only = '' } = $props();

  const day = (ts) => new Date(ts * 1000).toLocaleDateString('uk-UA');
  const money = (v, cur = data.currency) => ((v || 0) / 100).toLocaleString('uk-UA', { maximumFractionDigits: 2 }) + ' ' + (cur || '');
  const left = $derived(data.paid_until ? Math.floor((data.paid_until - Date.now() / 1000) / 86400) : null);
  const requested = new URLSearchParams(location.search).get('invoice');
  const open = $derived(data.invoices.filter((i) => i.status === 'unpaid' || i.status === 'claimed')
    .sort((a,b) => Number(b.number === requested) - Number(a.number === requested)));
  const closed = $derived(data.invoices.filter((i) => i.status === 'paid'));
  const current = $derived(data.plans.find((p) => p.id === data.plan_id));

  let claiming = $state(null); // the invoice whose "paid" form is open
  let note = $state('');
  let busy = $state(false);

  // ---- paying online ----
  const ways = (inv) => data.online?.[inv.currency] || [];
  const manual = () => data.manual !== false;
  let going = $state(''); // the button pressed
  let back = $state(''); // what came of the payment they return from
  const charged = (inv, o) => (Math.ceil((inv.amount * o.rate) - 1e-6) / 100).toLocaleString('uk-UA', { maximumFractionDigits: 2 }) + ' ' + ({ UAH: 'грн', USD: '$', EUR: '€' }[o.currency] || o.currency);

  async function payOnline(inv, o) {
    going = inv.id + o.name;
    try {
      const r = await api.post(`/billing/invoices/${inv.id}/pay`, { provider: o.name, portal });
      location.href = r.url;
    } catch (err) {
      going = '';
      toast(errorText(err), 'error');
      if (err.code === 'invoice_closed') reload();
    }
  }

  // A press of "Back" in the browser brings the page as it was left.
  onMount(() => {
    if (requested) {
      document.querySelector('.invoices .requested')?.scrollIntoView({ block: 'center' });
    }
    const shown = (e) => e.persisted && (going = '');
    addEventListener('pageshow', shown);
    return () => removeEventListener('pageshow', shown);
  });

  // Back from the payment page: ask until the money is seen, for a while.
  onMount(() => {
    const id = new URLSearchParams(location.search).get('pay');
    if (!/^\d+$/.test(id || '')) return;
    history.replaceState(history.state, '', location.pathname);
    back = 'wait';
    let alive = true;
    (async () => {
      for (let i = 0; alive && i < 10; i++) {
        let status = 'created';
        try {
          status = (await api.post(`/billing/attempts/${id}/check`)).status;
        } catch (err) {
          if (err.code === 'not_found') {
            back = '';
            return;
          }
        }
        if (status === 'paid' || status === 'review' || status === 'test') {
          back = status;
          await reload();
          return;
        }
        if (status === 'declined' || status === 'failed') {
          back = 'declined';
          return;
        }
        await new Promise((r) => setTimeout(r, 3000));
      }
      if (alive) back = 'later';
    })();
    return () => (alive = false);
  });

  async function claim(e) {
    e.preventDefault();
    busy = true;
    try {
      await api.post(`/billing/invoices/${claiming.id}/claim`, { note });
      toast(t('pay.sent'));
      claiming = null;
      note = '';
      await reload();
    } catch (err) {
      toast(errorText(err), 'error');
    } finally {
      busy = false;
    }
  }

  async function choose(p) {
    const up = current && p.price > current.price;
    const text = !current || !data.paid_until || left < 0 ? t('pay.choose_new', { p: p.name }) : up ? t('pay.choose_up', { p: p.name }) : p.id === data.plan_id ? t('pay.choose_keep') : t('pay.choose_down', { p: p.name, d: day(data.paid_until) });
    if (!(await confirmAction(text, t('pay.choose_go')))) return;
    try {
      const r = await api.post('/billing/me/plan', { plan_id: p.id });
      toast(r.invoice ? t('pay.invoice_made', { n: r.invoice.number }) : t('saved'));
      await reload();
    } catch (err) {
      if (err.code === 'plan_too_small') toast(t('pay.too_small', { what: err.message.split(',').map((k) => t('limit.' + k)).join(', ') }), 'error');
      else toast(errorText(err), 'error');
    }
  }
  function copy() {
    navigator.clipboard?.writeText(data.message).then(() => toast(t('copied')));
  }
</script>

{#if data.suspended}
  <div class="callout {data.paid_until ? 'crit' : 'warn'}" role="alert"><CircleAlert size={18} aria-hidden="true" /> {t(data.paid_until ? 'pay.suspended' : 'pay.first')}</div>
{/if}

{#if back}
  <div class="callout {back === 'paid' ? 'ok' : back === 'declined' ? 'crit' : 'warn'}" role="status">
    {#if back === 'wait'}<LoaderCircle size={16} class="spin" aria-hidden="true" />{/if}
    {t('pay.back.' + back)}
  </div>
{/if}

{#if only !== 'plans'}
<section class="panel panel-body summary">
  <div>
    <span class="muted small">{t('pay.plan')}</span>
    <strong>{data.plan || '—'}</strong>
    {#if data.price}<span class="muted small">{money(data.price)} / {t('bill.month')}</span>{/if}
    {#if data.plan_next}<span class="small next">{t('pay.next_plan', { p: data.plan_next, d: day(data.paid_until) })}</span>{/if}
  </div>
  <div>
    <span class="muted small">{t('pay.paid_until')}</span>
    <strong class:crit={left !== null && left < 0} class:warn={left !== null && left >= 0 && left <= 7}>{data.paid_until ? day(data.paid_until) : '—'}</strong>
    {#if left !== null}<span class="muted small">{left >= 0 ? t('bill.days_left', { n: left }) : t('bill.overdue', { n: -left })}</span>{/if}
  </div>
</section>

{#if data.channels && data.channels.length === 0}
  <div class="callout warn"><BellOff size={16} aria-hidden="true" /> <span>{t('pay.no_channel')} {#if profileHref}<a href={profileHref}>{t('pay.no_channel_link')}</a>{:else}{t('pay.no_channel_where')}{/if}</span></div>
{/if}

<section class="panel">
  <div class="panel-head"><h2>{t('pay.invoices')}</h2></div>
  {#if requested && !open.some(i => i.number === requested)}
    <p class="callout warn">{t('pay.link_closed')}</p>
  {/if}
  {#if open.length === 0}
    <p class="panel-body muted">{t('pay.no_invoices')}</p>
  {:else}
    <ul class="invoices">
      {#each open as inv (inv.id)}
        <li class:requested={inv.number === requested}>
          <div class="inv-main">
            <strong>{t('pay.invoice_n', { n: inv.number })}</strong>
            <span>{t('pay.kind.' + inv.kind, { p: inv.plan_name })}{#if inv.kind !== 'change'}, {t('bill.n_months', { n: inv.months })}{/if}</span>
            {#if inv.period_to}<span class="muted small">{t('pay.period', { a: day(Math.max(inv.period_from, inv.created_at)), b: day(inv.period_to) })}</span>{/if}
          </div>
          <div class="inv-sum">
            <strong>{money(inv.amount, inv.currency)}</strong>
            {#if inv.status === 'claimed'}
              <span class="chip wait"><Check size={13} aria-hidden="true" /> {t('pay.claimed')}</span>
            {:else if manual()}
              <button class="btn sm" class:primary={!ways(inv).length} onclick={() => ((claiming = inv), (note = ''))}><Send size={14} aria-hidden="true" />{t('pay.done')}</button>
            {:else if !ways(inv).length}
              <span class="small warn">{t('err.pay_online.off')}</span>
            {/if}
          </div>
          {#if ways(inv).length && inv.status === 'unpaid'}
            <div class="online">
              {#each ways(inv) as o (o.name)}
                <button class="btn primary" disabled={!!going} onclick={() => payOnline(inv, o)}>
                  {#if going === inv.id + o.name}<LoaderCircle size={16} class="spin" aria-hidden="true" />{:else}<CreditCard size={16} aria-hidden="true" />{/if}
                  {t('pay.with', { p: o.label })}{#if o.rate !== 1}&nbsp;· {charged(inv, o)}{/if}{#if o.test}&nbsp;({t('paym.test')}){/if}
                </button>
              {/each}
            </div>
          {/if}
          {#if claiming?.id === inv.id}
            <form class="claim" onsubmit={claim}>
              <p class="muted small">{t('pay.done_hint')}</p>
              <label class="field">
                <span>{t('pay.note')}</span>
                <input bind:value={note} maxlength="300" placeholder={t('pay.note_ph')} />
              </label>
              <div class="acts">
                <button class="btn primary" disabled={busy}>{t('pay.done_confirm', { n: inv.number })}</button>
                <button class="btn" type="button" onclick={() => (claiming = null)}>{t('cancel')}</button>
              </div>
            </form>
          {/if}
        </li>
      {/each}
    </ul>
  {/if}
</section>

{#if manual() && open.some((i) => i.status === 'unpaid')}
  <section class="panel">
    <div class="panel-head">
      <h2>{t('pay.how')}</h2>
      <button class="btn sm ghost" onclick={copy}><Copy size={15} aria-hidden="true" /> {t('copy')}</button>
    </div>
    <div class="panel-body">
      <pre class="msg">{data.message}</pre>
      <p class="muted small">{t('pay.mention_number')}</p>
    </div>
  </section>
{/if}

{/if}

{#if data.plans.length && only !== 'pay'}
  <section class="panel">
    <div class="panel-head"><h2>{t('pay.plans')}</h2></div>
    <div class="panel-body plans">
      {#each [...data.plans].sort((a, b) => a.price - b.price) as p (p.id)}
        <PlanCard plan={p} currency={data.currency} current={p.id === data.plan_id}>
          {#if p.id === data.plan_id && !data.plan_next}
            <span class="chip">{t('pay.current')}</span>
          {:else if p.id === data.plan_id}
            <button class="btn sm" onclick={() => choose(p)}>{t('pay.keep_current')}</button>
          {:else}
            <button class="btn sm" class:primary={!current || p.price > current.price} onclick={() => choose(p)}>
              {#if current && p.price > current.price}<ArrowUp size={14} aria-hidden="true" />{:else if current}<ArrowDown size={14} aria-hidden="true" />{/if}
              {current ? t('pay.switch') : t('pay.choose')}
            </button>
          {/if}
        </PlanCard>
      {/each}
    </div>
  </section>
{/if}

{#if (closed.length || data.payments.length) && only !== 'plans'}
  <section class="panel">
    <div class="panel-head"><h2>{t('pay.history')}</h2></div>
    <ul class="panel-body hist">
      {#each data.payments as p}
        <li>
          <span>{dateTime(p.created_at)}</span>
          <span>{p.note ? p.note + ' · ' : ''}{t('bill.n_months', { n: p.months })}, {money(p.amount, p.currency)}</span>
          <span class="muted small">{t('bill.until', { d: day(p.paid_until) })}</span>
        </li>
      {/each}
    </ul>
  </section>
{/if}

<style>
  .summary {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(200px, 1fr));
    gap: 1rem;
  }
  .summary div {
    display: grid;
    gap: 0.15rem;
  }
  .summary strong {
    font-family: var(--font-display);
    font-size: 1.5rem;
    font-weight: 500;
  }
  .next {
    color: var(--warn-text);
  }
  .invoices {
    list-style: none;
    margin: 0;
    padding: 0;
  }
  .invoices li {
    display: grid;
    grid-template-columns: minmax(0, 1fr) auto;
    gap: 0.6rem 1rem;
    padding: 0.9rem 1.1rem;
    border-top: 1px solid var(--line);
  }
  .invoices li:first-child {
    border-top: 0;
  }
  .invoices li.requested {
    background: var(--brand-soft);
    box-shadow: inset 3px 0 var(--brand);
  }
  .inv-main,
  .inv-sum {
    display: grid;
    gap: 0.15rem;
  }
  .inv-sum {
    justify-items: end;
    align-content: start;
  }
  .callout.ok {
    border-color: var(--good);
  }
  .online {
    grid-column: 1 / -1;
    display: flex;
    flex-wrap: wrap;
    gap: 0.5rem;
  }
  .claim {
    grid-column: 1 / -1;
    display: grid;
    gap: 0.6rem;
    padding: 0.8rem;
    border: 1px solid var(--line);
    border-radius: var(--r);
  }
  .claim p {
    margin: 0;
  }
  .acts {
    display: flex;
    gap: 0.5rem;
    flex-wrap: wrap;
  }
  .chip {
    display: inline-flex;
    align-items: center;
    gap: 0.3rem;
    padding: 0.15rem 0.55rem;
    border-radius: 999px;
    background: var(--surface-2);
    border: 1px solid var(--line);
    font-size: 0.8rem;
  }
  .chip.wait {
    color: var(--good-text);
  }
  .msg {
    margin: 0 0 0.5rem;
    white-space: pre-wrap;
    overflow-wrap: anywhere;
    font: inherit;
  }
  .plans {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(220px, 1fr));
    gap: 0.8rem;
  }
  .hist {
    list-style: none;
    margin: 0;
    display: grid;
    gap: 0.6rem;
  }
  .hist li {
    display: grid;
    gap: 0.1rem;
  }
  .crit {
    color: var(--crit-text);
  }
  .warn {
    color: var(--warn-text);
  }
  @media (max-width: 560px) {
    .invoices li {
      grid-template-columns: minmax(0, 1fr);
    }
    .inv-sum {
      justify-items: start;
    }
  }
</style>
