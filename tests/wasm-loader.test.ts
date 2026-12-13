import assert from 'node:assert/strict';
import { test } from 'node:test';
import { gzipSync } from 'node:zlib';
import { wasmResponse } from '../src/wasm-loader.ts';

const wasm = Uint8Array.from([0, 97, 115, 109, 1, 0, 0, 0]);
test('raw gzip assets are decompressed when the host does not set Content-Encoding', async () => {
  const response = wasmResponse(new Response(gzipSync(wasm)), 'engine.hash.wasm.gz');
  assert.equal(response.headers.get('Content-Type'), 'application/wasm');
  assert.deepEqual(new Uint8Array(await response.arrayBuffer()), wasm);
});
test('HTTP-decoded gzip assets are not decompressed a second time', async () => {
  const response = wasmResponse(new Response(wasm, { headers: { 'Content-Encoding': 'gzip', 'Content-Type': 'application/gzip' } }), 'engine.hash.wasm.gz');
  assert.deepEqual(new Uint8Array(await response.arrayBuffer()), wasm);
});
test('uncompressed development assets remain usable', async () => {
  assert.deepEqual(new Uint8Array(await wasmResponse(new Response(wasm), 'engine.wasm').arrayBuffer()), wasm);
});
