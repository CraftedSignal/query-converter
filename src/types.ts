export const LANGUAGES = ['kql', 'spl', 'eql', 'sigma', 'fql', 'leql'] as const;
export type Language = typeof LANGUAGES[number];
export type Status = 'empty' | 'success' | 'warning' | 'incomplete' | 'unsupported' | 'error';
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
export interface Result {
  id: number;
  status: Status;
  output: string;
  diagnostics: Diagnostic[];
  reportable: boolean;
  versions: Record<string, string>;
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
