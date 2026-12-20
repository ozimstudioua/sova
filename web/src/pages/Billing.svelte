<script>
  import { CalendarPlus, Bell, History, CalendarDays, LoaderCircle, Check, X, Receipt, UserPlus, Ban, Mail } from '@lucide/svelte';
  import { confirmAction } from '../components/Confirm.svelte';
  import Dialog from '../components/Dialog.svelte';
  import PayMethods from '../components/PayMethods.svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import { session } from '../lib/session.svelte.js';
  import { dateTime } from '../lib/format.js';

  import { route, link, navigate } from '../lib/router.svelte.js';
  import BillingReport from '../components/BillingReport.svelte';
  const reports = $derived(route.path === '/billing/report');
  const clientID = $derived(Number(new URLSearchParams(route.search).get('client')) || 0);
  let data = $state(null);
  // A shop's clients belong to its reseller: they stay out of view unless
  // asked for, so that nobody bills them by mistake.
  let scope = $state('own');
  const hasShops = $derived((data?.clients || []).some((c) => c.shop));
  const inScope = (c) => !c || scope === 'all' || (scope === 'shops') === !!c.shop;
  const clients = $derived((data?.clients || []).filter(c => clientID ? c.id === clientID : inScope(c)));
  let error = $state(null);
  let form = $state(null);
  let saving = $state(false);
  let formError = $state('');

  async function load() {
    try {
      data = await api.get('/billing');
      if (!form) form = { ...data.settings };
      error = null;
    } catch (e) {
      error = e;
    }
  }
  load();

  // One typed by hand before there was a list stays among the choices.
  const currencies = $derived.by(() => {
    const list = [['грн', 'bill.cur.uah'], ['$', 'bill.cur.usd'], ['€', 'bill.cur.eur']];
    const own = data?.settings.currency;
    return own && !list.some(([v]) => v === own) ? [...list, [own, '']] : list;
  });

  async function saveSettings(e) {
    e.preventDefault();
    if (form.currency !== data.settings.currency && !(await confirmAction(t('bill.currency_warn', { a: data.settings.currency, b: form.currency }), t('bill.currency_go', { b: form.currency })))) return;
    saving = true;
    formError = '';
    try {
      await api.put('/billing/settings', { ...form, remind_days: Number(form.remind_days) || 0, suspend_after: Number(form.suspend_after) || 0 });
      session.billing = form.enabled;
      toast(t('saved'));
      await load();
    } catch (err) {
      formError = errorText(err);
    } finally {
      saving = false;
    }
  }

  const now = () => Date.now() / 1000;
  const day = (ts) => new Date(ts * 1000).toLocaleDateString('uk-UA');
  const money = (v, cur = data?.settings.currency) => ((v || 0) / 100).toLocaleString('uk-UA', { maximumFractionDigits: 2 }) + ' ' + (cur || '');
  function standing(c) {
    if (!c.paid_until) return { cls: 'muted', text: t('bill.not_billed') };
    const left = Math.floor((c.paid_until - now()) / 86400);
    if (c.suspended) return { cls: 'crit', text: t('bill.suspended') };
    if (left < 0) return { cls: 'crit', text: t('bill.overdue', { n: -left }) };
    if (left <= (data.settings.remind_days || 7)) return { cls: 'warn', text: t('bill.days_left', { n: left }) };
    return { cls: 'ok', text: t('bill.days_left', { n: left }) };
  }

  // Recording a payment.
  let ext = $state(null);
  function openExtend(c) {
    ext = { c, months: 1, amount: (c.price || 0) / 100, amountTouched: false, note: '', error: '' };
  }
  function setMonths(m) {
    ext.months = m;
    if (!ext.amountTouched) ext.amount = ((ext.c.price || 0) * m) / 100;
  }
  function newUntil() {
    const from = Math.max(ext.c.paid_until || 0, now());
    const d = new Date(from * 1000);
    d.setMonth(d.getMonth() + ext.months);
    return d.toLocaleDateString('uk-UA');
  }
  async function saveExtend(e) {
    e.preventDefault();
    try {
      await api.post(`/billing/clients/${ext.c.id}/extend`, { months: ext.months, amount: Math.round(Number(ext.amount) * 100) || 0, note: ext.note });
      toast(t('bill.extended', { l: ext.c.login, d: newUntil() }));
      ext = null;
      load();
    } catch (err) {
      ext.error = errorText(err);
    }
  }

  // Setting the date by hand.
  let dateEd = $state(null);
  function openDate(c) {
    const d = c.paid_until ? new Date(c.paid_until * 1000) : new Date();
    dateEd = { c, value: d.toISOString().slice(0, 10), error: '' };
  }
  async function saveDate(e) {
    e.preventDefault();
    const ts = dateEd.value ? Math.floor(new Date(dateEd.value + 'T23:59:59').getTime() / 1000) : 0;
    try {
      await api.put(`/billing/clients/${dateEd.c.id}`, { paid_until: ts });
      dateEd = null;
      toast(t('saved'));
      load();
    } catch (err) {
      dateEd.error = errorText(err);
    }
  }
  async function stopBilling() {
    try {
      await api.put(`/billing/clients/${dateEd.c.id}`, { paid_until: 0 });
      dateEd = null;
      load();
    } catch (err) {
      dateEd.error = errorText(err);
    }
  }

  async function remind(c) {
    try {
      const r = await api.post(`/billing/clients/${c.id}/remind`);
      toast(t('bill.reminded', { v: r.sent }));
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }

  let hist = $state(null);
  async function openHistory(c) {
    try {
      hist = { c, list: await api.get(`/billing/clients/${c.id}/payments`) };
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }

  // ---- invoices ----
  const byId = $derived(new Map((data?.clients || []).map(c => [c.id, c])));
  const toCheck = $derived(data?.invoices.filter((i) => i.status === 'claimed' && inScope(byId.get(i.user_id))) || []);
  const unpaid = $derived(data?.invoices.filter((i) => i.status === 'unpaid' && inScope(byId.get(i.user_id))) || []);
  const shopCount = $derived((data?.clients || []).filter((c) => c.shop).length);
  const merchant = c => c?.shop ? t('bill.shop_owner', { name: c.shop_title || '#' + c.shop }) : t('bill.server_owner');
  let sending = $state(0);
  let issuing = $state(false);
  function mailResult(x, issued) {
    const prefix = issued ? t('pay.invoice_made', { n: x.number }) : x.number;
    const bad = x.mail_status && x.mail_status !== 'queued';
    toast(prefix + ' · ' + t('bill.mail.' + (x.mail_status || 'skip')), bad ? 'error' : 'ok', bad ? 9000 : 5000);
  }
  async function sendInvoice(i, c) {
    if (sending || !c?.email) return;
    const msg = t('bill.send_confirm', { n: i.number, email: c.email, owner: merchant(c), amount: money(i.amount, i.currency) });
    if (!(await confirmAction(msg, t('bill.send')))) return;
    sending = i.id;
    try {
      const x = await api.post(`/billing/invoices/${i.id}/send`, { number: i.number, shop: c.shop });
      mailResult(x, false);
      await load();
    } catch (err) {
      toast(errorText(err), 'error');
    } finally {
      sending = 0;
    }
  }
  async function invPaid(i) {
    const c = byId.get(i.user_id);
    const owner = c?.shop ? merchant(c) + '. ' : '';
    if (!(await confirmAction(owner + t('bill.inv_paid_confirm', { n: i.number, l: i.login, a: money(i.amount, i.currency) }), t('bill.inv_paid')))) return;
    try {
      await api.post(`/billing/invoices/${i.id}/paid`);
      toast(t('bill.inv_paid_done', { n: i.number }));
      load();
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }
  async function invReject(i) {
    try {
      await api.post(`/billing/invoices/${i.id}/reject`, { note: '' });
      toast(t('bill.inv_rejected'));
      load();
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }
  async function invCancel(i) {
    if (!(await confirmAction(t('bill.inv_cancel_confirm', { n: i.number }), t('bill.inv_cancel'), true))) return;
    try {
      await api.post(`/billing/invoices/${i.id}/cancel`);
      load();
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }
  let invForm = $state(null);
  // Paid plans of the server, for a client without one (or on a free one).
  let paidPlans = $state([]);
  async function openInvoice(c) {
    invForm = { c, months: 1, error: '', plan: 0, needPlan: !(c.price > 0), send: !!c.email && data.mail && data.settings.enabled };
    if (invForm.needPlan && !c.shop) {
      try {
        paidPlans = ((await api.get('/plans')).plans || []).filter((p) => p.price > 0);
      } catch {
        paidPlans = [];
      }
      if (invForm) invForm.plan = paidPlans[0]?.id || 0;
    }
  }
  async function issue(e) {
    e.preventDefault();
    if (issuing) return;
    issuing = true;
    try {
      if (invForm.needPlan) {
        if (!invForm.plan) return;
        await api.patch('/users/' + invForm.c.id, { plan_id: Number(invForm.plan) });
        invForm.needPlan = false;
      }
      const x = await api.post(`/billing/clients/${invForm.c.id}/invoice`, { months: invForm.months, send_email: invForm.send, shop: invForm.c.shop });
      mailResult(x, true);
      invForm = null;
      load();
    } catch (err) {
      invForm.error = errorText(err);
    } finally {
      issuing = false;
    }
  }

  // ---- orders ----
  const newOrders = $derived(data?.orders.filter((o) => o.status === 'new') || []);
  let accepted = $state(null);
  async function accept(o) {
    if (!(await confirmAction(t('bill.order_accept_confirm', { n: o.name, p: o.plan_name }), t('bill.order_accept')))) return;
    try {
      accepted = await api.post(`/billing/orders/${o.id}/accept`);
      load();
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }
  async function reject(o) {
    if (!(await confirmAction(t('bill.order_reject_confirm', { n: o.name }), t('bill.order_reject'), true))) return;
    try {
      await api.post(`/billing/orders/${o.id}/reject`);
      load();
    } catch (err) {
      toast(errorText(err), 'error');
    }
  }

  const preview = $derived(
    form
      ? form.message
          .replaceAll('{name}', t('bill.sample_name'))
          .replaceAll('{login}', 'client1')
          .replaceAll('{plan}', t('bill.sample_plan'))
          .replaceAll('{date}', new Date(Date.now() + 7 * 86400000).toLocaleDateString('uk-UA'))
          .replaceAll('{price}', '150 ' + (form.currency || ''))
      : '',
  );
</script>

<div class="page">
  <div class="page-head">
    <p>{t(reports ? 'rep.own_note' : 'bill.intro')}</p>
  </div>
  {#if !clientID}
    <div class="segmented tabs" role="tablist">
      <button role="tab" aria-selected={!reports} onclick={() => navigate('/billing')}>{t('rep.tab.manage')}</button>
      <button role="tab" aria-selected={reports} onclick={() => navigate('/billing/report')}>{t('rep.tab.report')}</button>
    </div>
  {/if}
  {#if reports && !clientID}
    <BillingReport endpoint="/billing/report" />
  {:else}
  {#if clientID}{@render clientList()}{/if}

  {#if error}
    <div class="callout crit" role="alert">{errorText(error)}</div>
  {/if}

  {#if data?.settings.enabled}
    {#key data.settings.currency}<PayMethods />{/key}
  {/if}

  {#if form}
    <form class="panel panel-body form settings" onsubmit={saveSettings}>
      <label class="check big">
        <input type="checkbox" bind:checked={form.enabled} />
        <span><strong>{t('bill.enable')}</strong><br /><span class="muted small">{t('bill.enable_hint')}</span></span>
      </label>
      <div class="grid3">
        <label class="field">
          <span>{t('bill.currency')}</span>
          <select bind:value={form.currency}>
            {#each currencies as [v, k]}<option value={v}>{k ? t(k) : v}</option>{/each}
          </select>
          {#if form.currency !== data.settings.currency}<span class="hint warn">{t('bill.currency_warn', { a: data.settings.currency, b: form.currency })}</span>{/if}
        </label>
        <label class="field">
          <span>{t('bill.remind_days')}</span>
          <input type="number" min="0" max="60" bind:value={form.remind_days} />
          <span class="hint">{t('bill.remind_hint')}</span>
        </label>
        <label class="field">
          <span>{t('bill.suspend_after')}</span>
          <input type="number" min="0" max="365" bind:value={form.suspend_after} />
          <span class="hint">{t('bill.suspend_hint')}</span>
        </label>
      </div>
      {#if data.pro}
        <label class="check">
          <input type="checkbox" bind:checked={form.resellers_only} />
          <span><strong>{t('bill.resellers_only')}</strong><br /><span class="muted small">{t('bill.resellers_only_hint')}</span></span>
        </label>
      {/if}
      {#if !(data.pro && form.resellers_only)}
        <label class="check">
          <input type="checkbox" bind:checked={form.orders} />
          <span><strong>{t('bill.orders_on')}</strong><br /><span class="muted small">{t(data.pro ? 'bill.orders_hint_pro' : 'bill.orders_hint')}</span></span>
        </label>
      {/if}
      <label class="field">
        <span>{t('bill.panel_url')}</span>
        <input type="url" bind:value={form.panel_url} placeholder="https://panel.example.com" autocomplete="off" />
        <span class="hint">{t('bill.panel_url_hint')}{#if !form.panel_url && data.panel_url} {t('bill.panel_url_auto', { u: data.panel_url })}{/if}</span>
      </label>
      {#if !(data.pro && form.resellers_only)}
        <p class="muted small">{data.portal.length ? t('bill.portal_at', { d: data.portal.join(', ') }) : t('bill.portal_none')}</p>
      {/if}
      <label class="field">
        <span>{t('bill.from')}</span>
        <input type="email" bind:value={form.from} placeholder="billing@example.com" autocomplete="off" />
        <span class="hint">{data.mail ? t('bill.from_hint') : t('bill.no_mail')}</span>
        {#if data.mail && !form.from}<span class="hint">{data.mail_from ? t('bill.from_now', { f: data.mail_from }) : t('bill.from_none')}</span>{/if}
      </label>
      <div class="msg">
        <label class="field">
          <span>{t('bill.message')}</span>
          <textarea rows="11" bind:value={form.message} maxlength="4000"></textarea>
          <span class="hint">{t('bill.message_hint')}</span>
        </label>
        <div class="field">
          <span>{t('bill.preview')}</span>
          <pre class="preview">{preview}</pre>
        </div>
      </div>
      {#if !(data.pro && form.resellers_only)}<label class="field">
        <span>{t('bill.css')}</span>
        <textarea class="css" rows="6" bind:value={form.css} maxlength="65536" spellcheck="false" placeholder=":root {'{'} --brand: #0a7a5a {'}'}"></textarea>
        <span class="hint">{t('bill.css_hint')}</span>
      </label>{/if}
      {#if formError}<p class="error" role="alert">{formError}</p>{/if}
      <div>
        <button class="btn primary" disabled={saving}>
          {#if saving}<LoaderCircle size={16} class="spin" aria-hidden="true" />{/if}
          {t('save')}
        </button>
      </div>
    </form>
  {/if}

  {#if data && hasShops && !clientID}
    <div class="scope">
      <div class="segmented" role="group" aria-label={t('bill.scope')}>
        <button type="button" aria-pressed={scope === 'own'} onclick={() => (scope = 'own')}>{t('bill.scope_own')}</button>
        <button type="button" aria-pressed={scope === 'shops'} onclick={() => (scope = 'shops')}>{t('bill.scope_shops')} · {shopCount}</button>
        <button type="button" aria-pressed={scope === 'all'} onclick={() => (scope = 'all')}>{t('bill.scope_all')}</button>
      </div>
      <span class="small muted">{t(scope === 'own' ? 'bill.scope_own_hint' : 'bill.scope_shops_hint')}</span>
    </div>
  {/if}

  {#if data && (toCheck.length || unpaid.length)}
    <section class="panel">
      <div class="panel-head"><h2>{t('bill.invoices')}</h2></div>
      <ul class="rows">
        {#each [...toCheck, ...unpaid] as i (i.id)}
          {@const c = byId.get(i.user_id)}
          <li class:claimed={i.status === 'claimed'}>
            <div>
              <strong>{i.number}</strong> · {i.login}
              {#if c?.shop}<div class="small shopline">{merchant(c)}</div>{/if}
              <div class="small">{t('pay.kind.' + i.kind, { p: i.plan_name })}{#if i.kind !== 'change'}, {t('bill.n_months', { n: i.months })}{/if}</div>
              {#if i.status === 'claimed'}
                <div class="small claim-note">{t('bill.inv_claimed', { at: dateTime(i.claimed_at) })}{i.claim_note ? ': ' + i.claim_note : ''}</div>
              {:else}
                <div class="muted small">{t('bill.inv_unpaid', { at: day(i.created_at) })}</div>
                {#if i.mail_status}
                  <div class="small" class:error={i.mail_status !== 'queued'}>{t('bill.mail.' + i.mail_status)} · {dateTime(i.mail_at)}</div>
                {:else if !c?.email}<div class="muted small">{t('bill.no_email')}</div>{/if}
              {/if}
            </div>
            <strong class="sum">{money(i.amount, i.currency)}</strong>
            <div class="acts">
              {#if i.status === 'unpaid' && c?.email}
                <button class="btn sm" disabled={!!sending || !data.mail || !data.settings.enabled} onclick={() => sendInvoice(i, c)} title={!data.mail ? t('bill.mail.no_mail') : c.email}>
                  <Mail size={15} aria-hidden="true" />{t(i.mail_status === 'queued' ? 'bill.resend' : 'bill.send')}
                </button>
              {/if}
              <button class="btn sm primary" onclick={() => invPaid(i)}><Check size={15} aria-hidden="true" />{t('bill.inv_paid')}</button>
              {#if i.status === 'claimed'}<button class="btn sm" onclick={() => invReject(i)}><X size={15} aria-hidden="true" />{t('bill.inv_reject')}</button>{/if}
              <button class="btn sm ghost icon" onclick={() => invCancel(i)} aria-label={t('bill.inv_cancel')} title={t('bill.inv_cancel')}><Ban size={15} aria-hidden="true" /></button>
            </div>
          </li>
        {/each}
      </ul>
    </section>
  {/if}

  {#if data && newOrders.length}
    <section class="panel">
      <div class="panel-head"><h2>{t('bill.orders')}</h2></div>
      <ul class="rows">
        {#each newOrders as o (o.id)}
          <li>
            <div>
              <strong>{o.name}</strong> · {o.email}{o.phone ? ' · ' + o.phone : ''}
              <div class="small">{t('bill.order_plan', { p: o.plan_name })} · <span class="muted">{dateTime(o.created_at)}</span></div>
              {#if o.comment}<div class="muted small comment">{o.comment}</div>{/if}
            </div>
            <span></span>
            <div class="acts">
              <button class="btn sm primary" onclick={() => accept(o)}><UserPlus size={15} aria-hidden="true" />{t('bill.order_accept')}</button>
              <button class="btn sm ghost" onclick={() => reject(o)}>{t('bill.order_reject')}</button>
            </div>
          </li>
        {/each}
      </ul>
    </section>
  {/if}

  {#snippet clientList()}
  {#if data}
    <section class="panel">
      <div class="panel-head"><h2>{t('bill.clients')}</h2>
        {#if clientID}<a href="/billing" class="btn sm" use:link>{t('ui.clients')}</a>{/if}
      </div>
      {#if !clients.length}
        <p class="panel-body muted">{t('bill.no_clients')}</p>
      {:else}
        <div class="table-wrap">
          <table class="table">
            <thead>
              <tr>
                <th>{t('bill.col.client')}</th>
                <th>{t('bill.col.plan')}</th>
                <th>{t('bill.col.paid_until')}</th>
                <th><span class="sr-only">{t('bill.col.actions')}</span></th>
              </tr>
            </thead>
            <tbody>
              {#each clients as c (c.id)}
                {@const st = standing(c)}
                <tr>
                  <td>
                    <a href="/users/{c.id}" use:link><strong>{c.login}</strong></a>
                    {#if c.shop}<div class="small shopline">{merchant(c)}</div>{/if}
                    {#if c.name}<div class="small">{c.name}</div>{/if}
                    <div class="muted small">{c.email || t('bill.no_email')}{c.phone ? ' · ' + c.phone : ''}{c.telegram ? ' · Telegram' : ''}</div>
                  </td>
                  <td data-label={t('bill.col.plan')}>{c.plan || '—'}{#if c.price}<div class="muted small">{money(c.price)} / {t('bill.month')}</div>{/if}</td>
                  <td data-label={t('bill.col.paid_until')}>
                    {c.paid_until ? day(c.paid_until) : '—'}
                    <div class="small {st.cls}">{st.text}</div>
                  </td>
                  <td class="actions">
                    <button class="btn sm primary" onclick={() => openExtend(c)}><CalendarPlus size={15} aria-hidden="true" /> {t('bill.extend')}</button>
                    <button class="btn sm ghost icon" onclick={() => openInvoice(c)} aria-label="{t('bill.issue')}: {c.login}" title={t('bill.issue')}><Receipt size={15} aria-hidden="true" /></button>
                    <button class="btn sm ghost icon" onclick={() => openDate(c)} aria-label="{t('bill.set_date')}: {c.login}" title={t('bill.set_date')}><CalendarDays size={15} aria-hidden="true" /></button>
                    <button class="btn sm ghost icon" onclick={() => remind(c)} aria-label="{t('bill.remind')}: {c.login}" title={t('bill.remind')}><Bell size={15} aria-hidden="true" /></button>
                    <button class="btn sm ghost icon" onclick={() => openHistory(c)} aria-label="{t('bill.history')}: {c.login}" title={t('bill.history')}><History size={15} aria-hidden="true" /></button>
                  </td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      {/if}
    </section>
  {/if}
  {/snippet}
  {#if !clientID}{@render clientList()}{/if}
  {/if}
</div>

<Dialog open={!!invForm} onclose={() => { if (!issuing) invForm = null; }} title={invForm ? t('bill.issue_title', { l: invForm.c.login }) : ''}>
  {#if invForm}
    <form id="bill-inv" class="form" onsubmit={issue}>
      <div class="callout small">{merchant(invForm.c)}</div>
      <div class="field">
        <span>{t('bill.months')}</span>
        <div class="months" role="group" aria-label={t('bill.months')}>
          {#each [1, 2, 3, 6, 12] as m}
            <button type="button" class="btn sm" class:primary={invForm.months === m} aria-pressed={invForm.months === m} onclick={() => (invForm.months = m)}>{m}</button>
          {/each}
        </div>
      </div>
      {#if invForm.needPlan && invForm.c.shop}
        <p class="callout warn small">{t('bill.shop_plan')}</p>
      {:else if invForm.needPlan}
        <p class="callout warn small">{invForm.c.plan_id ? t('bill.free_plan', { p: invForm.c.plan }) : t('bill.no_plan')}</p>
        {#if paidPlans.length}
          <label class="field">
            <span>{t('bill.pick_plan')}</span>
            <select bind:value={invForm.plan}>
              {#each paidPlans as p}<option value={p.id}>{p.name} · {money(p.price)} / {t('bill.month')}</option>{/each}
            </select>
          </label>
        {:else}
          <p class="muted small">{t('bill.no_paid_plans')} <a href="/plans" use:link>{t('nav.plans')}</a></p>
        {/if}
      {:else}
        <p class="muted small">{t('bill.issue_hint')}</p>
      {/if}
      {#if invForm.c.email && data.mail && data.settings.enabled}
        <label class="check"><input type="checkbox" bind:checked={invForm.send} /><span>{t('bill.send_to', { email: invForm.c.email })}</span></label>
      {:else}
        <p class="callout warn small">{t(!invForm.c.email ? 'bill.mail.no_email' : !data.mail ? 'bill.mail.no_mail' : 'err.billing_off')}</p>
      {/if}
      {#if invForm.error}<p class="error" role="alert">{invForm.error}</p>{/if}
    </form>
  {/if}
  {#snippet actions()}
    <button class="btn" disabled={issuing} onclick={() => (invForm = null)}>{t('cancel')}</button>
    <button class="btn primary" form="bill-inv" disabled={issuing || (invForm?.needPlan && !invForm.plan)}>{t(invForm?.send ? 'bill.issue_send' : 'bill.issue')}</button>
  {/snippet}
</Dialog>

<Dialog open={!!accepted} onclose={() => (accepted = null)} title={t('bill.order_done')}>
  {#if accepted}
    <div class="form">
      <p>{t('bill.order_done_text', { l: accepted.login, n: accepted.invoice.number })}</p>
      <p class="pass"><span class="muted small">{t('bill.password')}</span> <code>{accepted.password}</code></p>
      <p class="muted small">{accepted.mailed ? t('bill.order_mailed') : t('bill.order_not_mailed')}</p>
    </div>
  {/if}
  {#snippet actions()}
    <button class="btn primary" onclick={() => (accepted = null)}>{t('close')}</button>
  {/snippet}
</Dialog>

<Dialog open={!!ext} onclose={() => (ext = null)} title={ext ? t('bill.extend_title', { l: ext.c.login }) : ''}>
  {#if ext}
    <form id="bill-ext" class="form" onsubmit={saveExtend}>
      <div class="field">
        <span>{t('bill.months')}</span>
        <div class="months" role="group" aria-label={t('bill.months')}>
          {#each [1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12] as m}
            <button type="button" class="btn sm" class:primary={ext.months === m} aria-pressed={ext.months === m} onclick={() => setMonths(m)}>{m}</button>
          {/each}
        </div>
      </div>
      <label class="field">
        <span>{t('bill.amount')}, {data.settings.currency}</span>
        <input type="number" min="0" step="0.01" bind:value={ext.amount} oninput={() => (ext.amountTouched = true)} />
      </label>
      <label class="field">
        <span>{t('bill.note')}</span>
        <input bind:value={ext.note} maxlength="200" placeholder={t('bill.note_ph')} />
      </label>
      <p>{t('bill.new_until', { d: newUntil() })}</p>
      {#if ext.error}<p class="error" role="alert">{ext.error}</p>{/if}
    </form>
  {/if}
  {#snippet actions()}
    <button class="btn" onclick={() => (ext = null)}>{t('cancel')}</button>
    <button class="btn primary" form="bill-ext">{t('bill.record')}</button>
  {/snippet}
</Dialog>

<Dialog open={!!dateEd} onclose={() => (dateEd = null)} title={dateEd ? t('bill.set_date_title', { l: dateEd.c.login }) : ''}>
  {#if dateEd}
    <form id="bill-date" class="form" onsubmit={saveDate}>
      <label class="field">
        <span>{t('bill.col.paid_until')}</span>
        <input type="date" bind:value={dateEd.value} required />
        <span class="hint">{t('bill.set_date_hint')}</span>
      </label>
      {#if dateEd.c.paid_until}
        <button type="button" class="linkbtn small" onclick={stopBilling}>{t('bill.stop')}</button>
      {/if}
      {#if dateEd.error}<p class="error" role="alert">{dateEd.error}</p>{/if}
    </form>
  {/if}
  {#snippet actions()}
    <button class="btn" onclick={() => (dateEd = null)}>{t('cancel')}</button>
    <button class="btn primary" form="bill-date">{t('save')}</button>
  {/snippet}
</Dialog>

<Dialog open={!!hist} onclose={() => (hist = null)} title={hist ? t('bill.history_title', { l: hist.c.login }) : ''}>
  {#if hist}
    {#if !hist.list.length}
      <p class="muted">{t('bill.no_payments')}</p>
    {:else}
      <ul class="hist">
        {#each hist.list as p}
          <li>
            <span>{dateTime(p.created_at)}</span>
            <span>{t('bill.n_months', { n: p.months })}, {money(p.amount, p.currency)}</span>
            <span class="muted small">{t('bill.until', { d: day(p.paid_until) })}{p.note ? ' · ' + p.note : ''} · {p.created_by}</span>
          </li>
        {/each}
      </ul>
    {/if}
  {/if}
  {#snippet actions()}
    <button class="btn" onclick={() => (hist = null)}>{t('close')}</button>
  {/snippet}
</Dialog>

<style>
  .css {
    font-family: var(--font-mono, ui-monospace, monospace);
    font-size: 0.88rem;
  }
  .rows {
    list-style: none;
    margin: 0;
    padding: 0;
  }
  .rows li {
    display: grid;
    grid-template-columns: minmax(0, 1fr) auto auto;
    gap: 0.5rem 1rem;
    align-items: center;
    padding: 0.8rem 1.1rem;
    border-top: 1px solid var(--line);
  }
  .rows li:first-child {
    border-top: 0;
  }
  .rows li.claimed {
    background: color-mix(in srgb, var(--good) 7%, transparent);
  }
  .claim-note {
    color: var(--good-text);
  }
  .comment {
    white-space: pre-line;
  }
  .sum {
    white-space: nowrap;
  }
  .rows .acts {
    display: flex;
    gap: 0.4rem;
    flex-wrap: wrap;
    justify-content: flex-end;
  }
  .pass code {
    font-size: 1.05rem;
    user-select: all;
  }
  @media (max-width: 640px) {
    .rows li {
      grid-template-columns: minmax(0, 1fr);
    }
    .rows .acts {
      justify-content: flex-start;
    }
  }
  .settings {
    display: grid;
    gap: 1rem;
  }
  .check {
    display: flex;
    gap: 0.6rem;
    align-items: flex-start;
  }
  .check input {
    width: auto;
    min-height: 0;
    margin-top: 0.25rem;
  }
  .grid3 {
    align-items: start;
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(180px, 1fr));
    gap: 1rem;
  }
  .msg {
    align-items: start;
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(280px, 1fr));
    gap: 1rem;
  }
  .preview {
    margin: 0;
    white-space: pre-wrap;
    overflow-wrap: anywhere;
    font: inherit;
    font-size: 0.875rem;
    padding: 0.75rem;
    background: var(--surface-2);
    border: 1px solid var(--line);
    border-radius: var(--r-md);
  }
  .actions {
    white-space: nowrap;
    text-align: right;
  }
  .months {
    display: flex;
    flex-wrap: wrap;
    gap: 0.35rem;
  }
  .months .btn {
    min-width: 2.4rem;
  }
  .ok {
    color: var(--good-text);
  }
  .warn {
    color: var(--warn-text);
  }
  .crit {
    color: var(--crit-text);
  }
  .hist {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: 0.6rem;
  }
  .hist li {
    display: grid;
    gap: 0.1rem;
  }
  .scope { display: flex; flex-wrap: wrap; align-items: center; gap: 0.5rem 1rem; }
  .shopline { color: var(--warn-text); }
</style>
