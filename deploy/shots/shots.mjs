// Screenshots for the product site, from the demo server. See README.md.
//   node shots.mjs [name…]     LANG_UI=en  OUT=dir  VM=zerg@127.0.0.1  VM_PORT=2222
import { spawn, execFileSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';

const root = path.resolve(import.meta.dirname, '../..');
// The panel's language on the pictures; English ones go to their own folder.
const en = process.env.LANG_UI === 'en';
const T = (uk, english) => (en ? english : uk);
const out = process.env.OUT || path.join(root, en ? 'site/img/en' : 'site/img');
const only = process.argv.slice(2);
const HOST = 'panel.sova.example'; // what the pages show as the server's address
const B = `https://${HOST}:8888`;
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

const ssh = (command, input) => execFileSync('ssh', ['-p', process.env.VM_PORT || '2222', '-o', 'StrictHostKeyChecking=no', '-o', 'UserKnownHostsFile=/dev/null', '-o', 'LogLevel=ERROR', process.env.VM || 'zerg@127.0.0.1', command], { encoding: 'utf8', input });
// The demo's made-up names and prices, in English too.
if (process.env.LANG_UI === 'en') ssh('sudo python3 -', fs.readFileSync(path.join(import.meta.dirname, 'demo-en.py')));
const creds = ssh('sudo cat /root/sova-admin.txt');
const password = creds.match(/^password: (\S+)/m)[1];

// ---- Chrome over its debugging protocol
const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'sova-shots-'));
const chrome = spawn('google-chrome', ['--headless=new', '--disable-gpu', '--ignore-certificate-errors', '--hide-scrollbars', `--user-data-dir=${tmp}/chrome`, '--remote-debugging-port=0', `--host-resolver-rules=MAP ${HOST} 127.0.0.1`, 'about:blank'], { stdio: 'ignore' });
let closed = false;
const end = () => {
  if (closed) return;
  closed = true;
  chrome.kill();
  chrome.once('exit', () => fs.rmSync(tmp, { recursive: true, force: true, maxRetries: 5 }));
};
process.on('uncaughtException', (e) => { console.error(e); process.exitCode = 1; end(); });

let target;
for (let i = 0; i < 60 && !target; i++) {
  await sleep(250);
  try {
    const port = fs.readFileSync(`${tmp}/chrome/DevToolsActivePort`, 'utf8').split('\n')[0];
    target = (await (await fetch(`http://127.0.0.1:${port}/json`)).json()).find((x) => x.type === 'page');
  } catch {
    /* not up yet */
  }
}
if (!target) throw new Error('Chrome did not start');
const ws = new WebSocket(target.webSocketDebuggerUrl);
await new Promise((r) => (ws.onopen = r));
let n = 0;
const waiting = {};
ws.onmessage = (m) => {
  const d = JSON.parse(m.data);
  waiting[d.id]?.(d);
  delete waiting[d.id];
};
const send = (method, params = {}) =>
  new Promise((ok, fail) => {
    const id = ++n;
    waiting[id] = (d) => (d.error ? fail(new Error(`${method}: ${d.error.message}`)) : ok(d.result));
    ws.send(JSON.stringify({ id, method, params }));
  });
const js = async (expression) => {
  const r = await send('Runtime.evaluate', { expression, awaitPromise: true, returnByValue: true });
  if (r.exceptionDetails) throw new Error(r.exceptionDetails.exception?.description || 'script failed');
  return r.result.value;
};
const go = async (p, ms) => {
  await send('Page.navigate', { url: B + p });
  await sleep(ms);
};
const size = (width, height, deviceScaleFactor = 1, mobile = false) => send('Emulation.setDeviceMetricsOverride', { width, height, deviceScaleFactor, mobile });
const api = (method, p, body) =>
  js(`fetch('/api${p}',{method:'${method}',headers:{'X-Sova':'1','Content-Type':'application/json'}${body ? `,body:${JSON.stringify(JSON.stringify(body))}` : ''}}).then(async r=>{if(!r.ok)throw new Error('${method} ${p}: '+r.status);return r.json()})`);

// The machine's inner addresses, as an example address.
const MASK = `(()=>{const w=document.createTreeWalker(document.body,4);let t;while(t=w.nextNode()){const v=t.data.replace(/, fd17:[0-9a-f:]+/g,'').replace(/10\\.0\\.2\\.(15|2)\\b/g,'203.0.113.25');if(v!==t.data)t.data=v}for(const i of document.querySelectorAll('input'))if(/^10\\.0\\.2/.test(i.value))i.value='203.0.113.25'})()`;

const want = (name) => !only.length || only.includes(name);
const taken = [];
async function save(name) {
  await js(MASK);
  await sleep(100);
  const png = `${tmp}/${name}.png`;
  const webp = path.join(out, name + '.webp');
  fs.writeFileSync(png, Buffer.from((await send('Page.captureScreenshot', { format: 'png' })).data, 'base64'));
  try {
    execFileSync('cwebp', ['-quiet', '-q', '86', '-m', '6', png, '-o', webp]);
  } catch {
    execFileSync('python3', ['-c', 'import sys;from PIL import Image;Image.open(sys.argv[1]).convert("RGB").save(sys.argv[2],quality=86,method=6)', png, webp]);
  }
  taken.push(name);
  console.log(webp);
}
async function shot(name, p, { run, h = 900, ms = 2500 } = {}) {
  if (!want(name)) return;
  await size(1440, h);
  await go(p, ms);
  for (const step of run || []) {
    await js(step);
    await sleep(900);
  }
  await save(name);
}
const press = (text) => `[...document.querySelectorAll('main button,main a,main [role=tab]')].find(x=>x.textContent.includes(${JSON.stringify(text)})).click()`;

try {
  await send('Page.enable');
  await send('Emulation.setEmulatedMedia', { features: [{ name: 'prefers-color-scheme', value: 'dark' }] });
  fs.mkdirSync(out, { recursive: true });
  await size(1440, 900);
  await go('/', 1500);
  await js(`localStorage.setItem('sova.theme','dark');localStorage.setItem('sova.lang','${T('uk', 'en')}');sessionStorage.setItem('sova-setup-later','1')`);
  await api('POST', '/auth/login', { login: 'admin', password });
  // The account's own language wins over the browser's.
  const lang = T('uk', 'en');
  await api('PATCH', '/profile', { lang });
  for (const u of await api('GET', '/users')) await api('PATCH', '/users/' + u.id, { lang });

  const site = Object.fromEntries((await api('GET', '/sites')).map((x) => [x.domain, x.id]));
  const byName = (l, name) => l.find((x) => x.name === name).id;

  await shot('dashboard', '/', { ms: 6000 });
  await shot('databases', '/databases', { ms: 8000 });
  for (const p of ['sites', 'ssl', 'ftp', 'backups', 'firewall', 'users', 'plans', 'billing', 'addons', 'cron']) await shot(p, '/' + p);
  await shot('site-php', '/sites/' + site['kavarnia.example'], { h: 1100, run: [press('PHP'), press(T('Розширені', 'Advanced'))] });
  await shot('cms', '/sites/' + site['yoga-dnipro.example']);
  await shot('files', '/files?owner=kavarnia&path=' + encodeURIComponent('www/kavarnia.example'));
  await shot('migrate', '/migrate', { run: [press('(SSH)')] });
  await shot('dns', '/dns/' + byName((await api('GET', '/dns')).zones, 'kavarnia.example'), {
    run: [`[...document.querySelectorAll('main h2,main h3')].find(x=>x.textContent.includes('${T('Записи', 'Records')}')).scrollIntoView({block:'center'})`],
  });
  await shot('mail', '/mail/' + byName((await api('GET', '/mail')).domains, 'kavarnia.example'));

  if (want('setup')) {
    await api('PUT', '/setup', { hidden: false, step: 'panel' });
    await shot('setup', '/setup');
    await api('PUT', '/setup', { hidden: true });
  }
  if (want('branding')) {
    await api('PUT', '/branding', { name: T('Калина Хостинг', 'Kalyna Hosting'), color: '#c2410c' });
    await shot('branding', '/branding');
    await api('PUT', '/branding', { name: '', color: '' });
  }
  // Needs the SOVA AI module on the demo server, and its button is then on every
  // page: installed for this picture only, asked for by name.
  if (only.includes('ai')) {
    await api('PUT', '/modules/ai/app/config', { provider: 'anthropic', model: 'claude-opus-5-5', mode: 'act', key: 'demo-key-not-real' });
    await shot('ai', '/sites', { ms: 4000, run: [`[...document.querySelectorAll('div')].map(d=>d.shadowRoot).find(r=>r?.querySelector('.launch')).querySelector('.launch').click()`] });
  }
  if (want('mobile')) {
    await size(390, 844, 2, true);
    await go('/', 6000);
    await save('mobile');
  }
  if (want('payment')) {
    // Through the client's own eyes.
    const olena = (await api('GET', '/users')).find((u) => u.login === 'olena').id;
    await api('POST', `/users/${olena}/impersonate`);
    await shot('payment', '/payment', { ms: 3000, run: [`document.querySelector('.as-user')?.remove()`] });
    await api('POST', '/auth/impersonate/end');
  }
  const unknown = only.filter((x) => !taken.includes(x));
  if (unknown.length) throw new Error('no such picture: ' + unknown.join(', '));
} catch (e) {
  console.error(String(e.message || e));
  process.exitCode = 1;
} finally {
  end();
}
