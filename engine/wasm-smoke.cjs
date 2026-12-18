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
      assert.equal(result.status, source === target ? 'success' : 'warning', `${source} -> ${target}: ${JSON.stringify(result.diagnostics)}`);
      assert.equal(result.reportable, false);
      assert.ok(result.output.length);
      assert.deepEqual(result.versions, expectedVersions, 'WASM must report its actual parser dependency versions');
    }
  }
  for (const target of Object.keys(examples)) {
    const result = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'eql', target, query: 'any where user == "a<b&>"' })));
    assert.equal(result.status, target === 'eql' ? 'success' : 'warning', `punctuation -> ${target}`);
    assert.equal(result.reportable, false);
  }
  const rich = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'kql', target: 'spl', query: 'SecurityEvent | where score >= 1.5 and user in ("Alice", "Bob") | sort by record_id asc | take 7' })));
  assert.equal(rich.status, 'warning');
  assert.equal(rich.output, 'search index=YOUR_INDEX | where (score >= 1.5 AND (user = "Alice" OR user = "Bob")) | sort 0 -record_id | reverse | head 7');
  assert.ok(rich.diagnostics.some(item => item.code === 'data-source-mapping' && item.message.includes('SecurityEvent') && item.message.includes('YOUR_INDEX')));
  const ordered = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'kql', target: 'eql', query: 'YourTable | sort by record_id asc | take 7 | where score > 1' })));
  assert.equal(ordered.output, '');
  assert.equal(ordered.status, 'unsupported');
  const nullable = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'kql', target: 'spl', query: 'YourTable | where isnull(x) and x != 1' })));
  assert.equal(nullable.status, 'warning');
  assert.equal(nullable.output, 'search index=YOUR_INDEX | where (isnull(x) AND (isnull(x) OR x != 1))');
  const nullableNegation = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'spl', target: 'kql', query: 'search index=a | where NOT (x=1)' })));
  assert.equal(nullableNegation.status, 'warning');
  assert.equal(nullableNegation.output, 'Source | where (not (isnull(x)) and not (x == 1))');
  for (const [query, expected] of [
    ['index=alpha | where in(x,-3,2) | table x', 'Source | where (x == -3 or x == 2) | project x'],
    ['index=alpha | where x IN(-3,2) OR isnull(x)', 'Source | where ((x == -3 or x == 2) or isnull(x))'],
  ]) {
    const result = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'spl', target: 'kql', query })));
    assert.equal(result.status, 'warning');
    assert.equal(result.output, expected);
    assert.equal(result.reportable, false);
  }
  for (const query of ['index=alpha | where in(x,-3,"2") | table x', 'index=alpha | where in(x,-3,abs(y)) | table x']) {
    const result = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'spl', target: 'kql', query })));
    assert.equal(result.status, 'unsupported');
    assert.equal(result.output, '');
    const native = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'spl', target: 'spl', query })));
    assert.equal(native.status, 'success');
    assert.equal(native.output, query);
  }
  for (const [query, expected] of [
    ['(index=alpha AND (x = -6)) OR (index=beta AND (x = -6)) OR (index=gamma AND (y = -3)) | table index id x y', 'Source_1 | extend index="alpha" | where x == -6 | union (Source_2 | extend index="beta" | where x == -6), (Source_3 | extend index="gamma" | where y == -3) | project index, id, x, y'],
    ['index=alpha x=-6 | table id', 'Source | where x == -6 | project id'],
    ['index=alpha NOT x=-6 | table id', 'Source | where not (x == -6) | project id'],
    ['index=alpha x!=-6 | table id', 'Source | where (not (isnull(x)) and x != -6) | project id'],
  ]) {
    const result = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'spl', target: 'kql', query })));
    assert.equal(result.status, 'warning', `signed SEARCH must retain original source ownership: ${query}`);
    assert.equal(result.output, expected);
    assert.equal(result.reportable, false);
    const native = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'spl', target: 'spl', query })));
    assert.equal(native.status, 'success');
    assert.equal(native.output, query);
    assert.equal(native.reportable, false);
  }
  for (const query of ['index=alpha x=-6foo | table x', 'index=alpha x=-6ANDy=1 | table x', 'index=alpha x=-6+7 | table x']) {
    for (const target of ['kql', 'spl']) {
      const result = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'spl', target, query })));
      assert.equal(result.status, 'incomplete', 'unproved contiguous signed operands must not be split into complete predicates');
      assert.equal(result.output, '');
      assert.equal(result.reportable, false);
    }
  }
  const snapshotSource = 'Events | extend a=2,b=7 | extend a=b+1,b=a-1 | project a,b';
  const snapshot = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'kql', target: 'spl', query: snapshotSource })));
  assert.equal(snapshot.status, 'warning');
  assert.equal(snapshot.output, 'search index=YOUR_INDEX | eval a=2 | eval b=7 | eval a=json_array((b + 1), (a - 1)) | eval b=json_extract(a, "{1}") | eval a=json_extract(a, "{0}") | table a b');
  assert.ok(snapshot.diagnostics.some(item => item.code === 'target-compatibility' && item.message.includes('json_array') && item.message.includes('json_extract')));
  const recoveredSnapshot = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'spl', target: 'kql', query: snapshot.output })));
  assert.equal(recoveredSnapshot.status, 'warning');
  assert.equal(recoveredSnapshot.output, 'Source | extend a=2 | extend b=7 | extend a=(b + 1), b=(a - 1) | project a, b');
  const legacySnapshot = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'spl', target: 'kql', query: 'search index=YOUR_INDEX | eval a=2 | eval b=7 | eval a=json_object("0", (b + 1), "1", (a - 1)) | eval b=json_extract_exact(a, "1") | eval a=json_extract_exact(a, "0") | table a b' })));
  assert.equal(legacySnapshot.status, 'warning');
  assert.equal(legacySnapshot.output, 'Source | extend a=2 | extend b=7 | extend a=(b + 1), b=(a - 1) | project a, b');
  for (const query of ['Events | extend a=b,b=a', 'Events | extend a=9007199254740991,b=1 | extend a=(a+b)-b,b=a']) {
    const unsafe = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'kql', target: 'spl', query })));
    assert.equal(unsafe.status, 'unsupported');
    assert.equal(unsafe.output, '');
    const native = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'kql', target: 'kql', query })));
    assert.equal(native.status, 'success');
    assert.equal(native.output, query);
    assert.ok(!native.diagnostics.some(item => item.code === 'target-compatibility'));
  }
  const scientific = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'kql', target: 'spl', query: 'YourTable | where x > 165.125e-2' })));
  assert.equal(scientific.output, 'search index=YOUR_INDEX | where x > 1.65125');
  const dotted = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'spl', target: 'kql', query: 'search index=a | where \'process.name\'="cmd.exe"' })));
  assert.equal(dotted.output, 'Source | where ["process.name"] == "cmd.exe"');
  const nullComparison = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'kql', target: 'spl', query: 'YourTable | where score == null' })));
  assert.equal(nullComparison.status, 'unsupported');
  assert.equal(nullComparison.output, '');
  assert.equal(nullComparison.reportable, true);
  const literalQuestion = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'spl', target: 'kql', query: 'search index=x user="Ali?e"' })));
  assert.equal(literalQuestion.output, 'Source | where user =~ "Ali?e"');
  const sorted = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'spl', target: 'kql', query: 'search index=x | sort 0 -score, +user desc' })));
  assert.equal(sorted.output, 'Source | sort by score asc nulls last, user desc');
  const multiKey = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'kql', target: 'spl', query: 'T | sort by timestamp asc, record_id asc | take 7' })));
  assert.equal(multiKey.status, 'warning');
  assert.equal(multiKey.output, 'search index=YOUR_INDEX | sort 0 -timestamp, -record_id | reverse | head 7');
  const multiSource = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'kql', target: 'spl', query: 'union SecurityEvent, DeviceEvents | where score > 1 | where score < 3 | sort by timestamp asc, record_id asc | take 7' })));
  assert.equal(multiSource.status, 'warning');
  assert.equal(multiSource.reportable, false);
  assert.equal(multiSource.output, 'search (index=YOUR_INDEX_1 OR index=YOUR_INDEX_2) | where (score > 1 AND score < 3) | sort 0 -timestamp, -record_id | reverse | head 7');
  assert.ok(multiSource.diagnostics.some(item => item.code === 'data-source-mapping' && item.message.includes('SecurityEvent') && item.message.includes('DeviceEvents')));
  for (const [source, target, query, expected] of [
    ['kql', 'spl', 'union (T1 | where x==1 | extend y=x+1),(T2 | where x==2 | extend y=x*2) | where y>2', 'search index=YOUR_INDEX_1 | where x = 1 | eval y=(x + 1) | union [ search index=YOUR_INDEX_2 | where x = 2 | eval y=(x * 2) ] | where y > 2'],
    ['spl', 'kql', 'search index=a | stats count AS n by host', 'Source | where isnotnull(host) | summarize n=count() by host'],
    ['kql', 'spl', 'T | summarize n=count() by host', 'search index=YOUR_INDEX | eval __qc_group_null_1=if(isnull(host), 1, 0), __qc_group_key_1=coalesce(host, "") | stats count AS n by __qc_group_null_1, __qc_group_key_1 | eval host=if(__qc_group_null_1 == 1, null(), __qc_group_key_1) | fields - __qc_group_null_1 __qc_group_key_1'],
    ['spl', 'kql', 'search index=a | eval n=floor(1.5)', 'Source | extend n=bin(1.5, 1)'],
    ['kql', 'spl', 'T | extend s="a""b" | project s', 'search index=YOUR_INDEX | eval s="ab" | table s'],
    ['spl', 'kql', 'search index=a | eval where=1 | table where', 'Source | extend ["where"]=1 | project ["where"]'],
    ['spl', 'kql', 'search index=a | eval a=1,a=a+2,b=a,a=4 | table a b', 'Source | extend a=1 | extend a=(a + 2) | extend b=a | extend a=4 | project a, b'],
    ['kql', 'spl', 'let a=T | where x==1; let b=a | extend y=x+1; b | project y', 'search index=YOUR_INDEX | where x = 1 | eval y=(x + 1) | table y'],
    ['kql', 'spl', 'T | project x,y,z | sort by x asc,y asc,z desc', 'search index=YOUR_INDEX | table x y z | eval __qc_sort_null_1=if(isnull(x), 1, 0), __qc_sort_null_2=if(isnull(y), 1, 0) | sort 0 -__qc_sort_null_1, +x, -__qc_sort_null_2, +y, -z | fields - __qc_sort_null_1 __qc_sort_null_2'],
    ['kql', 'leql', 'T | project x,y | where x==1', 'select(x, y) where(x = 1)'],
    ['leql', 'spl', 'select(original as renamed) where(original=1)', 'search index=YOUR_INDEX | where original = 1 | eval renamed=original | table renamed'],
    ['kql', 'spl', 'let unused_threshold=1; let threshold=3; T | where x==threshold', 'search index=YOUR_INDEX | where x = 3'],
    ['leql', 'spl', 'select(x) where(x="*")', 'search index=YOUR_INDEX | where x = "*" | table x'],
  ]) {
    const result = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source, target, query })));
    assert.equal(result.status, 'warning', `${source}->${target}: ${query}`);
    assert.equal(result.output, expected);
    assert.equal(result.reportable, false);
  }
  for (const query of ['T | where p.true == 1', 'Events | where code==1 or TimeGenerated>ago(30d)']) {
    const result = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'kql', target: 'spl', query })));
    assert.equal(result.output, '', `unmapped access or unmodeled temporal predicate must not be dropped: ${query}`);
  }
  for (const [source, query] of [
    ['leql', 'select("process.name" as name) where(x=1)'],
    ['leql', 'where(process.name=1)'],
    ['spl', "search index=a | where 'process.name'=1"],
  ]) {
    const target = source === 'leql' ? 'kql' : 'leql';
    const result = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source, target, query })));
    assert.equal(result.status, 'unsupported');
    assert.equal(result.output, '', 'nested LEQL keys must not become flat column names');
  }
  for (const [source, target, query, expected] of [
    ['kql', 'spl', '["事件 表.1"] | project code', 'search index=YOUR_INDEX | table code'],
    ['kql', 'spl', 'let chosen=["Events.With.Dot"]; chosen | project code', 'search index=YOUR_INDEX | table code'],
    ['spl', 'kql', 'search index=alpha | union [search index=ALPHA] | table code', 'Source | union (Source) | project code'],
    ['spl', 'kql', 'search (index=001 OR index=1) | table code', 'union Source_1, Source_2 | project code'],
  ]) {
    const result = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source, target, query })));
    assert.equal(result.status, 'warning');
    assert.equal(result.output, expected);
    assert.equal(result.reportable, false);
  }
  for (const query of ['let | project code', 'Events | union (let) | project code', 'union let, Events | project code', 'database("prod").Events | project code']) {
    const result = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'kql', target: 'spl', query })));
    assert.equal(result.output, '', 'the complete physical source expression must be represented');
  }
  for (const [source, target, query, expected] of [
    ['spl', 'kql', 'index=ALPHA | table index', 'Source | extend index="alpha" | project index'],
    ['spl', 'kql', '(index=001 OR index=1) | table index', 'Source_1 | extend index="001" | union (Source_2 | extend index="1") | project index'],
    ['spl', 'kql', 'index=alpha | fields - index | union [search index=beta] | where isnull(index) | table code', 'Source_1 | project-away index | union (Source_2 | extend index="beta" | take 0) | project code'],
    ['spl', 'kql', 'index=alpha | fields - v | union [search index=beta | eval v=""] | where isnotnull(v) | table v', 'Source_1 | project-away v | take 0 | union (Source_2 | extend v="") | project v'],
    ['spl', 'kql', 'index=alpha | fields - v | union [search index=beta | eval v="x"] | where isnotnull(v) | eval copy=v | table copy', 'Source_1 | project-away v | take 0 | union (Source_2 | extend v="x") | extend copy=v | project copy'],
    ['spl', 'kql', 'index=alpha | fields - v | union [search index=beta | eval v="x"] | stats count AS n by v | table v n', 'Source_1 | project-away v | take 0 | union (Source_2 | extend v="x") | where isnotnull(v) | summarize n=count() by v | project v, n'],
    ['kql', 'spl', 'Events | take 0 | summarize n=count()', 'search index=YOUR_INDEX | head 0 | stats count AS n'],
    ['kql', 'eql', 'Events | take 0', 'any where true | head 0'],
  ]) {
    const result = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source, target, query })));
    assert.equal(result.status, 'warning');
    assert.equal(result.output, expected);
    assert.equal(result.reportable, false);
    if (query.includes('take 0')) assert.ok(!result.diagnostics.some(item => item.code === 'row-order'));
  }
  for (const query of [
    'index=alpha earliest=-1h | table index',
    'index=alpha | union [search index=beta latest=now] | table code',
    'index=alpha | eval v="001" | union [search index=beta | table code] | where v=1 | table code',
    'index=alpha | stats sum(index) AS n',
    'index=001 | stats min(index) AS n',
    'index=alpha | fields - index | union [search index=beta] | table index',
    'index=alpha | fields - v | union [search index=beta | eval v="x"] | where isnull(v) | table v',
    'index=alpha | eval v="x" | fields - w | union [search index=beta | eval w="y" | fields - v] | where isnotnull(v) | table v w',
  ]) {
    const result = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'spl', target: 'kql', query })));
    assert.equal(result.status, 'unsupported');
    assert.equal(result.output, '', 'time, type and missing-string semantics must not be lost');
    const native = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'spl', target: 'spl', query })));
    assert.equal(native.status, 'success');
    assert.equal(native.output, query);
  }
  for (const [source, target, query, expected] of [
    ['spl', 'kql', '(index=alpha code=1) OR (index=beta code=2) | table code', 'Source_1 | where code == 1 | union (Source_2 | where code == 2) | project code'],
    ['spl', 'kql', 'NOT (index!=alpha) code=1 | table code', 'Source | where code == 1 | project code'],
    ['spl', 'kql', 'index=alpha NOT index=alpha | stats count AS n', 'Source | take 0 | summarize n=count()'],
    ['spl', 'kql', '(index=alpha code=1) OR (index=beta code=2) | sort 0 +code | head 1 | table code', 'Source_1 | where code == 1 | union (Source_2 | where code == 2) | sort by code asc nulls last | take 1 | project code'],
    ['kql', 'spl', 'Events | take 0 | take 1', 'search index=YOUR_INDEX | head 0 | head 1'],
    ['kql', 'spl', 'Events | summarize n=count() | take 1', 'search index=YOUR_INDEX | stats count AS n | head 1'],
    ['kql', 'spl', 'Events | summarize n=count() | where false | take 1', 'search index=YOUR_INDEX | stats count AS n | where false() | head 1'],
  ]) {
    const result = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source, target, query })));
    assert.equal(result.status, 'warning');
    assert.equal(result.output, expected);
    assert.equal(result.reportable, false);
    if (source === 'kql') assert.ok(!result.diagnostics.some(item => item.code === 'row-order'));
  }
  for (const [source, target, query] of [
    ['kql', 'spl', 'Events | summarize n=count() | where isnan(n) | take 1'],
    ['kql', 'spl', 'Events | summarize n=count() | where true or isnan(n) | take 1'],
    ['spl', 'kql', 'index!=alpha | union [search index=beta earliest=-1h] | table code'],
  ]) {
    const result = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source, target, query })));
    assert.equal(result.status, 'unsupported');
    assert.equal(result.output, '', 'every source WHERE/SEARCH policy must remain represented');
    const native = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source, target: source, query })));
    assert.equal(native.status, 'success');
    assert.equal(native.output, query);
  }
  const duplicateLET = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'kql', target: 'spl', query: 'let n=1; let n=2; T | where x==n' })));
  assert.equal(duplicateLET.status, 'error');
  assert.equal(duplicateLET.output, '');
  assert.equal(duplicateLET.reportable, false);
  assert.equal(duplicateLET.diagnostics[0].code, 'invalid-source');
  const removedColumn = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'kql', target: 'spl', query: 'Events | project a | extend b=c' })));
  assert.equal(removedColumn.status, 'error');
  assert.equal(removedColumn.output, '');
  assert.equal(removedColumn.reportable, false);
  assert.equal(removedColumn.diagnostics[0].code, 'invalid-source');
  const missingSPLInput = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'spl', target: 'kql', query: 'search index=events | table a | eval b=c' })));
  assert.equal(missingSPLInput.status, 'warning');
  assert.equal(missingSPLInput.output, 'Source | project a | project-away b');
  assert.equal(missingSPLInput.reportable, false);
  for (const [query, expected] of [
    ['index=alpha | fields - a | eval b=a | table code', 'Source | project-away a | project-away b | project code'],
    ['index=alpha | fields - a | eval b=a,c=b | table code', 'Source | project-away a | project-away b | project-away c | project code'],
  ]) {
    const result = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'spl', target: 'kql', query })));
    assert.equal(result.status, 'warning');
    assert.equal(result.output, expected);
    assert.equal(result.reportable, false);
  }
  for (const [source, target, query] of [
    ['kql', 'spl', 'union (Left | extend a=1),(Right | extend a="x")'],
    ['spl', 'kql', '| union [search index=left | eval a=1] [search index=right | eval a=1.0]'],
  ]) {
    const result = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source, target, query })));
    assert.equal(result.status, 'unsupported');
    assert.equal(result.output, '', 'a mixed-type UNION needs its typed column identities preserved');
    assert.equal(result.reportable, true);
    assert.match(result.diagnostics[0].message, /UNION.*type.*schema/);
  }
  const distinctCallable = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'kql', target: 'spl', query: 'Events | extend a=ABS(1)' })));
  assert.equal(distinctCallable.status, 'unsupported');
  assert.equal(distinctCallable.output, '', 'KQL callable names retain case-sensitive identity');
  for (const [source, query] of [
    ['leql', 'where(x = 1) calculate(count)'],
    ['kql', 'YourTable | where EventID == 4625 | take 1'],
    ['spl', 'search index=x ip="10.10.10.0/24"'],
  ]) {
    const result = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source, target: 'eql', query })));
    assert.equal(result.status, 'unsupported');
    assert.equal(result.output, '');
    assert.equal(result.reportable, true);
  }
  const incomplete = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'eql', target: 'kql', query: 'any where EventID ==' })));
  assert.equal(incomplete.status, 'incomplete');
  assert.equal(incomplete.reportable, false);
  assert.equal(incomplete.output, '');
  const unsupported = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'kql', target: 'eql', query: 'YourTable | where EventID == 4625 | summarize dcount(User)' })));
  assert.equal(unsupported.status, 'unsupported');
  assert.equal(unsupported.reportable, true);
  assert.equal(JSON.parse(convertQuery('{')).reportable, false);
  assert.equal(JSON.parse(convertQuery(42)).status, 'error');
  for (const [target, expected] of [
    ['sigma', 'title: Converted filter\nlogsource: {}\ndetection:\n  s0:\n    YOUR_SOURCE_FIELD|cased: "YOUR_SOURCE_1"\n  s1:\n    YOUR_SOURCE_FIELD|cased: "YOUR_SOURCE_2"\n  condition: (s0 or s1)\n'],
    ['eql', 'any where (YOUR_SOURCE_FIELD == "YOUR_SOURCE_1" or YOUR_SOURCE_FIELD == "YOUR_SOURCE_2")'],
    ['fql', "(YOUR_SOURCE_FIELD:['YOUR_SOURCE_1'],YOUR_SOURCE_FIELD:['YOUR_SOURCE_2'])"],
    ['leql', 'where((YOUR_SOURCE_FIELD = "YOUR_SOURCE_1" OR YOUR_SOURCE_FIELD = "YOUR_SOURCE_2"))'],
  ]) {
    const response = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'kql', target, query: 'DeviceEvents\n| union Foo' })));
    assert.equal(response.status, 'warning');
    assert.equal(response.output, expected);
    assert.equal(response.reportable, false);
    assert.ok(response.diagnostics.some(item => item.code === 'data-source-mapping' && item.message.includes('DeviceEvents') && item.message.includes('Foo') && item.message.includes('identical complete field schemas')));
  }
  console.log(JSON.stringify({ pairs: 36, punctuationTargets: 6, initializationMs: Math.round(initialized - started), maxCallMs: Math.round(maxCallMs) }));
  process.exit(0);
})().catch(error => { console.error(error); process.exit(1); });
