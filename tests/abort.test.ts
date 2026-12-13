import assert from 'node:assert/strict';
import { test } from 'node:test';
import { abortable } from '../src/abort.ts';

test('cancellation stops waiting for a stalled invisible bot check', async () => {
  const controller = new AbortController();
  const result = abortable(new Promise<string>(() => {}), controller.signal);
  controller.abort();
  await assert.rejects(result, { name: 'AbortError' });
});
test('an already-aborted report cannot resume after a token becomes available', async () => {
  const controller = new AbortController(); controller.abort();
  await assert.rejects(abortable(Promise.resolve('late-token'), controller.signal), { name: 'AbortError' });
});
