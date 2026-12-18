import assert from 'node:assert/strict';
import { mkdtemp, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { pathToFileURL } from 'node:url';
import { test } from 'node:test';

test('engine download starts while the Go runtime is still loading', async () => {
  const directory = await mkdtemp(path.join(tmpdir(), 'converter-runtime-'));
  const runtime = path.join(directory, 'runtime.mjs');
  const messages: unknown[] = [];
  const scope = globalThis as unknown as {
    __ENGINE_FILE__: string;
    __RUNTIME_FILE__: string;
    runtimeStarted(): void;
    runtimeContinue: Promise<void>;
    onmessage(event: { data: { type: string; assetBase: string } }): Promise<void>;
    postMessage(message: unknown): void;
  };
  let releaseRuntime!: () => void;
  const started = new Promise<void>(resolve => { scope.runtimeStarted = resolve; });
  scope.runtimeContinue = new Promise<void>(resolve => { releaseRuntime = resolve; });
  // A real dynamic import deliberately pauses before the Go constructor exists.
  await writeFile(runtime, 'globalThis.runtimeStarted(); await globalThis.runtimeContinue; throw new Error("Runtime fixture stopped");');
  scope.__RUNTIME_FILE__ = pathToFileURL(runtime).href;
  scope.__ENGINE_FILE__ = 'engine.wasm';
  scope.postMessage = message => { messages.push(message); };
  let downloaded = false;
  const originalFetch = globalThis.fetch;
  globalThis.fetch = async (input, options) => {
    assert.equal(String(input), 'https://converter.example/engine.wasm');
    assert.equal(options?.credentials, 'omit');
    downloaded = true;
    return new Response(new Uint8Array([0, 97, 115, 109, 1, 0, 0, 0]));
  };
  let initialization: Promise<void> | undefined;
  try {
    await import('../src/worker.ts');
    initialization = scope.onmessage({ data: { type: 'init', assetBase: 'https://converter.example/' } });
    await started;
    assert.equal(downloaded, true, 'the large engine must not wait for runtime delivery');
    assert.deepEqual(messages, [], 'initialization must still wait for the runtime');
  } finally {
    releaseRuntime();
    await initialization;
    globalThis.fetch = originalFetch;
    await rm(directory, { recursive: true, force: true });
  }
  assert.deepEqual(messages, [{ type: 'error' }], 'a failed runtime remains an initialization failure');
});
