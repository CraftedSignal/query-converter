import type { ByteRange } from './offsets.ts';

export const LANGUAGES = ['kql', 'spl', 'eql', 'sigma', 'fql', 'leql'] as const;
export type Language = typeof LANGUAGES[number];
export type Status = 'empty' | 'success' | 'warning' | 'partial' | 'incomplete' | 'error';
export const FIDELITIES = ['exact', 'notes', 'partial', 'unread'] as const;
export type Fidelity = typeof FIDELITIES[number];
export interface Diagnostic {
  severity: 'info' | 'warning' | 'error';
  code: string;
  message: string;
  line?: number;
  column?: number;
}
export interface Request {
  id: number;
  source: Language;
  target: Language;
  query: string;
}
/** An assumption made where the source text cannot settle the meaning. */
export interface Note extends ByteRange {
  code: string;
  message: string;
}
/** A part of the source that is kept as text. `place` is where it stands in the output. */
export interface CarriedPart extends ByteRange {
  language: string;
  text: string;
  reason: string;
  what?: string;
  lossy?: boolean;
  why?: string;
  place?: ByteRange;
}
export interface Result {
  id: number;
  status: Status;
  output: string;
  diagnostics: Diagnostic[];
  reportable: boolean;
  versions: Record<string, string>;
  fidelity?: Fidelity;
  tier?: 1 | 2;
  notes?: Note[];
  carried?: CarriedPart[];
  /** The carried parts as one text, for a target whose own text cannot hold them. */
  beside?: string;
}
export interface Report {
  schemaVersion: 1;
  source: Language;
  target: Language;
  query: string;
  status: 'error' | 'unsupported';
  diagnostics: Diagnostic[];
  versions: Record<string, string>;
  consent: true;
  completed: true;
  requestId: string;
}

export const LABELS: Record<Language, string> = {
  kql: 'Kusto KQL', spl: 'Splunk SPL', eql: 'Elastic EQL',
  sigma: 'Sigma', fql: 'Falcon FQL', leql: 'InsightIDR LEQL',
};

export function isLanguage(value: string): value is Language {
  return LANGUAGES.some(language => language === value);
}
