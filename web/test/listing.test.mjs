import test from 'node:test';
import assert from 'node:assert/strict';
import { matches, comparer, userTree, ownerGroups } from '../src/lib/listing.js';

test('matches every word, in any field', () => {
  assert.ok(matches('', 'x'));
  assert.ok(matches('Polair ua', 'polair.org.ua', 'faleev'));
  assert.ok(matches('fal pol', 'polair.org.ua', 'faleev'));
  assert.ok(!matches('glasgo', 'polair.org.ua', 'faleev'));
});

test('sorts numbers as numbers, the empty last', () => {
  const rows = [{ v: 10 }, { v: '' }, { v: 9 }];
  assert.deepEqual(rows.slice().sort(comparer((r) => r.v, 1)).map((r) => r.v), [9, 10, '']);
  assert.deepEqual(rows.slice().sort(comparer((r) => r.v, -1)).map((r) => r.v), [10, 9, '']);
  assert.deepEqual(['s10', 's9'].sort(comparer((r) => r, 1)), ['s9', 's10']);
});

const users = [
  { id: 1, login: 'admin', role: 'admin' },
  { id: 2, login: 'faleev', role: 'user', reseller_of: 13 },
  { id: 7, login: 'ozim', role: 'user' },
  { id: 13, login: 'ozimstudio', role: 'reseller' },
  { id: 12, login: 'blatova', role: 'user', reseller_of: 13 },
  { id: 20, login: 'orphan', role: 'user', reseller_of: 99 },
];
const byLogin = comparer((u) => u.login, 1);

test('the tree: admin, then the server’s users with resellers’ clients under them', () => {
  const rows = userTree(users, byLogin).map((r) => `${r.depth}:${r.u.login}`);
  assert.deepEqual(rows, ['0:admin', '1:orphan', '1:ozim', '1:ozimstudio', '2:blatova', '2:faleev']);
});

test('a search keeps the reseller of a match in view', () => {
  const rows = userTree(users, byLogin, (u) => matches('fal', u.login));
  assert.deepEqual(rows.map((r) => [r.u.login, r.context]), [['ozimstudio', true], ['faleev', false]]);
});

test('sites by owner', () => {
  const g = ownerGroups([{ owner: 'ozimweb', domain: 'a' }, { owner: 'faleev', domain: 'b' }, { owner: 'ozimweb', domain: 'c' }]);
  assert.deepEqual(g.map((x) => [x.owner, x.sites.length]), [['faleev', 1], ['ozimweb', 2]]);
});
