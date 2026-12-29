import './style.css';
import { LANGUAGES, LABELS, isLanguage } from './types.ts';
import { editorRanges } from './offsets.ts';
import { SOURCE_EXAMPLES } from './examples.ts';
import { byteLength, initialState, edit, receive, canCopy, canReport, openReport, makeReport, shownDiagnostics } from './state.ts';
import { sourceByteLimit, formatByteLimit } from './limits.ts';
import { ConverterClient } from './worker-client.ts';
import { reportingConfig, botToken, sendReport } from './reporting.ts';
import { abortable } from './abort.ts';
import type { Port } from './worker-client.ts';
import type { ByteRange, EditorRange } from './offsets.ts';
import type { CarriedPart, Result } from './types.ts';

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
const grade = element<HTMLElement>('grade');
const carried = element<HTMLElement>('carried');
const carriedLossy = element<HTMLElement>('carried-lossy');
const carriedOther = element<HTMLDetailsElement>('carried-other');
const beside = element<HTMLElement>('beside');
const besideText = beside.querySelector('pre')!;
const copyBeside = element<HTMLButtonElement>('copy-beside');
const config = reportingConfig();
let state = initialState();
let debounce: number | undefined;
let sending = false;
let controller: AbortController | null = null;
// A long query can carry thousands of parts; render a bounded list and say how
// many more there are. The full text stays in the output pane.
const CARRIED_ITEM_LIMIT = 50;

const { createQueryEditor } = await import('./editor.ts');
const query = createQueryEditor({
  parent: element('query'), language: state.source, label: 'Source query',
  description: 'Paste a query or start typing. The size limit for the selected language is shown below. Tab moves focus out of the editor. Press Control F or Command F to search.',
  placeholder: SOURCE_EXAMPLES[state.source], onChange: changed,
});
const output = createQueryEditor({
  parent: element('output'), language: state.target, label: 'Translated query',
  description: 'Read-only translation. Check field names and data sources before use. Press Control F or Command F to search.',
  placeholder: 'Your translation will appear here.', readOnly: true,
});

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
  element('report-preview').textContent = '';
  reportMessage.textContent = ''; send.disabled = true; send.textContent = 'Send report';
}

function changed(): void {
  closeReport();
  if (!isLanguage(from.value) || !isLanguage(to.value)) return;
  query.setLanguage(from.value); output.setLanguage(to.value);
  query.setPlaceholder(SOURCE_EXAMPLES[from.value]);
  state = edit(state, { query: query.getValue(), source: from.value, target: to.value });
  window.clearTimeout(debounce); converter.cancel(); render();
  if (!state.query.trim()) return;
  const limit = sourceByteLimit(state.source);
  if (state.query.length > limit || byteLength(state.query) > limit) {
    state = receive(state, { id: state.revision, status: 'error', output: '', reportable: false, versions: {}, diagnostics: [{ severity: 'error', code: 'input.limit', message: `This query exceeds the ${formatByteLimit(limit)} ${LABELS[state.source]} parser limit. Shorten it to continue.` }] });
    render(); return;
  }
  const snapshot = { id: state.revision, source: state.source, target: state.target, query: state.query };
  debounce = window.setTimeout(() => converter.run(snapshot), 250);
}

const plural = (count: number, one: string, many: string): string => count === 1 ? `1 ${one}` : `${count} ${many}`;
const sentence = (text: string): string => text.charAt(0).toUpperCase() + text.slice(1);
const hasNoTarget = (result: Result): boolean => result.status === 'error' || result.status === 'partial' || result.fidelity === 'partial';

// The status says what became of the query, the grade how far it can be trusted.
function verdict(result: Result): { label: string; tone: string; grade: string } {
  if (hasNoTarget(result)) {
    const count = result.carried?.filter(part => part.lossy).length ?? 0;
    const grade = result.fidelity === 'partial' ? (count ? plural(count, 'unsupported part', 'unsupported parts') : 'No target output') : result.fidelity === 'unread' ? 'Not read' : '';
    return { label: 'Needs attention', tone: 'error', grade };
  }
  switch (result.fidelity) {
    case 'exact': return { label: 'Translated', tone: 'success', grade: 'Exact' };
    case 'notes': {
      const count = result.notes?.length ?? 0;
      return { label: 'Translated', tone: 'success', grade: count ? plural(count, 'note', 'notes') : 'With notes' };
    }
    case 'unread': return { label: 'Not translated', tone: 'untranslated', grade: 'Not read' };
  }
  const labels = { empty: 'Ready', success: 'Translated', warning: 'Review warnings', partial: 'Partly translated', incomplete: 'Incomplete', error: 'Needs attention' };
  return { label: labels[result.status], tone: result.status, grade: '' };
}

function selectControl(label: string, editor: { select(range: EditorRange): void }, range: EditorRange, name?: string): HTMLButtonElement {
  const button = document.createElement('button');
  button.type = 'button'; button.className = 'link-button'; button.textContent = label;
  if (name) button.setAttribute('aria-label', name);
  button.addEventListener('click', () => editor.select(range));
  return button;
}

function renderCarried(parts: CarriedPart[], source: (range: ByteRange) => EditorRange, target: (range: ByteRange) => EditorRange, sourceOnly: boolean): void {
  const items = (list: CarriedPart[], start: number): HTMLLIElement[] => {
    const shown = list.slice(0, CARRIED_ITEM_LIMIT).map((part, index) => {
      const item = document.createElement('li');
      const summary = document.createElement('p');
      if (part.what) { const what = document.createElement('strong'); what.textContent = part.what; summary.append(what); }
      if (part.why) summary.append(`${part.what ? ' ' : ''}${sentence(part.why)}`);
      summary.append(`${part.what || part.why ? ' ' : ''}Written in ${isLanguage(part.language) ? LABELS[part.language] : part.language}.`);
      const text = document.createElement('pre'); text.textContent = part.text;
      const actions = document.createElement('div'); actions.className = 'carried-actions';
      const partName = part.what ?? part.text;
      const number = start + index + 1;
      actions.append(selectControl('Show in source', query, source(part), `Show in source for part ${number}: ${partName}`));
      if (!sourceOnly && part.place) actions.append(selectControl('Show in output', output, target(part.place), `Show in output for part ${number}: ${partName}`));
      item.append(summary, text, actions);
      return item;
    });
    if (list.length > CARRIED_ITEM_LIMIT) {
      const more = document.createElement('li'); more.className = 'carried-more';
      more.textContent = `and ${list.length - CARRIED_ITEM_LIMIT} more`;
      shown.push(more);
    }
    return shown;
  };
  const listed = parts.filter(part => part.reason !== 'comment');
  const lossy = listed.filter(part => part.lossy);
  const other = listed.filter(part => !part.lossy);
  carried.hidden = !listed.length;
  carriedLossy.hidden = !lossy.length;
  carried.setAttribute('aria-label', sourceOnly ? 'Unsupported source parts' : 'Parts kept as text');
  carriedLossy.querySelector('h2')!.textContent = sourceOnly ? 'Unsupported by target; source retained' : 'Not translated, kept as text';
  carriedLossy.querySelector('ul')!.replaceChildren(...items(lossy, 0));
  carriedOther.hidden = !other.length;
  carriedOther.open = false;
  carriedOther.querySelector('summary')!.textContent = `${sourceOnly ? 'Other source parts retained' : 'Other parts kept as text'} (${other.length})`;
  carriedOther.querySelector('ul')!.replaceChildren(...items(other, lossy.length));
}

function render(): void {
  const result = state.result;
  const editing = !!state.query.trim() && !result;
  const hasUnsupportedSourceParts = !!result?.carried?.some(part => part.lossy);
  const text = canCopy(state) ? result!.output : '';
  const source = editorRanges(result ? state.query : '');
  const target = editorRanges(text);
  output.setValue(text);
  output.setMarks((text ? result!.carried ?? [] : []).flatMap(part => part.place ? [{ ...target(part.place), lossy: !!part.lossy }] : []));
  output.setBusy(editing);
  copy.disabled = !canCopy(state);
  copy.querySelector('span')!.textContent = 'Copy';
  const limit = sourceByteLimit(state.source);
  const label = formatByteLimit(limit);
  const bytes = state.query.length > limit ? limit + 1 : byteLength(state.query);
  element('query-size').textContent = bytes > limit ? `Over ${label}` : `${bytes ? (bytes / 1024).toFixed(1) + ' KB' : '0'} / ${label}`;
  element('query-size').classList.toggle('over-limit', bytes > limit);
  const shown = result ? verdict(result) : { label: editing ? 'Translating…' : 'Ready', tone: editing ? 'working' : 'empty', grade: '' };
  status.dataset.status = shown.tone;
  status.textContent = shown.label;
  grade.hidden = !shown.grade;
  grade.textContent = shown.grade;
  grade.dataset.grade = result?.fidelity ?? '';
  outputHelp.textContent = editing ? 'Updating your translation'
    : result?.fidelity === 'unread' ? 'This query could not be read'
    : result && hasNoTarget(result) ? `No target query was generated.${hasUnsupportedSourceParts ? ' See the unsupported source parts below.' : ''}`
    : canCopy(state) ? 'Check field names and data sources before use'
    : result?.status === 'incomplete' ? 'Finish your query to continue'
    : result ? 'Review the message below' : 'Waiting for a query';
  diagnostics.replaceChildren();
  if (result?.diagnostics.length) {
    // Each note is also a diagnostic; its row can show what it is about.
    const notes = [...result.notes ?? []];
    for (const [position, diagnostic] of shownDiagnostics(result.diagnostics).entries()) {
      const row = document.createElement('p'); row.className = `diagnostic ${diagnostic.severity}`;
      const label = document.createElement('strong');
      label.textContent = diagnostic.severity === 'warning' ? 'Warning' : diagnostic.severity === 'error' ? 'Error' : 'Note';
      const detail = document.createElement('span'); detail.textContent = diagnostic.message;
      if (diagnostic.line && diagnostic.line > 0) detail.textContent += ` (line ${diagnostic.line}${diagnostic.column ? `, column ${diagnostic.column}` : ''})`;
      row.append(label, detail); diagnostics.append(row);
      const index = notes.findIndex(note => note.code === diagnostic.code && note.message === diagnostic.message);
      const [note] = index < 0 ? [] : notes.splice(index, 1);
      if (note && note.end > note.start) row.append(selectControl('Show in source', query, source(note), `Show in source for note ${position + 1}: ${note.message}`));
    }
  } else if (editing || result?.status === 'success') {
    const note = document.createElement('p'); note.className = 'quiet-note';
    note.textContent = editing ? 'Translation happens locally. Nothing is being uploaded.' : 'Translation ready.';
    diagnostics.append(note);
  }
  const sourceOnly = result ? hasNoTarget(result) : false;
  renderCarried(result?.carried ?? [], source, target, sourceOnly);
  const besideTextValue = sourceOnly ? '' : result?.beside ?? '';
  beside.hidden = !besideTextValue;
  besideText.textContent = besideTextValue;
  copyBeside.disabled = !besideTextValue;
  element('beside-title').textContent = besideTextValue ? `${LABELS[state.target]} cannot hold these parts` : '';
  copyBeside.textContent = 'Copy parts';
  report.hidden = !canReport(state);
  element('report-controls').hidden = !canReport(state);
  element('report-unavailable').hidden = !!config;
  report.disabled = !config;
  report.title = config ? 'Review and explicitly share this completed query' : 'Reporting has not been configured for this build';
}

from.addEventListener('change', changed);
to.addEventListener('change', changed);
copy.addEventListener('click', async () => {
  if (!canCopy(state)) return;
  const revision = state.revision;
  try {
    await navigator.clipboard.writeText(state.result!.output);
    if (revision === state.revision) copy.querySelector('span')!.textContent = 'Copied';
  } catch { output.selectAll(); outputHelp.textContent = 'Press Ctrl+C or ⌘C to copy the selected translation'; }
});

copyBeside.addEventListener('click', async () => {
  const text = state.result && hasNoTarget(state.result) ? '' : state.result?.beside;
  if (!text) return;
  const revision = state.revision;
  try {
    await navigator.clipboard.writeText(text);
    if (revision === state.revision) copyBeside.textContent = 'Copied';
  } catch { getSelection()?.selectAllChildren(besideText); copyBeside.textContent = 'Press Ctrl+C or ⌘C'; }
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
