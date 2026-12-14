// node --test web/test
import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { find } from '../src/lib/search.js';
import { settings, pageWords, goal, siteSettings } from '../src/lib/searchIndex.js';

const src = path.join(import.meta.dirname, '../src');
const text = fs.readFileSync(path.join(src, 'lib/i18n.svelte.js'), 'utf8');
const langs = [{}, {}];
for (const m of text.matchAll(/^  '([^']+)': '((?:[^'\\]|\\.)*)'/gm)) (m[1] in langs[0] ? langs[1] : langs[0])[m[1]] = m[2].replace(/\\'/g, "'");
const tr = (n) => (k) => {
  assert.ok(langs[n][k], `no text ${k} in language ${n}`);
  return langs[n][k];
};
const site = (id, label, keys = '') => ({ type: 'site', label, href: '/sites/' + id, keys });
const admin = { role: 'admin' };
const pages = (t) => Object.entries(pageWords).map(([k, keys]) => ({ type: 'page', label: t('nav.' + k), href: '/' + k, keys, boost: 3, kind: '' }));
const list = (n, user, sites) => [...pages(tr(n)), ...settings(tr(n), user, true, sites), ...sites];
const two = [site(1, 'shop.example', 'store.example'), site(2, 'blog.example')];

test('people find settings by the words they use', () => {
  const want = {
    Telegram: 'Telegram', телеграм: 'Telegram', 'телеграм бот': 'Telegram', 'еудупкфь': 'Telegram', telegarm: 'Telegram',
    'ssh порт': 'ssh.title', 'порт ssh': 'ssh.title', 'порту ssh': 'ssh.title', 'SSH': 'ssh.title', 'зміна порту ssh': 'ssh.title', 'ыыр': 'ssh.title',
    sftp: 'files.access_title', winscp: 'files.access_title', fail2ban: 'fw.f2b', 'відкрити порт': 'fw.rules', 'заблокувати ip': 'fw.block_label',
    'часовий пояс': 'sys.zone', 'часова зона': 'sys.zone', hostname: 'sys.hostname', swap: 'swap.title',
    '2fa': 'profile.2fa', 'темна тема': 'theme.label', мова: 'lang.label', 'змінити пароль': 'profile.password',
    phpmyadmin: 'db.servers', sendpulse: 'mail.relay_on', 'черга листів': 'mail.queue', 'google drive': 'bk.apps.button',
    'api токен': 'tok.title', логотип: 'brand.logo', liqpay: 'paym.title', валюта: 'bill.currency', redis: 'addon.redis',
    memory_limit: 'site.php.memory', 'пароль на сайт': 'auth.title', 'пароль на сайті': 'auth.title', github: 'git.settings', wordpress: 'cms.title',
    'моніторинг': 'mon.title', 'сповіщення про нові файли': 'ntc.title', 'вимкнути сповіщення': 'ntc.title', 'неймсервери': 'dns.nameservers', ioncube: 'php.ext', 'квота': 'plans.quota_title',
  };
  const t = tr(0);
  const wrong = [];
  for (const [q, key] of Object.entries(want)) {
    const label = key === 'Telegram' ? key : t(key);
    const got = find(list(0, admin, two), q).filter((x) => x.type !== 'page').slice(0, 3).map((x) => x.label);
    if (!got.includes(label)) wrong.push(`${q}: ${got.join(' | ')}`);
  }
  assert.deepEqual(wrong, []);
});

test('a site and a setting lead to that site', () => {
  const r = find(list(0, admin, two), 'shop пароль')[0];
  assert.equal(r.href, '/sites/1?tab=settings');
  assert.equal(find(list(1, admin, two), 'store memory limit')[0].href, '/sites/1?tab=php');
  // Without a name: the list of sites, or the only one.
  assert.equal(find(list(0, admin, two), 'memory_limit')[0].href, '/sites');
  assert.equal(find(list(0, admin, two.slice(0, 1)), 'memory_limit')[0].href, '/sites/1?tab=php');
});

test('nonsense finds nothing, and a client sees no server settings', () => {
  assert.equal(find(list(0, admin, two), 'qqzzxxw').length, 0);
  const client = settings(tr(0), { role: 'user' }, true, two).map((x) => x.href);
  for (const p of ['/firewall', '/services', '/update', '/php', '/billing', '/branding', '/users', '/addons']) assert.ok(!client.some((h) => h.startsWith(p)), p);
  assert.ok(client.includes('/payment'));
  assert.ok(!settings(tr(0), { role: 'user' }, false, two).some((x) => x.href === '/payment'));
});

test('a link to a setting finds it, and every page is on the map', () => {
  for (const x of settings(tr(0), admin, true, [])) if (x.key && !x.key.startsWith('addon.')) assert.equal(goal(tr(0), x.key)?.at[0], x.label, x.key);
  for (const [key] of siteSettings) assert.ok(goal(tr(1), key), key);
  assert.equal(goal(tr(0), 'nothing'), null);
  const nav = fs.readFileSync(path.join(src, 'lib/nav.js'), 'utf8');
  for (const [, key] of nav.matchAll(/path: '[^']+', key: '([^']+)'/g)) for (const n of [0, 1]) tr(n)('map.' + key);
});

test('every title is in both languages and on some page', () => {
  const code = fs.readdirSync(src, { recursive: true }).filter((f) => f.endsWith('.svelte')).map((f) => fs.readFileSync(path.join(src, f), 'utf8')).join('\n');
  const index = fs.readFileSync(path.join(src, 'lib/searchIndex.js'), 'utf8');
  settings(tr(1), admin, true, two);
  for (const [, key] of index.matchAll(/^  \['([^']+)'/gm)) {
    assert.ok(langs[1][key], key + ' has no English');
    if (!key.startsWith('site.tab.')) assert.ok(code.includes(`t('${key}'`), key + ' is on no page');
  }
});

test('every page has words', () => {
  const nav = fs.readFileSync(path.join(src, 'lib/nav.js'), 'utf8');
  for (const m of nav.matchAll(/key: '(\w+)', icon: \w+(, module)?/g)) if (!m[2]) assert.ok(pageWords[m[1]], m[1]);
});
