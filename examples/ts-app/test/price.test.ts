import { test } from 'node:test';
import assert from 'node:assert/strict';
import { discounted, format } from '../src/price.js';

test('discounts and rounds half up', () => {
  assert.equal(discounted(1000, 10), 900);
  assert.equal(discounted(1999, 15), 1699);
  assert.equal(discounted(5, 50), 3);
});

test('rejects invalid input', () => {
  assert.throws(() => discounted(-1, 10), RangeError);
  assert.throws(() => discounted(100, 101), RangeError);
});

test('formats cents', () => {
  assert.equal(format(1699), '16.99');
  assert.equal(format(5), '0.05');
});
