import test from 'node:test';
import assert from 'node:assert/strict';
import { daysLeft, parts, level } from '../src/lib/space.js';

const days = (...used) => used.map((u, i) => ({ day: 100 + i * 5, used: u, total: 1000, free: 200 }));

test('how long the space lasts', () => {
  assert.equal(daysLeft({ total: 1000, free: 200, days: days(100, 150, 200) }), 20);
  assert.equal(daysLeft({ total: 1000, free: 200, days: days(100, 150) }), null); // five days only
  assert.equal(daysLeft({ total: 1000, free: 200, days: days(200, 150, 100) }), null);
  assert.equal(daysLeft({ total: 0, free: 0, days: days(1, 2, 3) }), null);
  assert.equal(daysLeft({ total: 1000, free: 200, days: days(100, 100, 101) }), null); // years
});

test('parts of a storage', () => {
  const p = parts({ total: 1000, free: 100, used: 600 });
  assert.deepEqual([p.used, p.other, p.usedPct, p.otherPct, p.freePct], [600, 300, 60, 30, 10]);
  assert.equal(parts({ total: 1000, free: 500, used: 900 }).other, 0); // counted a moment apart
  assert.equal(parts({ total: 0, used: 5 }), null);
  assert.deepEqual([level({ total: 100, free: 4 }), level({ total: 100, free: 9 }), level({ total: 100, free: 10 }), level({ total: 0 })], ['crit', 'warn', '', '']);
});
