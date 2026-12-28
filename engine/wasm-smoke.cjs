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
  const convert = (source, target, query) => JSON.parse(convertQuery(JSON.stringify({ id: ++id, source, target, query })));
  // A pinned result checks its full output text, status, fidelity and carried parts.
  const assertExact = (result, output, carried = []) => {
    assert.equal(result.status, 'success');
    assert.equal(result.fidelity, 'exact');
    assert.equal(result.output, output);
    assert.equal(result.reportable, false);
    assert.deepEqual((result.carried ?? []).map(part => part.text), carried);
  };
  const assertNotes = (result, output, carried = [], noteCodes = []) => {
    assert.equal(result.status, 'warning');
    assert.equal(result.fidelity, 'notes');
    assert.equal(result.output, output);
    assert.equal(result.reportable, false);
    assert.deepEqual((result.carried ?? []).map(part => part.text), carried);
    assert.deepEqual((result.notes ?? []).map(note => note.code), noteCodes);
  };
  const assertPartial = (result, output, carried) => {
    assert.equal(result.status, 'partial');
    assert.equal(result.fidelity, 'partial');
    assert.equal(result.output, output);
    assert.equal(result.reportable, true);
    assert.deepEqual((result.carried ?? []).map(part => part.text), carried);
  };
  for (const [source, query] of Object.entries(examples)) {
    for (const target of Object.keys(examples)) {
      const before = performance.now();
      const result = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source, target, query })));
      maxCallMs = Math.max(maxCallMs, performance.now() - before);
      assert.equal(result.id, id);
      assert.equal(result.status, 'success', `${source} -> ${target}: ${JSON.stringify(result.diagnostics)}`);
      assert.equal(result.fidelity, 'exact', `${source} -> ${target}`);
      assert.equal(result.reportable, false);
      assert.ok(result.output.length);
      assert.deepEqual(result.versions, expectedVersions, 'WASM must report its actual parser dependency versions');
    }
  }
  for (const target of Object.keys(examples)) {
    const result = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'eql', target, query: 'any where user == "a<b&>"' })));
    assert.equal(result.status, 'success', `punctuation -> ${target}`);
    assert.equal(result.fidelity, 'exact', `punctuation -> ${target}`);
    assert.equal(result.reportable, false);
  }
  const rich = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'kql', target: 'spl', query: 'SecurityEvent | where score >= 1.5 and user in ("Alice", "Bob") | sort by record_id asc | take 7' })));
  assertExact(rich, '```DATA SOURCE (kql): replace the placeholder with your data source.\n> SecurityEvent```\nsearch index=YOUR_INDEX score>=1.5\n| where user IN ("Alice", "Bob")\n| eval sort_key=if(isnull(record_id), 0, 1)\n| sort 0 sort_key, record_id\n| fields - sort_key\n| head 7', ['SecurityEvent']);
  assert.ok(rich.diagnostics.some(item => item.code === 'data-source-mapping' && item.message.includes('YOUR_INDEX')));
  const ordered = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'kql', target: 'eql', query: 'YourTable | sort by record_id asc | take 7 | where score > 1' })));
  assertPartial(ordered, '', ['YourTable', 'sort by record_id asc', 'take 7', 'where score > 1']);
  const nullable = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'kql', target: 'spl', query: 'YourTable | where isnull(x) and x != 1' })));
  assertExact(nullable, '```DATA SOURCE (kql): replace the placeholder with your data source.\n> YourTable```\nsearch index=YOUR_INDEX NOT x=* NOT x=1', ['YourTable']);
  const nullableNegation = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'spl', target: 'kql', query: 'search index=a | where NOT (x=1)' })));
  assertExact(nullableNegation, '// DATA SOURCE (spl): replace the placeholder with your data source.\n// > index=a\nSource\n| where isnotempty(x) and x != 1', ['index=a']);
  for (const [query, expected] of [
    ['index=alpha | where in(x,-3,2) | table x', '// DATA SOURCE (spl): replace the placeholder with your data source.\n// > index=alpha\nSource\n| where x in (-3, 2)\n| project x'],
    ['index=alpha | where x IN(-3,2) OR isnull(x)', '// DATA SOURCE (spl): replace the placeholder with your data source.\n// > index=alpha\nSource\n| where x in (-3, 2) or isempty(x)'],
  ]) {
    const result = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'spl', target: 'kql', query })));
    assertExact(result, expected, ['index=alpha']);
  }
  for (const [query, expected] of [
    ['index=alpha | where in(x,-3,"2") | table x', '// DATA SOURCE (spl): replace the placeholder with your data source.\n// > index=alpha\nSource\n| where x in (-3, "2")\n| project x'],
    ['index=alpha | where in(x,-3,abs(y)) | table x', '// DATA SOURCE (spl): replace the placeholder with your data source.\n// > index=alpha\nSource\n| where x in (-3, abs(y))\n| project x'],
  ]) {
    const result = convert('spl', 'kql', query);
    assertExact(result, expected, ['index=alpha']);
    const native = convert('spl', 'spl', query);
    assertExact(native, query);
  }
  for (const [query, expected] of [
    ['(index=alpha AND (x = -6)) OR (index=beta AND (x = -6)) OR (index=gamma AND (y = -3)) | table index id x y', 'Source\n| where index =~ "alpha" and x == -6 or index =~ "beta" and x == -6 or index =~ "gamma" and y == -3\n| project index, id, x, y'],
    ['index=alpha x=-6 | table id', '// DATA SOURCE (spl): replace the placeholder with your data source.\n// > index=alpha\nSource\n| where x == -6\n| project id'],
    ['index=alpha NOT x=-6 | table id', '// DATA SOURCE (spl): replace the placeholder with your data source.\n// > index=alpha\nSource\n| where x != -6\n| project id'],
    ['index=alpha x!=-6 | table id', '// DATA SOURCE (spl): replace the placeholder with your data source.\n// > index=alpha\nSource\n| where isnotempty(x) and x != -6\n| project id'],
  ]) {
    const result = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'spl', target: 'kql', query })));
    if (query.startsWith('(index=')) assertNotes(result, expected, [], ['assumed-definition']);
    else assertExact(result, expected, ['index=alpha']);
    const native = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'spl', target: 'spl', query })));
    assertExact(native, query);
  }
  for (const operand of ['-6foo', '-6ANDy=1', '-6+7']) {
    const query = `index=alpha x=${operand} | table x`;
    const result = convert('spl', 'kql', query);
    assertExact(result, `// DATA SOURCE (spl): replace the placeholder with your data source.\n// > index=alpha\nSource\n| where x =~ "${operand}"\n| project x`, ['index=alpha']);
    assertExact(convert('spl', 'spl', query), query);
  }
  const snapshotSource = 'Events | extend a=2,b=7 | extend a=b+1,b=a-1 | project a,b';
  const snapshot = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'kql', target: 'spl', query: snapshotSource })));
  assertExact(snapshot, '```DATA SOURCE (kql): replace the placeholder with your data source.\n> Events```\nsearch index=YOUR_INDEX\n| eval a=2, b=7\n| eval source_a=a\n| eval a=b + 1, b=source_a - 1\n| fields - source_a\n| table a b', ['Events']);
  assert.ok(snapshot.diagnostics.some(item => item.code === 'data-source-mapping' && item.message.includes('YOUR_INDEX')));
  const recoveredSnapshot = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'spl', target: 'kql', query: snapshot.output })));
  assertExact(recoveredSnapshot, 'Events\n| extend a = 2, b = 7\n| extend a = b + 1, b = a - 1\n| project a, b');
  const legacySnapshot = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'spl', target: 'kql', query: 'search index=YOUR_INDEX | eval a=2 | eval b=7 | eval a=json_object("0", (b + 1), "1", (a - 1)) | eval b=json_extract_exact(a, "1") | eval a=json_extract_exact(a, "0") | table a b' })));
  assertExact(legacySnapshot, 'Source\n| extend a = 2\n| extend b = 7\n| extend a = bag_pack("0", b + 1, "1", a - 1)\n| extend b = parse_json(a)["1"]\n| extend a = parse_json(a)["0"]\n| project a, b');
  for (const [query, expected] of [
    ['Events | extend a=b,b=a', '```DATA SOURCE (kql): replace the placeholder with your data source.\n> Events```\nsearch index=YOUR_INDEX\n| eval source_a=a\n| eval a=b, b=source_a\n| fields - source_a'],
    ['Events | extend a=9007199254740991,b=1 | extend a=(a+b)-b,b=a', '```DATA SOURCE (kql): replace the placeholder with your data source.\n> Events```\nsearch index=YOUR_INDEX\n| eval a=9007199254740991, b=1\n| eval source_a=a\n| eval a=a + b - b, b=source_a\n| fields - source_a'],
  ]) {
    const swapped = convert('kql', 'spl', query);
    assertExact(swapped, expected, ['Events']);
    const native = convert('kql', 'kql', query);
    assertExact(native, query);
    assert.ok(!native.diagnostics.some(item => item.code === 'target-compatibility'));
  }
  // A scientific number is written as the decimal number it stands for; the
  // comparison is a search term, as every numeric comparison is.
  const scientific = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'kql', target: 'spl', query: 'YourTable | where x > 165.125e-2' })));
  assertExact(scientific, '```DATA SOURCE (kql): replace the placeholder with your data source.\n> YourTable```\nsearch index=YOUR_INDEX x>1.65125', ['YourTable']);
  const dotted = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'spl', target: 'kql', query: 'search index=a | where \'process.name\'="cmd.exe"' })));
  assertExact(dotted, '// DATA SOURCE (spl): replace the placeholder with your data source.\n// > index=a\nSource\n| where [\'process.name\'] == "cmd.exe"', ['index=a']);
  const nullComparison = convert('kql', 'spl', 'YourTable | where score == null');
  assertNotes(nullComparison, '```DATA SOURCE (kql): replace the placeholder with your data source.\n> YourTable```\nsearch index=YOUR_INDEX\n| where score = null', ['YourTable'], ['assumed-definition']);
  assert.ok(nullComparison.notes[0].message.includes('null is read as the name of a column'));
  const literalQuestion = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'spl', target: 'kql', query: 'search index=x user="Ali?e"' })));
  assertExact(literalQuestion, '// DATA SOURCE (spl): replace the placeholder with your data source.\n// > index=x\nSource\n| where user =~ "Ali?e"', ['index=x']);
  const sorted = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'spl', target: 'kql', query: 'search index=x | sort 0 -score, +user desc' })));
  assertExact(sorted, '// DATA SOURCE (spl): replace the placeholder with your data source.\n// > index=x\nSource\n| sort by score asc nulls last, user desc', ['index=x']);
  const multiKey = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'kql', target: 'spl', query: 'T | sort by timestamp asc, record_id asc | take 7' })));
  assertExact(multiKey, '```DATA SOURCE (kql): replace the placeholder with your data source.\n> T```\nsearch index=YOUR_INDEX\n| eval sort_key=if(isnull(timestamp), 0, 1)\n| eval sort_key_3=if(isnull(record_id), 0, 1)\n| sort 0 sort_key, timestamp, sort_key_3, record_id\n| fields - sort_key sort_key_3\n| head 7', ['T']);
  const multiSource = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'kql', target: 'spl', query: 'union SecurityEvent, DeviceEvents | where score > 1 | where score < 3 | sort by timestamp asc, record_id asc | take 7' })));
  assertExact(multiSource, '```DATA SOURCE (kql, index=YOUR_INDEX_1): replace the placeholder with your data source.\n> SecurityEvent```\n```DATA SOURCE (kql, index=YOUR_INDEX_2): replace the placeholder with your data source.\n> DeviceEvents```\n| union [search index=YOUR_INDEX_1] [search index=YOUR_INDEX_2]\n| where score > 1\n| where score < 3\n| eval sort_key=if(isnull(timestamp), 0, 1)\n| eval sort_key_3=if(isnull(record_id), 0, 1)\n| sort 0 sort_key, timestamp, sort_key_3, record_id\n| fields - sort_key sort_key_3\n| head 7', ['SecurityEvent', 'DeviceEvents']);
  assert.ok(multiSource.diagnostics.some(item => item.code === 'data-source-mapping' && item.message.includes('YOUR_INDEX')));
  for (const [source, target, query, expected, carried, beside] of [
    ['kql', 'spl', 'union (T1 | where x==1 | extend y=x+1),(T2 | where x==2 | extend y=x*2) | where y>2', '```DATA SOURCE (kql, index=YOUR_INDEX_1): replace the placeholder with your data source.\n> T1```\n```DATA SOURCE (kql, index=YOUR_INDEX_2): replace the placeholder with your data source.\n> T2```\n| union [search index=YOUR_INDEX_1 x=1 | eval y=x + 1] [search index=YOUR_INDEX_2 x=2 | eval y=x * 2]\n| where y > 2', ['T1', 'T2'], ''],
    ['spl', 'kql', 'search index=a | stats count AS n by host', '// DATA SOURCE (spl): replace the placeholder with your data source.\n// > index=a\nSource\n| where isnotempty(host)\n| summarize n = count() by host', ['index=a'], ''],
    ['kql', 'spl', 'T | summarize n=count() by host', '```DATA SOURCE (kql): replace the placeholder with your data source.\n> T```\nsearch index=YOUR_INDEX\n| fillnull value="" host\n| stats count AS n BY host', ['T'], ''],
    ['spl', 'kql', 'search index=a | eval n=floor(1.5)', '// DATA SOURCE (spl): replace the placeholder with your data source.\n// > index=a\nSource\n| extend n = bin(1.5, 1)', ['index=a'], ''],
    ['kql', 'spl', 'T | extend s="a""b" | project s', '```DATA SOURCE (kql): replace the placeholder with your data source.\n> T```\nsearch index=YOUR_INDEX\n| eval s="ab"\n| table s', ['T'], ''],
    ['spl', 'kql', 'search index=a | eval a=1,a=a+2,b=a,a=4 | table a b', '// DATA SOURCE (spl): replace the placeholder with your data source.\n// > index=a\nSource\n| extend a = 1\n| extend a = a + 2\n| extend b = a, a = 4\n| project a, b', ['index=a'], ''],
    ['kql', 'spl', 'let a=T | where x==1; let b=a | extend y=x+1; b | project y', '```DATA SOURCE (kql): replace the placeholder with your data source.\n> T```\nsearch index=YOUR_INDEX x=1\n| eval y=x + 1\n| table y', ['T'], ''],
    ['kql', 'spl', 'T | project x,y,z | sort by x asc,y asc,z desc', '```DATA SOURCE (kql): replace the placeholder with your data source.\n> T```\nsearch index=YOUR_INDEX\n| table x y z\n| eval sort_key=if(isnull(x), 0, 1)\n| eval sort_key_3=if(isnull(y), 0, 1)\n| sort 0 sort_key, x, sort_key_3, y, -z\n| fields - sort_key sort_key_3', ['T'], ''],
    ['kql', 'leql', 'T | project x,y | where x==1', 'select(x, y) where(x = 1)', ['T'], 'DATA SOURCE (kql): replace the placeholder with your data source.\n> T'],
    ['leql', 'spl', 'select(original as renamed) where(original=1)', 'search index=YOUR_INDEX original=1\n| eval renamed=original\n| table renamed', [], ''],
    ['kql', 'spl', 'let unused_threshold=1; let threshold=3; T | where x==threshold', '```let unused_threshold=1```\n```DATA SOURCE (kql): replace the placeholder with your data source.\n> T```\nsearch index=YOUR_INDEX x=3', ['let unused_threshold=1', 'T'], ''],
    ['leql', 'spl', 'select(x) where(x="*")', 'search index=YOUR_INDEX\n| where x = "*"\n| table x', [], ''],
  ]) {
    const result = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source, target, query })));
    assertExact(result, expected, carried);
    assert.equal(result.beside ?? '', beside);
  }
  // A field named where in a table list is a field name, not a dangling word.
  const evalWhere = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'spl', target: 'kql', query: 'search index=a | eval where=1 | table where' })));
  assertExact(evalWhere, '// DATA SOURCE (spl): replace the placeholder with your data source.\n// > index=a\nSource\n| extend [\'where\'] = 1\n| project [\'where\']', ['index=a']);
  const memberPredicate = convert('kql', 'spl', 'T | where p.true == 1');
  assertNotes(memberPredicate, '```DATA SOURCE (kql): replace the placeholder with your data source.\n> T```\nsearch index=YOUR_INDEX\n| where json_extract(p, "true") = 1', ['T'], ['function-nuance']);
  assert.equal(memberPredicate.notes[0].message, 'SPL keeps JSON as text; json_extract reads its members.');
  const flatPredicate = convert('kql', 'spl', 'T | where ["p.true"] == 1');
  assertExact(flatPredicate, '```DATA SOURCE (kql): replace the placeholder with your data source.\n> T```\nsearch index=YOUR_INDEX p.true=1', ['T']);
  const timePredicate = convert('kql', 'spl', 'Events | where code==1 or TimeGenerated>ago(30d)');
  assertExact(timePredicate, '```DATA SOURCE (kql): replace the placeholder with your data source.\n> Events```\nsearch index=YOUR_INDEX\n| where code = 1 OR _time > relative_time(now(), "-30d")', ['Events']);
  for (const [source, target, query, expected, carried, beside] of [
    ['leql', 'kql', 'select("process.name" as name) where(x=1)', 'Source\n| where x == 1\n| project name = [\'process.name\']', [], ''],
    ['leql', 'kql', 'where(process.name=1)', 'Source\n| where [\'process.name\'] == 1', [], ''],
    ['spl', 'leql', "search index=a | where 'process.name'=1", 'where(process.name = 1)', ['index=a'], 'DATA SOURCE (spl): replace the placeholder with your data source.\n> index=a'],
  ]) {
    const result = convert(source, target, query);
    assertExact(result, expected, carried);
    assert.equal(result.beside ?? '', beside);
  }
  for (const [source, target, query, expected, carried] of [
    ['kql', 'spl', '["事件 表.1"] | project code', '```DATA SOURCE (kql): replace the placeholder with your data source.\n> ["事件 表.1"]```\nsearch index=YOUR_INDEX\n| table code', ['["事件 表.1"]']],
    ['spl', 'kql', 'search index=alpha | union [search index=ALPHA] | table code', '// DATA SOURCE (spl, Source_1): replace the placeholder with your data source.\n// > index=alpha\nSource_1\n// DATA SOURCE (spl, Source_2): replace the placeholder with your data source.\n// > index=ALPHA\n| union Source_2\n| project code', ['index=alpha', 'index=ALPHA']],
    ['spl', 'kql', 'search (index=001 OR index=1) | table code', '// DATA SOURCE (spl): replace the placeholder with your data source.\n// > (index=001 OR index=1)\nSource\n| project code', ['(index=001 OR index=1)']],
  ]) {
    const result = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source, target, query })));
    assertExact(result, expected, carried);
  }
  const chosen = convert('kql', 'spl', 'let chosen=["Events.With.Dot"]; chosen | project code');
  assertPartial(chosen, '```PARTIAL TRANSLATION: 1 part is not translated (let). Each is kept below in a NOT TRANSLATED comment at its place.```\n```NOT TRANSLATED (kql, not-mapped, let): no translation rule for this step yet.\n> let chosen=["Events.With.Dot"]```\n```DATA SOURCE (kql): replace the placeholder with your data source.\n> chosen```\nsearch index=YOUR_INDEX\n| table code', ['let chosen=["Events.With.Dot"]', 'chosen']);
  // I1: a table named let must not be dropped from a union; the bare let is incomplete.
  const bareLet = convert('kql', 'spl', 'let | project code');
  assert.equal(bareLet.status, 'incomplete');
  assert.equal(bareLet.output, '');
  assert.equal(bareLet.reportable, false);
  const unionLet = convert('kql', 'spl', 'Events | union (let) | project code');
  assertNotes(unionLet, '```DATA SOURCE (kql, index=YOUR_INDEX_1): replace the placeholder with your data source.\n> Events```\nsearch index=YOUR_INDEX_1\n```DATA SOURCE (kql, index=YOUR_INDEX_2): replace the placeholder with your data source.\n> let```\n| append [search index=YOUR_INDEX_2]\n| table code', ['Events', 'let'], ['result-limit']);
  assert.ok(unionLet.notes[0].message.includes('50,000'));
  for (const [query, expected, carried] of [
    ['union let, Events | project code', '```DATA SOURCE (kql, index=YOUR_INDEX_1): replace the placeholder with your data source.\n> let```\n```DATA SOURCE (kql, index=YOUR_INDEX_2): replace the placeholder with your data source.\n> Events```\n| union [search index=YOUR_INDEX_1] [search index=YOUR_INDEX_2]\n| table code', ['let', 'Events']],
    ['database("prod").Events | project code', '```DATA SOURCE (kql): replace the placeholder with your data source.\n> database("prod").Events```\nsearch index=YOUR_INDEX\n| table code', ['database("prod").Events']],
  ]) {
    const result = convert('kql', 'spl', query);
    assertExact(result, expected, carried);
  }
  for (const [source, target, query, expected, carried] of [
    ['spl', 'kql', 'index=ALPHA | table index', '// DATA SOURCE (spl): replace the placeholder with your data source.\n// > index=ALPHA\nSource\n| project index', ['index=ALPHA']],
    ['spl', 'kql', '(index=001 OR index=1) | table index', '// DATA SOURCE (spl): replace the placeholder with your data source.\n// > (index=001 OR index=1)\nSource\n| project index', ['(index=001 OR index=1)']],
    ['spl', 'kql', 'index=alpha | fields - index | union [search index=beta] | where isnull(index) | table code', '// DATA SOURCE (spl, Source_1): replace the placeholder with your data source.\n// > index=alpha\nSource_1\n| project-away index\n// DATA SOURCE (spl, Source_2): replace the placeholder with your data source.\n// > index=beta\n| union Source_2\n| where isempty(index)\n| project code', ['index=alpha', 'index=beta']],
    ['spl', 'kql', 'index=alpha | fields - v | union [search index=beta | eval v=""] | where isnotnull(v) | table v', '// DATA SOURCE (spl, Source_1): replace the placeholder with your data source.\n// > index=alpha\nSource_1\n| project-away v\n// DATA SOURCE (spl, Source_2): replace the placeholder with your data source.\n// > index=beta\n| union (Source_2 | extend v = "")\n| where isnotempty(v)\n| project v', ['index=alpha', 'index=beta']],
    ['spl', 'kql', 'index=alpha | fields - v | union [search index=beta | eval v="x"] | where isnotnull(v) | eval copy=v | table copy', '// DATA SOURCE (spl, Source_1): replace the placeholder with your data source.\n// > index=alpha\nSource_1\n| project-away v\n// DATA SOURCE (spl, Source_2): replace the placeholder with your data source.\n// > index=beta\n| union (Source_2 | extend v = "x")\n| where isnotempty(v)\n| extend copy = v\n| project copy', ['index=alpha', 'index=beta']],
    ['spl', 'kql', 'index=alpha | fields - v | union [search index=beta | eval v="x"] | stats count AS n by v | table v n', '// DATA SOURCE (spl, Source_1): replace the placeholder with your data source.\n// > index=alpha\nSource_1\n| project-away v\n// DATA SOURCE (spl, Source_2): replace the placeholder with your data source.\n// > index=beta\n| union (Source_2 | extend v = "x")\n| where isnotempty(v)\n| summarize n = count() by v\n| project v, n', ['index=alpha', 'index=beta']],
    ['kql', 'spl', 'Events | take 0 | summarize n=count()', '```DATA SOURCE (kql): replace the placeholder with your data source.\n> Events```\nsearch index=YOUR_INDEX\n| head 0\n| stats count AS n', ['Events']],
    ['kql', 'eql', 'Events | take 0', '// DATA SOURCE (kql): replace the placeholder with your data source.\n// > Events\nany where true\n| head 0', ['Events']],
  ]) {
    const result = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source, target, query })));
    assertExact(result, expected, carried);
    if (query.includes('take 0')) assert.ok(!result.diagnostics.some(item => item.code === 'row-order'));
  }
  for (const [query, expected, carried, noteCodes] of [
    ['index=alpha earliest=-1h | table index', '// DATA SOURCE (spl): replace the placeholder with your data source.\n// > index=alpha\nSource\n| where TimeGenerated >= ago(1h)\n| project index', ['index=alpha'], ['assumed-definition']],
    ['index=alpha | union [search index=beta latest=now] | table code', '// DATA SOURCE (spl, Source_1): replace the placeholder with your data source.\n// > index=alpha\nSource_1\n// DATA SOURCE (spl, Source_2): replace the placeholder with your data source.\n// > index=beta\n| union (Source_2 | where TimeGenerated < now())\n| project code', ['index=alpha', 'index=beta'], ['assumed-definition']],
    ['index=alpha | eval v="001" | union [search index=beta | table code] | where v=1 | table code', '// DATA SOURCE (spl, Source_1): replace the placeholder with your data source.\n// > index=alpha\nSource_1\n| extend v = "001"\n// DATA SOURCE (spl, Source_2): replace the placeholder with your data source.\n// > index=beta\n| union (Source_2 | project code)\n| where v == 1\n| project code', ['index=alpha', 'index=beta'], []],
    ['index=alpha | stats sum(index) AS n', '// DATA SOURCE (spl): replace the placeholder with your data source.\n// > index=alpha\nSource\n| summarize n = sum(index)', ['index=alpha'], []],
    ['index=001 | stats min(index) AS n', '// DATA SOURCE (spl): replace the placeholder with your data source.\n// > index=001\nSource\n| summarize n = min(index)', ['index=001'], []],
    ['index=alpha | fields - index | union [search index=beta] | table index', '// DATA SOURCE (spl, Source_1): replace the placeholder with your data source.\n// > index=alpha\nSource_1\n| project-away index\n// DATA SOURCE (spl, Source_2): replace the placeholder with your data source.\n// > index=beta\n| union Source_2\n| project index', ['index=alpha', 'index=beta'], []],
    ['index=alpha | fields - v | union [search index=beta | eval v="x"] | where isnull(v) | table v', '// DATA SOURCE (spl, Source_1): replace the placeholder with your data source.\n// > index=alpha\nSource_1\n| project-away v\n// DATA SOURCE (spl, Source_2): replace the placeholder with your data source.\n// > index=beta\n| union (Source_2 | extend v = "x")\n| where isempty(v)\n| project v', ['index=alpha', 'index=beta'], []],
    ['index=alpha | eval v="x" | fields - w | union [search index=beta | eval w="y" | fields - v] | where isnotnull(v) | table v w', '// DATA SOURCE (spl, Source_1): replace the placeholder with your data source.\n// > index=alpha\nSource_1\n| extend v = "x"\n| project-away w\n// DATA SOURCE (spl, Source_2): replace the placeholder with your data source.\n// > index=beta\n| union (Source_2 | extend w = "y" | project-away v)\n| where isnotempty(v)\n| project v, w', ['index=alpha', 'index=beta'], []],
  ]) {
    const result = convert('spl', 'kql', query);
    if (noteCodes.length) assertNotes(result, expected, carried, noteCodes);
    else assertExact(result, expected, carried);
    const native = convert('spl', 'spl', query);
    assertExact(native, query);
  }
  for (const [source, target, query, expected, carried] of [
    ['spl', 'kql', '(index=alpha code=1) OR (index=beta code=2) | table code', 'Source\n| where index =~ "alpha" and code == 1 or index =~ "beta" and code == 2\n| project code', []],
    ['spl', 'kql', 'NOT (index!=alpha) code=1 | table code', 'Source\n| where (isempty(index) or index =~ "alpha") and code == 1\n| project code', []],
    ['spl', 'kql', 'index=alpha NOT index=alpha | stats count AS n', '// DATA SOURCE (spl): replace the placeholder with your data source.\n// > index=alpha\nSource\n| where index !~ "alpha"\n| summarize n = count()', ['index=alpha']],
    ['spl', 'kql', '(index=alpha code=1) OR (index=beta code=2) | sort 0 +code | head 1 | table code', 'Source\n| where index =~ "alpha" and code == 1 or index =~ "beta" and code == 2\n| sort by code asc nulls last\n| take 1\n| project code', []],
    ['kql', 'spl', 'Events | take 0 | take 1', '```DATA SOURCE (kql): replace the placeholder with your data source.\n> Events```\nsearch index=YOUR_INDEX\n| head 0\n| head 1', ['Events']],
    ['kql', 'spl', 'Events | summarize n=count() | take 1', '```DATA SOURCE (kql): replace the placeholder with your data source.\n> Events```\nsearch index=YOUR_INDEX\n| stats count AS n\n| head 1', ['Events']],
    ['kql', 'spl', 'Events | summarize n=count() | where false | take 1', '```DATA SOURCE (kql): replace the placeholder with your data source.\n> Events```\nsearch index=YOUR_INDEX\n| stats count AS n\n| where false()\n| head 1', ['Events']],
  ]) {
    const result = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source, target, query })));
    if (source === 'spl') assertNotes(result, expected, carried, ['assumed-definition']);
    else assertExact(result, expected, carried);
    if (source === 'kql') assert.ok(!result.diagnostics.some(item => item.code === 'row-order'));
  }
  const notANumber = convert('kql', 'spl', 'Events | summarize n=count() | where isnan(n) | take 1');
  assertPartial(notANumber, '```PARTIAL TRANSLATION: 1 part is not translated (fn:isnan). Each is kept below in a NOT TRANSLATED comment at its place.```\n```DATA SOURCE (kql): replace the placeholder with your data source.\n> Events```\nsearch index=YOUR_INDEX\n| stats count AS n\n```NOT TRANSLATED (kql, not-mapped, fn:isnan): no translation rule for this step yet.\n> where isnan(n)```\n| head 1', ['Events', 'where isnan(n)']);
  for (const [source, target, query, expected, carried, noteCodes] of [
    ['kql', 'spl', 'Events | summarize n=count() | where true or isnan(n) | take 1', '```DATA SOURCE (kql): replace the placeholder with your data source.\n> Events```\nsearch index=YOUR_INDEX\n| stats count AS n\n```NO EFFECT (kql, where): by its usual definition this step changes nothing.\n> where true or isnan(n)```\n| head 1', ['Events', 'where true or isnan(n)'], []],
    ['spl', 'kql', 'index!=alpha | union [search index=beta earliest=-1h] | table code', 'Source_1\n| where isnotempty(index) and index !~ "alpha"\n// DATA SOURCE (spl, Source_2): replace the placeholder with your data source.\n// > index=beta\n| union (Source_2 | where TimeGenerated >= ago(1h))\n| project code', ['index=beta'], ['assumed-definition', 'assumed-definition']],
  ]) {
    const result = convert(source, target, query);
    if (noteCodes.length) assertNotes(result, expected, carried, noteCodes);
    else assertExact(result, expected, carried);
    const native = convert(source, source, query);
    assert.equal(native.status, 'success');
    assert.equal(native.output, query);
  }
  // R48: a source the pinned parser calls invalid is still translated, with
  // the invalid-source note and warning diagnostic, and is never exact.
  for (const [query, expected, carried, fragment] of [
    ['let n=1; let n=2; T | where x==n', '```let n=1```\n```DATA SOURCE (kql): replace the placeholder with your data source.\n> T```\nsearch index=YOUR_INDEX x=2', ['let n=1', 'T'], 'already declared'],
    ['Events | project a | extend b=c', '```DATA SOURCE (kql): replace the placeholder with your data source.\n> Events```\nsearch index=YOUR_INDEX\n| table a\n| eval b=c', ['Events'], 'not available'],
  ]) {
    const result = convert('kql', 'spl', query);
    assertNotes(result, expected, carried, ['invalid-source']);
    assert.ok(result.notes[0].message.includes(fragment));
    assert.ok(result.diagnostics.some(item => item.code === 'invalid-source'));
  }
  const missingSPLInput = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'spl', target: 'kql', query: 'search index=events | table a | eval b=c' })));
  assertExact(missingSPLInput, '// DATA SOURCE (spl): replace the placeholder with your data source.\n// > index=events\nSource\n| project a\n| extend b = c', ['index=events']);
  for (const [query, expected] of [
    ['index=alpha | fields - a | eval b=a | table code', '// DATA SOURCE (spl): replace the placeholder with your data source.\n// > index=alpha\nSource\n| project-away a\n| extend b = a\n| project code'],
    ['index=alpha | fields - a | eval b=a,c=b | table code', '// DATA SOURCE (spl): replace the placeholder with your data source.\n// > index=alpha\nSource\n| project-away a\n| extend b = a\n| extend c = b\n| project code'],
  ]) {
    const result = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'spl', target: 'kql', query })));
    assertExact(result, expected, ['index=alpha']);
  }
  for (const [source, target, query, expected, carried] of [
    ['kql', 'spl', 'union (Left | extend a=1),(Right | extend a="x")', '```DATA SOURCE (kql, index=YOUR_INDEX_1): replace the placeholder with your data source.\n> Left```\n```DATA SOURCE (kql, index=YOUR_INDEX_2): replace the placeholder with your data source.\n> Right```\n| union [search index=YOUR_INDEX_1 | eval a=1] [search index=YOUR_INDEX_2 | eval a="x"]', ['Left', 'Right']],
    ['spl', 'kql', '| union [search index=left | eval a=1] [search index=right | eval a=1.0]', '// DATA SOURCE (spl, Source_1): replace the placeholder with your data source.\n// > index=left\n// DATA SOURCE (spl, Source_2): replace the placeholder with your data source.\n// > index=right\nunion (Source_1 | extend a = 1), (Source_2 | extend a = 1.0)', ['index=left', 'index=right']],
  ]) {
    const result = convert(source, target, query);
    assertExact(result, expected, carried);
  }
  const distinctCallable = convert('kql', 'spl', 'Events | extend a=ABS(1)');
  assertPartial(distinctCallable, '```PARTIAL TRANSLATION: 1 part is not translated (fn:abs). Each is kept below in a NOT TRANSLATED comment at its place.```\n```DATA SOURCE (kql): replace the placeholder with your data source.\n> Events```\nsearch index=YOUR_INDEX\n```NOT TRANSLATED (kql, external, fn:abs): it needs a definition that is not in the query.\n> extend a=ABS(1)```', ['Events', 'extend a=ABS(1)']);
  const counted = convert('leql', 'eql', 'where(x = 1) calculate(count)');
  assertPartial(counted, '// PARTIAL TRANSLATION: 1 part is not translated (aggregate). Each is kept below in a NOT TRANSLATED comment at its place.\nany where x == 1\n// NOT TRANSLATED (leql, no-equivalent, aggregate): EQL has no equivalent for this step.\n// > calculate(count)', ['calculate(count)']);
  for (const [source, query, expected, carried] of [
    ['kql', 'YourTable | where EventID == 4625 | take 1', '// DATA SOURCE (kql): replace the placeholder with your data source.\n// > YourTable\nany where EventID == 4625\n| head 1', ['YourTable']],
    ['spl', 'search index=x ip="10.10.10.0/24"', '// DATA SOURCE (spl): replace the placeholder with your data source.\n// > index=x\nany where cidrMatch(ip, "10.10.10.0/24")', ['index=x']],
  ]) {
    const result = convert(source, 'eql', query);
    assertExact(result, expected, carried);
  }
  const incomplete = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'eql', target: 'kql', query: 'any where EventID ==' })));
  assert.equal(incomplete.status, 'incomplete');
  assert.equal(incomplete.reportable, false);
  assert.equal(incomplete.output, '');
  const distinct = convert('kql', 'eql', 'YourTable | where EventID == 4625 | summarize dcount(User)');
  assertPartial(distinct, '// PARTIAL TRANSLATION: 1 part is not translated (aggregate). Each is kept below in a NOT TRANSLATED comment at its place.\n// DATA SOURCE (kql): replace the placeholder with your data source.\n// > YourTable\nany where EventID == 4625\n// NOT TRANSLATED (kql, no-equivalent, aggregate): EQL has no equivalent for this step.\n// > summarize dcount(User)', ['YourTable', 'summarize dcount(User)']);
  assert.equal(JSON.parse(convertQuery('{')).reportable, false);
  assert.equal(JSON.parse(convertQuery(42)).status, 'error');
  for (const [target, beside] of [
    ['sigma', ''],
    ['eql', ''],
    ['fql', 'DATA SOURCE (kql): replace the placeholder with your data source.\n> DeviceEvents\nNOT TRANSLATED (kql, no-equivalent, union): FQL has no equivalent for this step.\n> union Foo'],
    ['leql', 'DATA SOURCE (kql): replace the placeholder with your data source.\n> DeviceEvents\nNOT TRANSLATED (kql, no-equivalent, union): LEQL has no equivalent for this step.\n> union Foo'],
  ]) {
    const response = JSON.parse(convertQuery(JSON.stringify({ id: ++id, source: 'kql', target, query: 'DeviceEvents\n| union Foo' })));
    assertPartial(response, '', ['DeviceEvents', 'union Foo']);
    assert.equal(response.beside ?? '', beside);
    assert.ok(response.diagnostics.some(item => item.code === 'partial-translation'));
  }
  console.log(JSON.stringify({ pairs: 36, punctuationTargets: 6, initializationMs: Math.round(initialized - started), maxCallMs: Math.round(maxCallMs) }));
  process.exit(0);
})().catch(error => { console.error(error); process.exit(1); });
