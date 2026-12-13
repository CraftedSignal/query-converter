import { test } from 'node:test';
import assert from 'node:assert/strict';
import { sendReport } from '../src/reporting.ts';
import type { Report } from '../src/types.ts';

const config = { endpoint: 'https://query-reports.craftedsignal.io/v1/reports', siteKey: 'sitekey_unused_in_request_test' };
const report = { query: 'private completed query' } as Report;
const csrfToken = 'A'.repeat(43);

test('consented reports obtain a query-free CSRF cookie before sending with credentials and a token', async t => {
  const requests: { url: string; init?: RequestInit }[] = [];
  t.mock.method(globalThis, 'fetch', async (url: string, init?: RequestInit) => {
    requests.push({ url: String(url), init });
    return requests.length === 1 ? Response.json({ csrfToken }) : new Response('', { status: 202 });
  });
  await sendReport(config, report, 'bot-token', new AbortController().signal);
  assert.equal(requests.length, 2);
  assert.equal(requests[0].url, 'https://query-reports.craftedsignal.io/v1/csrf');
  assert.equal(requests[0].init?.method, 'GET');
  assert.equal(requests[0].init?.body, undefined);
  assert.equal(requests[0].init?.credentials, 'include');
  assert.equal(requests[1].init?.credentials, 'include');
  assert.equal(new Headers(requests[1].init?.headers).get('X-CSRF-Token'), csrfToken);
  assert.equal(new Headers(requests[1].init?.headers).get('X-Bot-Token'), 'bot-token');
  assert.equal(requests[1].init?.body, JSON.stringify(report));
});

for (const response of [new Response('', { status: 403 }), Response.json({ csrfToken: 'invalid' })]) {
  test(`CSRF failure never submits query (${response.status}, ${response.headers.get('content-type')})`, async t => {
    let count = 0;
    t.mock.method(globalThis, 'fetch', async () => { count++; return response.clone(); });
    await assert.rejects(sendReport(config, report, 'bot-token', new AbortController().signal));
    assert.equal(count, 1);
  });
}

test('an edit during CSRF verification aborts before sending query content', async t => {
  const controller = new AbortController();
  let count = 0;
  t.mock.method(globalThis, 'fetch', async () => { count++; controller.abort(); return Response.json({ csrfToken }); });
  await assert.rejects(sendReport(config, report, 'bot-token', controller.signal), { name: 'AbortError' });
  assert.equal(count, 1);
});

test('current consent and preview are checked after the CSRF response and before query submission', async t => {
  let eligible = true;
  let count = 0;
  t.mock.method(globalThis, 'fetch', async () => { count++; eligible = false; return Response.json({ csrfToken }); });
  await assert.rejects(sendReport(config, report, 'bot-token', new AbortController().signal, () => eligible), { name: 'AbortError' });
  assert.equal(count, 1);
});
