import type { Language, Report, Result } from './types.ts';

export const MAX_QUERY_BYTES = 16 * 1024;
export const byteLength = (text: string): number => new TextEncoder().encode(text).length;

interface Preview { revision: number; requestId: string; }
export interface State {
  revision: number;
  source: Language;
  target: Language;
  query: string;
  result: Result | null;
  preview: Preview | null;
}

export function initialState(): State {
  return { revision: 0, source: 'kql', target: 'spl', query: '', result: null, preview: null };
}

export function edit(state: State, patch: Partial<Pick<State, 'query' | 'source' | 'target'>>): State {
  return { ...state, ...patch, revision: state.revision + 1, result: null, preview: null };
}

export function receive(state: State, result: Result): State {
  return result.id === state.revision ? { ...state, result, preview: null } : state;
}

export function canCopy(state: State): boolean {
  return !!state.result && state.result.id === state.revision &&
    ['success', 'warning'].includes(state.result.status) && !!state.result.output;
}

// Supplemental draft guard. Authoritative parser completeness is checked again by
// the engine and receiver; this never establishes language validity on its own.
export function unfinished(text: string): boolean {
  if (/\b(?:and|or|not|where|by|in|like)\s*$/i.test(text) || /[|=<>:+,]\s*$/.test(text)) return true;
  const pairs: Record<string, string> = { '(': ')', '[': ']', '{': '}' };
  const stack: string[] = [];
  let quote = '';
  let comment = '';
  for (let i = 0; i < text.length; i++) {
    const c = text[i], next = text[i + 1];
    if (comment === 'line') { if (c === '\n') comment = ''; continue; }
    if (comment === 'block') { if (c === '*' && next === '/') { comment = ''; i++; } continue; }
    if (quote) {
      if (c === '\\') { i++; continue; }
      if (c === quote) {
        if (next === quote) { i++; continue; }
        quote = '';
      }
      continue;
    }
    if (c === '/' && next === '/') { comment = 'line'; i++; continue; }
    if (c === '/' && next === '*') { comment = 'block'; i++; continue; }
    if (c === '"' || c === "'" || c === '`') { quote = c; continue; }
    if (pairs[c]) stack.push(pairs[c]);
    else if ([')', ']', '}'].includes(c) && stack.pop() !== c) return true;
  }
  return !!quote || comment === 'block' || stack.length > 0;
}

export function canReport(state: State): boolean {
  const result = state.result;
  return !!result && result.id === state.revision && result.reportable &&
    ['error', 'unsupported'].includes(result.status) &&
    state.query.trim().length > 0 && byteLength(state.query) <= MAX_QUERY_BYTES &&
    !unfinished(state.query) && !result.diagnostics.some(d => /^(?:resource|runtime|worker|input\.limit)\b/.test(d.code));
}

export function openReport(state: State, requestId: string): State {
  if (!canReport(state) || !requestId) throw new Error('This result cannot be reported.');
  return { ...state, preview: { revision: state.revision, requestId } };
}

export function makeReport(state: State, consent: boolean): Report {
  if (!consent || !canReport(state) || !state.preview || state.preview.revision !== state.revision) {
    throw new Error('Review the current query and confirm sharing before reporting.');
  }
  const result = state.result!;
  return {
    schemaVersion: 1, source: state.source, target: state.target, query: state.query,
    status: result.status as Report['status'],
    diagnostics: result.diagnostics.slice(0, 16).map(d => ({ ...d })),
    versions: { ...result.versions }, consent: true, completed: true,
    requestId: state.preview.requestId,
  };
}
