import './style.css';
import { LANGUAGES, LABELS, isLanguage } from './types.ts';
import { byteLength, initialState, edit, receive, canCopy, canReport, openReport, makeReport, MAX_QUERY_BYTES } from './state.ts';
import { ConverterClient } from './worker-client.ts';
import { reportingConfig, botToken, sendReport } from './reporting.ts';
import { abortable } from './abort.ts';
import type { Port } from './worker-client.ts';

const element = <T extends HTMLElement>(id: string): T => document.getElementById(id) as T;
const from = element<HTMLSelectElement>('source-language');
const to = element<HTMLSelectElement>('target-language');
const copy = element<HTMLButtonElement>('copy');
const report = element<HTMLButtonElement>('report');
const panel = element<HTMLElement>('report-panel');
const consent = element<HTMLInputElement>('consent');
const send = element<HTMLButtonElement>('send-report');
const reportMessage = element<HTMLElement>('report-message');
const diagnostics = element<HTMLElement>('diagnostics');
const status = element<HTMLElement>('status');
const outputHelp = element<HTMLElement>('output-help');
const config = reportingConfig();
let state = initialState();
let debounce: number | undefined;
let sending = false;
let controller: AbortController | null = null;

const { createQueryEditor } = await import('./editor.ts');
const query = createQueryEditor({
  parent: element('query'), language: state.source, label: 'Source query',
  description: 'Paste a query or start typing. Maximum 16 KB. Tab moves focus out of the editor. Press Control F or Command F to search.',
  placeholder: 'YourTable\n| where EventID == 4625 and LogonType == 3', onChange: changed,
});
const output = createQueryEditor({
  parent: element('output'), language: state.target, label: 'Translated query',
  description: 'Read-only translation. Check field names and data sources before use. Press Control F or Command F to search.',
  placeholder: 'Your translation will appear here.', readOnly: true,
});

const examples = {
  kql: 'YourTable\n| where EventID == 4625 and LogonType == 3',
  spl: '| where EventID = 4625 AND LogonType = 3',
  eql: 'any where EventID == 4625 and LogonType == 3',
  sigma: 'title: Example logon filter\nlogsource:\n  category: authentication\ndetection:\n  selection:\n    EventID: 4625\n    LogonType: 3\n  condition: selection',
  fql: 'EventID:4625+LogonType:3',
  leql: 'where(EventID = 4625 AND LogonType = 3)',
};

for (const language of LANGUAGES) {
  from.add(new Option(LABELS[language], language));
  to.add(new Option(LABELS[language], language));
}
from.value = state.source; to.value = state.target;

const converter = new ConverterClient(result => {
  const updated = receive(state, result);
  if (updated === state) return;
  state = updated; render();
}, () => new Worker(new URL('./worker.ts', import.meta.url), { type: 'module' }) as unknown as Port,
new URL(import.meta.env.BASE_URL, document.baseURI).href);

function closeReport(): void {
  controller?.abort(); controller = null; sending = false;
  state = { ...state, preview: null };
  consent.checked = false; consent.disabled = false; panel.hidden = true;
  reportMessage.textContent = ''; send.disabled = true; send.textContent = 'Send report';
}

function changed(): void {
  closeReport();
  if (!isLanguage(from.value) || !isLanguage(to.value)) return;
  query.setLanguage(from.value); output.setLanguage(to.value);
  state = edit(state, { query: query.getValue(), source: from.value, target: to.value });
  window.clearTimeout(debounce); converter.cancel(); render();
  if (!state.query.trim()) return;
  if (state.query.length > MAX_QUERY_BYTES || byteLength(state.query) > MAX_QUERY_BYTES) {
    state = receive(state, { id: state.revision, status: 'error', output: '', reportable: false, versions: {}, diagnostics: [{ severity: 'error', code: 'input.limit', message: 'This query exceeds 16 KB. Shorten it to continue.' }] });
    render(); return;
  }
  const snapshot = { id: state.revision, source: state.source, target: state.target, query: state.query };
  debounce = window.setTimeout(() => converter.run(snapshot), 250);
}

function render(): void {
  const result = state.result;
  const editing = !!state.query.trim() && !result;
  output.setValue(canCopy(state) ? result!.output : '');
  output.setBusy(editing);
  copy.disabled = !canCopy(state);
  copy.querySelector('span')!.textContent = 'Copy';
  const bytes = state.query.length > MAX_QUERY_BYTES ? MAX_QUERY_BYTES + 1 : byteLength(state.query);
  element('query-size').textContent = bytes > MAX_QUERY_BYTES ? 'Over 16 KB' : `${bytes ? (bytes / 1024).toFixed(1) : '0'} / 16 KB`;
  element('query-size').classList.toggle('over-limit', bytes > MAX_QUERY_BYTES);
  status.dataset.status = editing ? 'working' : result?.status || 'empty';
  const labels = { empty: 'Ready', success: 'Translated', warning: 'Review warnings', incomplete: 'Incomplete', unsupported: 'Unsupported', error: 'Needs attention' };
  status.textContent = editing ? 'Translating…' : labels[result?.status || 'empty'];
  outputHelp.textContent = editing ? 'Updating your translation' : canCopy(state) ? 'Check field names and data sources before use' : result?.status === 'incomplete' ? 'Finish your query to continue' : result ? 'Review the message below' : 'Waiting for a query';
  diagnostics.replaceChildren();
  if (result?.diagnostics.length) {
    for (const diagnostic of result.diagnostics.slice(0, 16)) {
      const row = document.createElement('p'); row.className = `diagnostic ${diagnostic.severity}`;
      const label = document.createElement('strong');
      label.textContent = diagnostic.severity === 'warning' ? 'Warning' : diagnostic.severity === 'error' ? 'Error' : 'Note';
      const detail = document.createElement('span'); detail.textContent = diagnostic.message;
      if (diagnostic.line && diagnostic.line > 0) detail.textContent += ` (line ${diagnostic.line}${diagnostic.column ? `, column ${diagnostic.column}` : ''})`;
      row.append(label, detail); diagnostics.append(row);
    }
  } else {
    const note = document.createElement('p'); note.className = 'quiet-note';
    note.textContent = editing ? 'Translation happens locally. Nothing is being uploaded.' : result?.status === 'success' ? 'Translated within the supported filter subset.' : 'Start with a filter. Unsupported features are called out before you copy.';
    diagnostics.append(note);
  }
  report.hidden = !canReport(state);
  element('report-controls').hidden = !canReport(state);
  element('report-unavailable').hidden = !!config;
  report.disabled = !config;
  report.title = config ? 'Review and explicitly share this completed query' : 'Reporting has not been configured for this build';
}

from.addEventListener('change', changed);
to.addEventListener('change', changed);
element('example').addEventListener('click', () => { query.setValue(examples[state.source]); query.focus(); });
copy.addEventListener('click', async () => {
  if (!canCopy(state)) return;
  const revision = state.revision;
  try {
    await navigator.clipboard.writeText(state.result!.output);
    if (revision === state.revision) copy.querySelector('span')!.textContent = 'Copied';
  } catch { output.selectAll(); outputHelp.textContent = 'Press Ctrl+C or ⌘C to copy the selected translation'; }
});

report.addEventListener('click', () => {
  if (!config || !canReport(state)) return;
  closeReport();
  state = openReport(state, crypto.randomUUID());
  element('report-preview').textContent = state.query;
  consent.checked = false; consent.disabled = false; send.disabled = true; reportMessage.textContent = '';
  panel.hidden = false; panel.scrollIntoView({ behavior: matchMedia('(prefers-reduced-motion: reduce)').matches ? 'instant' : 'smooth', block: 'nearest' });
  element('report-title').setAttribute('tabindex', '-1'); element('report-title').focus({ preventScroll: true });
});
element('close-report').addEventListener('click', () => { closeReport(); report.focus(); });
consent.addEventListener('change', () => {
  if (!consent.checked) {
    controller?.abort(); controller = null; sending = false;
    send.textContent = 'Send report'; reportMessage.textContent = '';
  }
  send.disabled = !consent.checked || sending || !canReport(state);
});
send.addEventListener('click', async () => {
  if (!config || sending || !consent.checked || !state.preview) return;
  const snapshot = makeReport(state, true);
  const revision = state.revision;
  const attempt = new AbortController(); controller = attempt; sending = true;
  const deadline = window.setTimeout(() => attempt.abort(), 20_000);
  let submitted = false;
  send.disabled = true; send.textContent = 'Checking…';
  reportMessage.textContent = 'Verifying this report without a CAPTCHA challenge…';
  try {
    const token = await abortable(botToken(config), attempt.signal);
    if (attempt.signal.aborted || state.revision !== revision || state.preview?.requestId !== snapshot.requestId || !consent.checked) return;
    send.textContent = 'Sending…';
    submitted = true;
    await sendReport(config, snapshot, token, attempt.signal, () => !attempt.signal.aborted && state.revision === revision && state.preview?.requestId === snapshot.requestId && consent.checked);
    if (state.revision !== revision || state.preview?.requestId !== snapshot.requestId) return;
    reportMessage.textContent = 'Thank you. Your report will help improve the parsers.';
    state = { ...state, preview: null }; consent.disabled = true; send.disabled = true;
  } catch (error) {
    if (controller === attempt && state.revision === revision && state.preview?.requestId === snapshot.requestId) {
      reportMessage.textContent = error instanceof Error && error.name === 'AbortError' && !submitted
        ? 'Security checks timed out. Your query has not been sent. Please try again later.'
        : error instanceof Error && error.name !== 'AbortError' && error.name !== 'TypeError'
        ? error.message : 'The connection ended. The report may have been received; no automatic retry will be made.';
    }
  } finally {
    window.clearTimeout(deadline);
    if (controller === attempt) { controller = null; sending = false; send.textContent = 'Send report'; send.disabled = !state.preview || !consent.checked; }
  }
});
render();
