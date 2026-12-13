import assert from 'node:assert/strict';
import { test } from 'node:test';
import { initialState, edit, receive, canCopy, canReport, openReport, makeReport, MAX_QUERY_BYTES } from '../src/state.ts';
import type { Result } from '../src/types.ts';

const query = 'YourTable | where EventID == 4625';
const failure = (id: number, patch: Partial<Result> = {}): Result => ({
  id, status: 'unsupported', output: '', reportable: true,
  diagnostics: [{ severity: 'warning', code: 'unsupported.operator', message: 'This operator is not supported.' }],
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

test('only current successful or warned output can be copied', () => {
  let state = edit(initialState(), { query });
  state = receive(state, failure(state.revision, { status: 'warning', output: 'where EventID=4625', reportable: false }));
  assert.equal(canCopy(state), true);
  assert.equal(canReport(state), false);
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

test('limits count UTF-8 bytes rather than JavaScript code units', () => {
  const state = edit(initialState(), { query: 'é'.repeat(MAX_QUERY_BYTES / 2 + 1) });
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
