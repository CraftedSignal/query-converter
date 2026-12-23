/* Local JSON-lines bridge for the authored semantic corpus. No network I/O. */
const fs = require('node:fs');
const readline = require('node:readline');
globalThis.crypto ??= require('node:crypto').webcrypto;

(async () => {
  const [wasm, runtime] = process.argv.slice(2);
  require(runtime);
  const go = new Go();
  const { instance } = await WebAssembly.instantiate(fs.readFileSync(wasm), go.importObject);
  void go.run(instance).catch(error => { console.error(error); process.exit(1); });
  if (!globalThis.queryConverterReady || typeof globalThis.convertQuery !== 'function') throw new Error('WASM bridge unavailable');
  const input = readline.createInterface({ input: process.stdin, crlfDelay: Infinity });
  for await (const line of input) {
    process.stdout.write(globalThis.convertQuery(line) + '\n');
  }
  process.exit(0);
})().catch(error => { console.error(error); process.exit(1); });
