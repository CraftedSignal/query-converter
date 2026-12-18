import { limits } from './limits.ts';
import type { Request, Result } from './types.ts';

export interface Port {
  onmessage: ((event: { data: unknown }) => void) | null;
  onerror: (() => void) | null;
  postMessage(data: unknown): void;
  terminate(): void;
}
export interface Timers { set(callback: () => void, delay: number): number; clear(id: number): void; }
const realTimers: Timers = {
  set: (callback, delay) => globalThis.setTimeout(callback, delay),
  clear: id => globalThis.clearTimeout(id),
};

export class ConverterClient {
  private port: Port | null = null;
  private ready = false;
  private pending: Request | null = null;
  private active: Request | null = null;
  private timeout: number | null = null;
  private readonly emit: (result: Result) => void;
  private readonly create: () => Port;
  private readonly assetBase: string;
  private readonly timers: Timers;

  constructor(emit: (result: Result) => void, create: () => Port, assetBase: string, timers = realTimers) {
    this.emit = emit; this.create = create; this.assetBase = assetBase; this.timers = timers;
  }

  run(request: Request): void {
    this.pending = request;
    if (!this.port) this.start();
    this.pump();
  }

  cancel(): void { this.pending = null; }

  private start(): void {
    const port = this.create();
    this.port = port;
    this.ready = false;
    this.timeout = this.timers.set(() => this.fail('worker.load', 'The converter could not load. Check your connection and edit to retry.'), limits.initializationTimeoutMs);
    port.onerror = () => { if (this.port === port) this.fail('worker.error', 'The converter stopped. Edit your query to restart it.'); };
    port.onmessage = event => {
      if (this.port !== port || !event.data || typeof event.data !== 'object') return;
      const message = event.data as { type?: string; result?: Result };
      if (message.type === 'ready') {
        this.clearTimeout(); this.ready = true; this.pump();
      } else if (message.type === 'result' && this.active && message.result?.id === this.active.id) {
        this.clearTimeout(); this.active = null;
        this.emit(message.result); this.pump();
      } else if (message.type === 'error') {
        this.fail('worker.load', 'The converter could not load. Check your connection and edit to retry.');
      }
    };
    port.postMessage({ type: 'init', assetBase: this.assetBase });
  }

  private pump(): void {
    if (!this.port || !this.ready || this.active || !this.pending) return;
    this.active = this.pending; this.pending = null;
    this.timeout = this.timers.set(() => this.fail('resource.deadline', 'This query took too long. Simplify it and try again.'), limits.conversionTimeoutMs);
    this.port.postMessage({ type: 'convert', request: this.active });
  }

  private clearTimeout(): void {
    if (this.timeout !== null) this.timers.clear(this.timeout);
    this.timeout = null;
  }

  private fail(code: string, message: string): void {
    const restart = code === 'resource.deadline' && this.active ? this.pending : null;
    const request = restart ? this.active : this.pending ?? this.active;
    this.clearTimeout(); this.port?.terminate(); this.port = null;
    this.active = null; this.pending = null; this.ready = false;
    if (request) this.emit({ id: request.id, status: 'error', output: '', reportable: false, versions: {}, diagnostics: [{ severity: 'error', code, message }] });
    if (restart) this.run(restart);
  }
}
