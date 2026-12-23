import assert from 'node:assert/strict';
import { test } from 'node:test';
import { ConverterClient } from '../src/worker-client.ts';
import { limits } from '../src/limits.ts';
import type { Port, Timers } from '../src/worker-client.ts';
import type { Request, Result } from '../src/types.ts';

class Clock implements Timers {
  jobs = new Map<number, () => void>(); delays: number[] = []; next = 0;
  set(callback: () => void, delay: number) { this.delays.push(delay); const id = ++this.next; this.jobs.set(id, callback); return id; }
  clear(id: number) { this.jobs.delete(id); }
  expire() { const jobs = [...this.jobs.values()]; this.jobs.clear(); jobs.forEach(callback => callback()); }
}
class FakePort implements Port {
  onmessage: ((event: { data: unknown }) => void) | null = null;
  onerror: (() => void) | null = null;
  sent: unknown[] = []; terminated = false;
  postMessage(data: unknown) { this.sent.push(data); }
  terminate() { this.terminated = true; }
  ready() { this.onmessage?.({ data: { type: 'ready' } }); }
  result(id: number) { this.onmessage?.({ data: { type: 'result', result: {
    id, status: 'success', output: 'where x=1', diagnostics: [], reportable: false, versions: {},
  } } }); }
}
const request = (id: number): Request => ({ id, source: 'kql', target: 'spl', query: `T | where x == ${id}` });

test('worker is created lazily and only the latest request is sent after initialization', () => {
  const port = new FakePort(), clock = new Clock(); let starts = 0;
  const client = new ConverterClient(() => {}, () => { starts++; return port; }, '/', clock);
  assert.equal(starts, 0);
  client.run(request(1)); client.run(request(2));
  assert.equal(starts, 1);
  assert.deepEqual(port.sent, [{ type: 'init', assetBase: '/' }]);
  port.ready();
  assert.deepEqual(port.sent[1], { type: 'convert', request: request(2) });
});

test('a busy worker queues only the newest request', () => {
  const port = new FakePort(), received: Result[] = [];
  const client = new ConverterClient(result => received.push(result), () => port, '/', new Clock());
  client.run(request(1)); port.ready(); client.run(request(2)); client.run(request(3));
  port.result(1);
  assert.equal(received[0].id, 1);
  assert.deepEqual(port.sent.at(-1), { type: 'convert', request: request(3) });
});

test('clearing input cancels queued conversions without continually rebuilding WASM', () => {
  const port = new FakePort();
  const client = new ConverterClient(() => {}, () => port, '/', new Clock());
  client.run(request(1)); client.cancel(); port.ready();
  assert.equal(port.sent.length, 1);
  assert.equal(port.terminated, false);
});

test('deadline terminates runaway parsing and emits a nonreportable failure', () => {
  const port = new FakePort(), clock = new Clock(), received: Result[] = [];
  const client = new ConverterClient(result => received.push(result), () => port, '/', clock);
  client.run(request(1)); port.ready(); clock.expire();
  assert.equal(port.terminated, true);
  assert.equal(received[0].status, 'error');
  assert.equal(received[0].reportable, false);
  assert.equal(received[0].diagnostics[0].code, 'resource.deadline');
});

test('callbacks from a terminated worker cannot affect a replacement', () => {
  const ports: FakePort[] = [], clock = new Clock(), received: Result[] = [];
  const client = new ConverterClient(result => received.push(result), () => {
    const port = new FakePort(); ports.push(port); return port;
  }, '/', clock);
  client.run(request(1)); clock.expire(); client.run(request(2));
  ports[0].ready(); ports[0].result(1); ports[1].ready(); ports[1].result(2);
  assert.deepEqual(received.map(result => result.id), [1, 2]);
});

test('a timed-out obsolete query cannot discard or mislabel the latest queued query', () => {
  const ports: FakePort[] = [], clock = new Clock(), received: Result[] = [];
  const client = new ConverterClient(result => received.push(result), () => {
    const port = new FakePort(); ports.push(port); return port;
  }, '/', clock);
  client.run(request(1)); ports[0].ready(); client.run(request(2));
  clock.expire();
  assert.deepEqual(received.map(result => result.id), [1]);
  assert.equal(ports.length, 2);
  ports[1].ready();
  assert.deepEqual(ports[1].sent.at(-1), { type: 'convert', request: request(2) });
  ports[1].result(2);
  assert.deepEqual(received.map(result => result.id), [1, 2]);
});

test('initialization and conversion budgets match the shared parser resource contract', () => {
  const port = new FakePort(), clock = new Clock();
  const client = new ConverterClient(() => {}, () => port, '/', clock);
  client.run(request(1)); port.ready();
  assert.deepEqual(clock.delays, [limits.initializationTimeoutMs, limits.conversionTimeoutMs]);
});
