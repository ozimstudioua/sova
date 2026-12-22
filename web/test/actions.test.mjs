import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';

// The activity log shows an action without words as its raw name.
test('every recorded action has words in both languages', () => {
  const words = fs.readFileSync(new URL('../src/lib/i18n.svelte.js', import.meta.url), 'utf8');
  const count = {};
  for (const [, k] of words.matchAll(/^ {2}'act\.([\w.-]+)':/gm)) count[k] = (count[k] || 0) + 1;
  const dir = new URL('../../internal/panel/', import.meta.url);
  const missing = new Set();
  for (const f of fs.readdirSync(dir)) {
    if (!f.endsWith('.go') || f.endsWith('_test.go')) continue;
    // A name followed by a comma; "service."+action and the like are not checked.
    for (const [, k] of fs.readFileSync(new URL(f, dir), 'utf8').matchAll(/\baudit(?:System)?\((?:r, )?[^"\n]*?(?<!\+)"([\w.-]+)",/g)) if (count[k] !== 2) missing.add(k);
  }
  assert.deepEqual([...missing], []);
});
