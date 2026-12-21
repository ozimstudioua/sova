import test from 'node:test';
import assert from 'node:assert/strict';
import { arrange, moved } from '../src/lib/menuorder.js';

test('the menu keeps the order, a new block finds its place', () => {
  assert.deepEqual(arrange(['a', 'b', 'c'], []), ['a', 'b', 'c']);
  assert.deepEqual(arrange(['a', 'b', 'c'], ['c', 'a', 'b']), ['c', 'a', 'b']);
  assert.deepEqual(arrange(['fav', 'a', 'new', 'b'], ['b', 'gone', 'a']), ['fav', 'b', 'a', 'new']);
});

test('a block moves before or after another', () => {
  assert.deepEqual(moved(['a', 'b', 'c'], 'a', 'c', true), ['b', 'c', 'a']);
  assert.deepEqual(moved(['a', 'b', 'c'], 'c', 'a', false), ['c', 'a', 'b']);
  assert.deepEqual(moved(['a', 'b'], 'a', 'gone', true), ['a', 'b']);
});
