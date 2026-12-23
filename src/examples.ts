import type { Language } from './types.ts';

export const SOURCE_EXAMPLES: Record<Language, string> = {
  kql: 'YourTable\n| where EventID == 4625 and LogonType == 3',
  spl: 'search index=YOUR_INDEX\n| where EventID = 4625 AND LogonType = 3',
  eql: 'any where EventID == 4625 and LogonType == 3',
  sigma: 'title: Failed network logon\nlogsource:\n  product: windows\n  service: security\ndetection:\n  selection:\n    EventID: 4625\n    LogonType: 3\n  condition: selection',
  fql: 'EventID:4625+LogonType:3',
  leql: 'where(EventID = 4625 AND LogonType = 3)',
};
