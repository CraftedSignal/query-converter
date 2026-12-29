import { diagnosticMessageBytes, sourceByteLimit } from './limits.ts';
import type { Diagnostic, Language, Report, Result } from './types.ts';

export const byteLength = (text: string): number => new TextEncoder().encode(text).length;

export const DIAGNOSTIC_LIMIT = 16;
const UNSUPPORTED_TRANSLATION = 'unsupported-translation';
const CUT_MARK = '…';

// The collector accepts at most diagnosticMessageBytes per message. Cut on a
// character boundary and mark the cut so the report stays valid UTF-8.
export function cutMessage(message: string, limit: number): string {
  if (byteLength(message) <= limit) return message;
  const room = limit - byteLength(CUT_MARK);
  if (room <= 0) return CUT_MARK.slice(0, limit);
  let cut = '';
  let bytes = 0;
  for (const character of message) {
    const size = byteLength(character);
    if (bytes + size > room) break;
    cut += character;
    bytes += size;
  }
  return cut + CUT_MARK;
}

// The list and the report both show at most DIAGNOSTIC_LIMIT rows; the primary
// unsupported-translation error stays visible even when notes fill the cap.
export function shownDiagnostics(diagnostics: Diagnostic[]): Diagnostic[] {
  if (diagnostics.length <= DIAGNOSTIC_LIMIT) return diagnostics;
  const primary = diagnostics.find(d => d.code === UNSUPPORTED_TRANSLATION);
  if (!primary || diagnostics.slice(0, DIAGNOSTIC_LIMIT).includes(primary)) return diagnostics.slice(0, DIAGNOSTIC_LIMIT);
  return [...diagnostics.slice(0, DIAGNOSTIC_LIMIT - 1), primary];
}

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
    ['success', 'warning'].includes(state.result.status) && state.result.fidelity !== 'partial' && !!state.result.output;
}

// Supplemental draft guard. Authoritative parser completeness is checked again by
// the engine and receiver; this never establishes language validity on its own.
export function unfinished(text: string, language: Language = 'kql'): boolean {
  const fieldList = language === 'spl' && completedSPLFieldList(text);
  if ((!fieldList && /\b(?:and|or|not|where|by|in|like)\s*$/i.test(text)) || /[|=<>:+,]\s*$/.test(text)) return true;
  const pairs: Record<string, string> = { '(': ')', '[': ']', '{': '}' };
  const stack: string[] = [];
  let quote = '';
  let verbatim = false;
  let comment = '';
  for (let i = 0; i < text.length; i++) {
    const c = text[i], next = text[i + 1];
    if (comment === 'line') { if (c === '\n') comment = ''; continue; }
    if (comment === 'block') { if (c === '*' && next === '/') { comment = ''; i++; } continue; }
    if (quote) {
      if (c === '\\' && quote !== '`' && !verbatim) { i++; continue; }
      if (c === quote) {
        if (next === quote) { i++; continue; }
        quote = '';
      }
      continue;
    }
    if (c === '/' && next === '/') { comment = 'line'; i++; continue; }
    if (c === '/' && next === '*') { comment = 'block'; i++; continue; }
    if (c === '"' || c === "'" || c === '`') { quote = c; verbatim = language === 'kql' && text[i - 1] === '@'; continue; }
    if (pairs[c]) stack.push(pairs[c]);
    else if ([')', ']', '}'].includes(c) && stack.pop() !== c) return true;
  }
  return !!quote || comment === 'block' || stack.length > 0;
}

function completedSPLFieldList(text: string): boolean {
  const [command, ...words] = text.slice(text.lastIndexOf('|') + 1).trim().split(/\s+/);
  if (!['table', 'fields', 'sort'].includes(command ?? '')) return false;
  if (command === 'fields' && ['+', '-'].includes(words[0] ?? '')) words.shift();
  if (command === 'sort' && /^(?:\d+|limit=\d+)$/.test(words[0] ?? '')) words.shift();
  return words.length > 0 && words.every(word => word.split(',').every(field => /^[+-]?[A-Za-z_][A-Za-z0-9_.]*$/.test(field)));
}

export function canReport(state: State): boolean {
  const result = state.result;
  return !!result && result.id === state.revision && result.reportable &&
    result.status === 'error' && result.diagnostics.some(diagnostic => diagnostic.code === UNSUPPORTED_TRANSLATION) &&
    state.query.trim().length > 0 && byteLength(state.query) <= sourceByteLimit(state.source) &&
    !unfinished(state.query, state.source) && !result.diagnostics.some(d => /^(?:resource|runtime|worker|input\.limit)\b/.test(d.code));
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
    status: result.diagnostics.some(diagnostic => diagnostic.code === UNSUPPORTED_TRANSLATION) ? 'unsupported' : 'error',
    diagnostics: shownDiagnostics(result.diagnostics).map(d => ({ ...d, message: cutMessage(d.message, diagnosticMessageBytes) })),
    versions: { ...result.versions }, consent: true, completed: true,
    requestId: state.preview.requestId,
  };
}
