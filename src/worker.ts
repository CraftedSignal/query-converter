import { limits } from './limits.ts';
import { FIDELITIES } from './types.ts';
import type { Request, Result } from './types.ts';
import { wasmResponse } from './wasm-loader.ts';

declare const __ENGINE_FILE__: string;
declare const __RUNTIME_FILE__: string;
interface GoRuntime { importObject: WebAssembly.Imports; run(instance: WebAssembly.Instance): Promise<void>; }
const scope = globalThis as unknown as {
  Go: new () => GoRuntime;
  convertQuery: (json: string) => string;
  queryConverterReady: boolean;
  onmessage: (event: MessageEvent) => void;
  postMessage(message: unknown): void;
};
let loaded = false;

type Check = (value: unknown) => boolean;
const text: Check = value => typeof value === 'string';
const count: Check = value => Number.isInteger(value) && (value as number) >= 0;
const flag: Check = value => typeof value === 'boolean';
const optional = (check: Check): Check => value => value === undefined || check(value);
const list = (check: Check): Check => value => Array.isArray(value) && value.every(check);
const object = (fields: Record<string, Check>): Check => value =>
  !!value && typeof value === 'object' && Object.entries(fields).every(([name, check]) => check((value as Record<string, unknown>)[name]));
const range = { start: count, end: count };

// The fields the page renders; a result with any of them mistyped is rejected.
const wellFormed = object({
  output: text,
  diagnostics: Array.isArray,
  fidelity: optional(value => FIDELITIES.some(fidelity => fidelity === value)),
  tier: optional(value => value === 1 || value === 2),
  notes: optional(list(object({ ...range, code: text, message: text }))),
  carried: optional(list(object({
    ...range, language: text, text, reason: text,
    what: optional(text), why: optional(text), lossy: optional(flag), place: optional(object(range)),
  }))),
  beside: optional(text),
});

async function load(assetBase: string): Promise<void> {
  // Both assets are query-independent and local. Overlap their network latency;
  // the runtime must still be ready before constructing its import object.
  const [, fetched] = await Promise.all([
    import(/* @vite-ignore */ new URL(__RUNTIME_FILE__, assetBase).href),
    fetch(new URL(__ENGINE_FILE__, assetBase), { credentials: 'omit' }),
  ]);
  const go = new scope.Go();
  let response = fetched;
  if (!response.ok) throw new Error('WASM unavailable');
  response = wasmResponse(response, __ENGINE_FILE__);
  let instance: WebAssembly.Instance;
  if (response.headers.get('Content-Type')?.includes('application/wasm')) {
    ({ instance } = await WebAssembly.instantiateStreaming(response, go.importObject));
  } else {
    ({ instance } = await WebAssembly.instantiate(await response.arrayBuffer(), go.importObject));
  }
  // The Go program remains alive to handle subsequent synchronous bridge calls.
  void go.run(instance).catch(() => scope.postMessage({ type: 'error' }));
  if (typeof scope.convertQuery !== 'function' || !scope.queryConverterReady) throw new Error('Bridge unavailable');
  loaded = true;
  scope.postMessage({ type: 'ready' });
}

scope.onmessage = async (event: MessageEvent) => {
  const message = event.data as { type: string; assetBase?: string; request?: Request };
  if (message.type === 'init') {
    try { await load(message.assetBase!); } catch { scope.postMessage({ type: 'error' }); }
    return;
  }
  if (message.type !== 'convert' || !message.request || !loaded) return;
  const request = message.request;
  try {
    const raw = scope.convertQuery(JSON.stringify(request));
    if (raw.length > limits.maxJSONBytes) throw new Error('Result too large');
    const result = JSON.parse(raw) as Result;
    if (result.id !== request.id || !wellFormed(result)) throw new Error('Invalid result');
    scope.postMessage({ type: 'result', result });
  } catch {
    scope.postMessage({ type: 'result', result: {
      id: request.id, status: 'error', output: '', reportable: false, versions: {},
      diagnostics: [{ severity: 'error', code: 'runtime.failure', message: 'The converter could not process this query. Simplify it and try again.' }],
    } });
  }
};
