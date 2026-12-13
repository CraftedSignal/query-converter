/* Run after scripts/build-wasm.sh: node engine/wasm-smoke.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { performance } = require('node:perf_hooks');
const { execFileSync } = require('node:child_process');
globalThis.crypto ??= require('node:crypto').webcrypto;
require('../public/wasm_exec.js');

(async () => {
  // Compare compiled WASM metadata with the selected Go modules independently
  // of the engine's metadata extraction helper or any duplicated version pins.
  const modulePaths = ['eql', 'fql', 'kql', 'leql', 'sigma', 'spl']
    .map(language => `github.com/craftedsignal/${language}-parser`);
  const moduleLines = execFileSync('go', ['list', '-m', '-f', '{{.Path}} {{.Version}}', ...modulePaths], {
    cwd: __dirname, env: { ...process.env, GOWORK: 'off' }, encoding: 'utf8',
  }).trim().split('\n');
  const expectedVersions = Object.fromEntries(moduleLines.map(line => {
    const [modulePath, version] = line.split(' ');
    return [modulePath.split('/').at(-1).replace(/-parser$/, ''), version];
  }));
  const started = performance.now();
  const go = new Go();
  const { instance } = await WebAssembly.instantiate(
    fs.readFileSync(path.join(__dirname, '../public/engine.wasm')), go.importObject,
  );
  go.run(instance).catch(() => process.exit(1));
  assert.equal(globalThis.queryConverterReady, true);
  const initialized = performance.now();
  let maxCallMs = 0;
  const examples = {
    eql: 'any where EventID == 4625 and LogonType == 3',
    kql: 'YourTable | where EventID == 4625 and LogonType == 3',
    spl: '| where EventID = 4625 AND LogonType = 3',
    fql: 'EventID:4625+LogonType:3',
    leql: 'where(EventID = 4625 AND LogonType = 3)',
    sigma: 'title: Example\nlogsource: {}\ndetection:\n  selection:\n    EventID: 4625\n    LogonType: 3\n  condition: selection\n',
  };
  let id = 0;
  for (const [source, query] of Object.entries(examples)) {
    for (const target of Object.keys(examples)) {
      const before = performance.now();
      const result = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source, target, query })));
      maxCallMs = Math.max(maxCallMs, performance.now() - before);
      assert.equal(result.id, id);
      assert.equal(result.status, 'warning', `${source} -> ${target}: ${JSON.stringify(result.diagnostics)}`);
      assert.equal(result.reportable, false);
      assert.ok(result.output.length);
      assert.deepEqual(result.versions, expectedVersions, 'WASM must report its actual parser dependency versions');
    }
  }
  for (const target of Object.keys(examples)) {
    const result = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'eql', target, query: 'any where user == "a<b&>"' })));
    assert.equal(result.status, 'warning', `punctuation -> ${target}`);
    assert.equal(result.reportable, false);
  }
  const incomplete = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'eql', target: 'kql', query: 'any where EventID ==' })));
  assert.equal(incomplete.status, 'incomplete');
  assert.equal(incomplete.reportable, false);
  assert.equal(incomplete.output, '');
  const unsupported = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'kql', target: 'eql', query: 'YourTable | where EventID == 4625 | take 1' })));
  assert.equal(unsupported.status, 'unsupported');
  assert.equal(unsupported.reportable, true);
  assert.equal(JSON.parse(convertQuery('{')).reportable, false);
  assert.equal(JSON.parse(convertQuery(42)).status, 'error');
  console.log(JSON.stringify({ pairs: 36, punctuationTargets: 6, initializationMs: Math.round(initialized - started), maxCallMs: Math.round(maxCallMs) }));
  process.exit(0);
})().catch(error => { console.error(error); process.exit(1); });
