<script>
  import { LoaderCircle, Settings2, Check } from '@lucide/svelte';
  import { api } from '../lib/api.js';
  import { t, errorText } from '../lib/i18n.svelte.js';
  import { toast } from '../lib/toast.svelte.js';
  import { dateTime } from '../lib/format.js';

  // The ways clients can pay: a switch each, the keys behind a button.
  let { reseller = false } = $props();
  const base = () => reseller ? '/billingpro' : '/billing';
  let instructions = $state('');
  let data = $state(null);
  let open = $state(''); // the method whose keys are shown
  let form = $state(null);
  let busy = $state('');
  let error = $state('');

  const online = [
    { name: 'liqpay', label: 'LiqPay', site: 'https://www.liqpay.ua/' },
    { name: 'mono', label: 'monopay', site: 'https://web.monobank.ua/' },
    { name: 'paypal', label: 'PayPal', site: 'https://developer.paypal.com/dashboard/applications' },
  ];
  const ready = (n) => !!data.methods[n].secret && (n === 'mono' || !!data.methods[n].id);
  const isTest = (n) => (n === 'liqpay' && data.methods.liqpay.id.startsWith('sandbox_')) || (n === 'paypal' && data.methods.paypal.sandbox);

  async function load() {
    try {
      data = await api.get(base() + '/online');
      instructions = data.methods.message || '';
    } catch (e) {
      error = errorText(e);
    }
  }
  load();

  function edit(n) {
    error = '';
    if (open === n) {
      open = '';
      return;
    }
    open = n;
    form = { ...data.methods[n] };
  }
  async function put(n, body) {
    busy = n;
    error = '';
    try {
      data = await api.put(base() + '/online/' + n, body);
      return true;
    } catch (e) {
      error = errorText(e);
      return false;
    } finally {
      busy = '';
    }
  }
  async function flip(e, n) {
    const on = e.target.checked;
    if (n !== 'manual' && on && !ready(n)) {
      e.target.checked = false;
      if (open !== n) edit(n);
      return;
    }
    const was = n === 'manual' ? data.methods.manual : data.methods[n].on;
    if (await put(n, n === 'manual' ? { on } : { ...data.methods[n], on })) toast(t(on ? 'paym.on' : 'paym.off'));
    else {
      e.target.checked = was;
      open = '';
    }
  }
  async function save(e) {
    e.preventDefault();
    if (await put(open, { ...form, on: true })) {
      open = '';
      toast(t('paym.saved'));
    }
  }
  async function reviewed(x) {
    try {
      await api.post(`${base()}/attempts/${x.id}/reviewed`);
      await load();
    } catch (e) {
      toast(errorText(e), 'error');
    }
  }
  const money = (v, cur) => ((v || 0) / 100).toLocaleString('uk-UA', { maximumFractionDigits: 2 }) + ' ' + cur;
</script>

{#if data}
  {#each data.review as x (x.id)}
    <div class="callout warn review" role="alert">
      <span>{t(x.unknown ? 'paym.unknown' : x.gone ? 'paym.review_gone' : 'paym.review', { a: money(x.amount, x.currency), p: x.provider, l: x.login, n: x.invoice, at: dateTime(x.at) })}</span>
      <button class="btn sm" onclick={() => reviewed(x)}><Check size={15} aria-hidden="true" />{t('paym.reviewed')}</button>
    </div>
  {/each}
  <section class="panel">
    <div class="panel-head"><h2>{t('paym.title')}</h2></div>
    <ul>
      <li>
        <label class="switch"><input type="checkbox" role="switch" checked={data.methods.manual} disabled={!!busy} onchange={(e) => flip(e, 'manual')} aria-label={t('paym.manual')} /><span></span></label>
        <div><strong>{t('paym.manual')}</strong><div class="muted small">{t('paym.manual_hint')}</div></div>
      </li>
      {#if reseller && data.methods.manual}
        <li>
          <form class="details" onsubmit={async (event) => {
            event.preventDefault();
            if (await put('instructions', { message: instructions })) toast(t('saved'));
          }}>
            <label class="field"><span>{t('paym.instructions')}</span>
              <textarea rows="5" maxlength="4000" bind:value={instructions}></textarea>
            </label>
            <button class="btn primary" disabled={!!busy}>{t('save')}</button>
          </form>
        </li>
      {/if}
      {#each online as m (m.name)}
        <li>
          <label class="switch"><input type="checkbox" role="switch" checked={data.methods[m.name].on} disabled={!!busy} onchange={(e) => flip(e, m.name)} aria-label={m.label} /><span></span></label>
          <div>
            <strong>{m.label}</strong>
            {#if isTest(m.name)}<span class="test">{t('paym.test')}</span>{/if}
            <div class="muted small">{t('paym.' + m.name + '_hint')}</div>
          </div>
          <button class="btn sm ghost" aria-expanded={open === m.name} onclick={() => edit(m.name)}><Settings2 size={15} aria-hidden="true" />{ready(m.name) ? t('paym.keys') : t('paym.connect')}</button>
          {#if open === m.name}
            <form onsubmit={save} autocomplete="off">
              <p class="muted small">{t('paym.' + m.name + '_where')} <a href={m.site} target="_blank" rel="noopener noreferrer">{new URL(m.site).hostname}</a></p>
              {#if m.name !== 'mono'}
                <label class="field"><span>{t('paym.' + m.name + '_id')}</span><input bind:value={form.id} required maxlength="300" spellcheck="false" autocomplete="off" /></label>
              {/if}
              <label class="field"><span>{t('paym.' + m.name + '_secret')}</span><input type="password" bind:value={form.secret} required maxlength="300" autocomplete="new-password" onfocus={(e) => e.target.select()} /></label>
              {#if m.name === 'paypal'}
                <label class="check"><input type="checkbox" bind:checked={form.sandbox} /><span>{t('paym.sandbox')}</span></label>
              {/if}
              {#if error}<p class="error" role="alert">{error}</p>{/if}
              <div class="acts">
                <button class="btn primary" disabled={!!busy}>{#if busy}<LoaderCircle size={16} class="spin" aria-hidden="true" />{/if}{t('paym.save')}</button>
                <button class="btn" type="button" onclick={() => edit(m.name)}>{t('cancel')}</button>
              </div>
            </form>
          {/if}
        </li>
      {/each}
    </ul>
    {#if error && !open}<p class="panel-body error" role="alert">{error}</p>{/if}
    <p class="panel-body muted small foot">{data.iso ? t('paym.foot') : t('paym.no_currency')}</p>
  </section>
{/if}

<style>
  .details { width: 100%; }
  .details textarea { width: 100%; }
  ul {
    list-style: none;
    margin: 0;
    padding: 0;
  }
  li {
    display: grid;
    grid-template-columns: auto minmax(0, 1fr) auto;
    gap: 0.5rem 0.9rem;
    align-items: center;
    padding: 0.8rem 1.1rem;
    border-top: 1px solid var(--line);
  }
  li:first-child {
    border-top: 0;
  }
  form {
    grid-column: 1 / -1;
    display: grid;
    gap: 0.8rem;
    padding: 0.9rem;
    border: 1px solid var(--line);
    border-radius: var(--r);
  }
  form p,
  .foot,
  .error {
    margin: 0;
  }
  .foot {
    border-top: 1px solid var(--line);
  }
  .error {
    color: var(--crit-text);
  }
  .acts {
    display: flex;
    flex-wrap: wrap;
    gap: 0.5rem;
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
  .test {
    margin-left: 0.4rem;
    padding: 0.05rem 0.45rem;
    border-radius: 999px;
    border: 1px solid var(--line);
    font-size: 0.75rem;
    color: var(--warn-text);
  }
  .review {
    display: flex;
    flex-wrap: wrap;
    gap: 0.6rem 1rem;
    align-items: center;
    justify-content: space-between;
  }
  .switch {
    position: relative;
    display: inline-block;
    width: 34px;
    height: 20px;
    cursor: pointer;
  }
  .switch input {
    position: absolute;
    opacity: 0;
    inset: 0;
    margin: 0;
    cursor: pointer;
  }
  .switch span {
    position: absolute;
    inset: 0;
    border-radius: 999px;
    background: var(--line);
    transition: background 0.15s;
    pointer-events: none;
  }
  .switch span::after {
    content: '';
    position: absolute;
    top: 3px;
    left: 3px;
    width: 14px;
    height: 14px;
    border-radius: 50%;
    background: #fff;
    transition: transform 0.15s;
  }
  .switch input:checked + span {
    background: var(--brand);
  }
  .switch input:checked + span::after {
    transform: translateX(14px);
  }
  .switch input:focus-visible + span {
    outline: 2px solid var(--brand);
    outline-offset: 2px;
  }
  @media (max-width: 560px) {
    li > .btn {
      grid-column: 2;
      justify-self: start;
    }
  }
</style>
