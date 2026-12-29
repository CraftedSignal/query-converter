import assert from 'node:assert/strict';
import { test } from 'node:test';
import { initialState, edit, receive, canCopy, canReport, openReport, makeReport, shownDiagnostics, DIAGNOSTIC_LIMIT } from '../src/state.ts';
import { sourceByteLimit } from '../src/limits.ts';
import type { Result } from '../src/types.ts';

const query = 'YourTable | where EventID == 4625';
const failure = (id: number, patch: Partial<Result> = {}): Result => ({
  id, status: 'error', output: '', fidelity: 'partial', reportable: true,
  diagnostics: [{ severity: 'error', code: 'unsupported-translation', message: 'The query cannot be fully translated.' }],
  versions: { kql: 'test-pin' }, ...patch,
});

test('empty source is never reportable', () => {
  const state = receive(initialState(), failure(0));
  assert.equal(canReport(state), false);
});

test('every edit invalidates output and a reviewed report snapshot', () => {
  let state = edit(initialState(), { query });
  state = openReport(receive(state, failure(state.revision)), 'request-one');
  assert.ok(state.preview);
  state = edit(state, { query: query + ' and' });
  assert.equal(state.result, null);
  assert.equal(state.preview, null);
  assert.equal(canCopy(state), false);
  assert.equal(canReport(state), false);
});

test('language changes invalidate reports even when the source text is unchanged', () => {
  let state = edit(initialState(), { query });
  state = openReport(receive(state, failure(state.revision)), 'request-one');
  state = edit(state, { target: 'eql' });
  assert.equal(state.preview, null);
  assert.equal(state.result, null);
});

test('a late response cannot overwrite the latest source revision', () => {
  let state = edit(initialState(), { query });
  const old = state.revision;
  state = edit(state, { query: query + ' and LogonType == 3' });
  assert.equal(receive(state, failure(old)), state);
});

test('unsupported error results can be reported but never copied', () => {
  let state = edit(initialState(), { query });
  state = receive(state, failure(state.revision, {
    status: 'error', fidelity: 'partial', reportable: true,
    diagnostics: [{ severity: 'error', code: 'unsupported-translation', message: 'No target output was generated.' }],
  }));
  assert.equal(canCopy(state), false);
  assert.equal(canReport(state), true);
  assert.equal(makeReport(openReport(state, 'request-one'), true).status, 'unsupported');
});

test('only current complete success or warning output can be copied', () => {
  let state = edit(initialState(), { query });
  state = receive(state, failure(state.revision, { status: 'warning', fidelity: 'notes', output: 'where EventID=4625', reportable: false }));
  assert.equal(canCopy(state), true);
  assert.equal(canReport(state), false);
  state = receive(state, failure(state.revision, { status: 'partial', output: 'where EventID=4625', reportable: false }));
  assert.equal(canCopy(state), false);
});

test('a legacy partial fidelity is never copyable even with a success status', () => {
  const state = edit(initialState(), { query });
  const result = failure(state.revision, { status: 'success', fidelity: 'partial', output: 'where EventID=4625', reportable: false });
  assert.equal(canCopy(receive(state, result)), false);
});

test('errors without the unsupported-translation diagnostic are never reportable', () => {
  const state = edit(initialState(), { query });
  const result = failure(state.revision, {
    status: 'error', reportable: true,
    diagnostics: [{ severity: 'error', code: 'runtime.failure', message: 'Processing failed.' }],
  });
  assert.equal(canReport(receive(state, result)), false);
});

for (const status of ['empty', 'incomplete', 'success', 'warning'] as const) {
  test(`${status} cannot be reported even if an engine sets reportable`, () => {
    const state = edit(initialState(), { query });
    assert.equal(canReport(receive(state, failure(state.revision, { status }))), false);
  });
}

test('known unfinished source is ineligible even with a reportable engine result', () => {
  for (const draft of ['YourTable | where', 'YourTable | where x ==', 'YourTable | where x == "abc', 'YourTable | where (x == 1', 'YourTable | where x == 1 and']) {
    const state = edit(initialState(), { query: draft });
    assert.equal(canReport(receive(state, failure(state.revision))), false, draft);
  }
});

test('finished verbatim literals and SPL keyword fields retain parser-authoritative report eligibility', () => {
  for (const [source, query] of [
    ['kql', String.raw`T | extend s=@"C:\" @"folder" | project s`],
    ['spl', 'search index=a | eval where=1 | table where'],
  ] as const) {
    const state = edit(initialState(), { source, query });
    assert.equal(canReport(receive(state, failure(state.revision))), true, query);
  }
});

test('limits count UTF-8 bytes rather than JavaScript code units', () => {
  const state = edit(initialState(), { query: 'é'.repeat(sourceByteLimit('kql') / 2 + 1) });
  assert.equal(canReport(receive(state, failure(state.revision))), false);
});

test('report creation requires a current explicit preview and affirmative consent', () => {
  let state = edit(initialState(), { query });
  state = receive(state, failure(state.revision));
  assert.throws(() => makeReport(state, true));
  state = openReport(state, 'request-one');
  assert.throws(() => makeReport(state, false));
  const report = makeReport(state, true);
  assert.equal(report.query, query);
  assert.equal(report.requestId, 'request-one');
  assert.equal(report.consent, true);
  assert.equal(report.completed, true);
  assert.equal(report.schemaVersion, 1);
  assert.throws(() => makeReport(edit(state, { query: query + ' ' }), true));
});

test('resource failures are never sent for parser improvement', () => {
  const state = edit(initialState(), { query });
  assert.equal(canReport(receive(state, failure(state.revision, {
    status: 'error', diagnostics: [{ severity: 'error', code: 'resource.deadline', message: 'Too much work.' }],
  }))), false);
});

test('report limits follow the selected parser rather than the old 16 KB cap', () => {
  for (const source of ['kql', 'eql', 'sigma'] as const) {
    const limit = sourceByteLimit(source);
    let state = edit(initialState(), { source, query: 'x'.repeat(limit) });
    assert.equal(canReport(receive(state, failure(state.revision))), true, source);
    state = edit(state, { query: state.query + 'x' });
    assert.equal(canReport(receive(state, failure(state.revision))), false, source);
  }
});

test('report messages are cut to the shared byte limit on a character boundary and marked', () => {
  const encoder = new TextEncoder();
  const long = '😀'.repeat(300); // 1200 UTF-8 bytes, 300 UTF-16 surrogate pairs
  let state = edit(initialState(), { query });
  state = receive(state, failure(state.revision, { diagnostics: [
    { severity: 'warning', code: 'assumed-definition', message: long },
    { severity: 'error', code: 'unsupported-translation', message: 'No target output was generated.' },
  ] }));
  const report = makeReport(openReport(state, 'request-one'), true);
  const message = report.diagnostics[0].message;
  assert.ok(encoder.encode(message).length <= 1024);
  assert.ok(message.endsWith('…'));
  assert.ok(!/[\uD800-\uDBFF](?![\uDC00-\uDFFF])|(?<![\uD800-\uDBFF])[\uDC00-\uDFFF]/.test(message));
  const exact = 'a'.repeat(1024);
  state = receive(state, failure(state.revision, { diagnostics: [
    { severity: 'warning', code: 'assumed-definition', message: exact },
    { severity: 'error', code: 'unsupported-translation', message: 'No target output was generated.' },
  ] }));
  assert.equal(makeReport(openReport(state, 'request-one'), true).diagnostics[0].message, exact);
});

test('an unsupported report keeps its primary error among more than 15 diagnostics', () => {
  const diagnostics = [
    { severity: 'warning' as const, code: 'partial-translation', message: 'Legacy partial diagnostic.' },
    ...Array.from({ length: 15 }, (_, i) => ({ severity: 'warning' as const, code: 'result-shape', message: `note ${i}` })),
    { severity: 'error' as const, code: 'unsupported-translation', message: 'The query cannot be fully translated.' },
    { severity: 'warning' as const, code: 'data-source-mapping', message: 'Replace the placeholder.' },
  ];
  const shown = shownDiagnostics(diagnostics);
  assert.equal(shown.length, DIAGNOSTIC_LIMIT);
  assert.ok(shown.some(d => d.code === 'unsupported-translation'));
  let state = edit(initialState(), { query });
  state = receive(state, failure(state.revision, { status: 'error', diagnostics }));
  const report = makeReport(openReport(state, 'request-one'), true);
  assert.equal(report.diagnostics.length, DIAGNOSTIC_LIMIT);
  assert.ok(report.diagnostics.some(d => d.code === 'unsupported-translation'));
});
