import limits from '../engine/limits.json' with { type: 'json' };
import type { Language } from './types.ts';

// Shared with native Go and WASM; selected parser budgets remain authoritative.
export { limits };
export const sourceByteLimit = (language: Language): number => limits.sourceBytes[language];
export const diagnosticMessageBytes = limits.diagnosticMessageBytes;
export const formatByteLimit = (bytes: number): string => bytes >= 1024 * 1024 ? `${bytes / (1024 * 1024)} MB` : `${bytes / 1024} KB`;
