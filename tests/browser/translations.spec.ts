// The page must show every answer of the engine: the output, its grade, the
// notes and the parts kept as text. Each expectation is taken from the response
// contract (engine/contract.go). The engine itself, run here in Node against the
// same WASM the page loads, is the reference for texts and byte offsets.
import { test, expect } from '@playwright/test';
import type { Locator, Page } from '@playwright/test';
import { readFile } from 'node:fs/promises';
import { createRequire } from 'node:module';

interface Carried { language: string; text: string; reason: string; what?: string; lossy?: boolean; why?: string; start: number; end: number; place?: { start: number; end: number }; }
interface Response {
  status: string; output: string; fidelity?: string; beside?: string; reportable: boolean;
  diagnostics: { code: string; message: string }[];
  notes?: { code: string; message: string; start: number; end: number }[];
  carried?: Carried[];
}

const require = createRequire(import.meta.url);
let loading: Promise<void> | undefined;
async function engine(source: string, target: string, query: string): Promise<Response> {
  const bridge = globalThis as unknown as { Go: new () => { importObject: WebAssembly.Imports; run(i: WebAssembly.Instance): Promise<void> }; convertQuery(json: string): string };
  loading ??= (async () => {
    require('../../public/wasm_exec.js');
    const go = new bridge.Go();
    const { instance } = await WebAssembly.instantiate(await readFile(new URL('../../public/engine.wasm', import.meta.url)), go.importObject);
    void go.run(instance);
  })();
  await loading;
  return JSON.parse(bridge.convertQuery(JSON.stringify({ id: 1, source, target, query }))) as Response;
}

// Offsets of the contract are UTF-8 bytes; slicing bytes is the independent check.
const slice = (text: string, range: { start: number; end: number }): string =>
  Buffer.from(text).subarray(range.start, range.end).toString();
const capitalised = (text: string): string => text[0]!.toUpperCase() + text.slice(1);
const LABEL: Record<string, string> = { kql: 'Kusto KQL', spl: 'Splunk SPL', eql: 'Elastic EQL', sigma: 'Sigma', fql: 'Falcon FQL', leql: 'InsightIDR LEQL' };

const UNPACK = 'T | where a == 1 | evaluate bag_unpack(d)';
const PARTIAL = 'Events | extend a=ABS(1)';
const PARTIAL_WIDE = 'T | where name == "é😀ü" | extend a=ABS(1)';
const DEDUP_WIDE = 'index=main user="é😀" | dedup host';
const INCOMPLETE = 'T | where a ==';

async function editorState(page: Page, id: 'query' | 'output'): Promise<{ document: string; selected: string; focused: boolean }> {
  return page.evaluate(async editor => {
    const path = '/node_modules/.vite/deps/@codemirror_view.js';
    const { EditorView } = await import(/* @vite-ignore */ path);
    const root = document.querySelector(`#${editor}`)!.shadowRoot!;
    const view = EditorView.findFromDOM(root.querySelector('.cm-content'));
    const range = view.state.selection.main;
    return { document: view.state.doc.toString(), selected: view.state.sliceDoc(range.from, range.to), focused: view.hasFocus };
  }, id);
}

async function open(page: Page, source: string, target: string): Promise<Locator> {
  await page.goto('/');
  await page.getByRole('combobox', { name: 'Source language' }).selectOption(source);
  await page.getByRole('combobox', { name: 'Target language' }).selectOption(target);
  return page.getByRole('textbox', { name: 'Source query' });
}

async function translate(page: Page, source: string, target: string, query: string): Promise<Response> {
  const input = await open(page, source, target);
  await input.fill(query);
  const expected = await engine(source, target, query);
  await expect(page.locator('#status')).not.toHaveText(/^(Ready|Translating…)$/, { timeout: 60_000 });
  return expected;
}

const copyButton = (page: Page): Locator => page.getByRole('button', { name: 'Copy', exact: true });
const clipboard = (page: Page): Promise<string> => page.evaluate(() => navigator.clipboard.readText());

test.use({ permissions: ['clipboard-read', 'clipboard-write'] });

test('a partly translated query shows its output and copies exactly it', async ({ page }) => {
  const expected = await translate(page, 'kql', 'spl', PARTIAL);
  expect(expected.status).toBe('partial');
  expect(expected.output).toContain('extend a=ABS(1)');
  expect((await editorState(page, 'output')).document).toBe(expected.output);
  await expect(page.locator('#output-help')).toContainText('Check field names and data sources before use');
  await expect(page.locator('#output-help')).toContainText('Some parts are kept as text');
  await copyButton(page).click();
  // The button's name changes with its text.
  await expect(page.locator('#copy')).toHaveText('Copied');
  expect(await clipboard(page)).toBe(expected.output);
});

test('status and grade follow the fidelity of the answer', async ({ page }) => {
  const source = await open(page, 'kql', 'spl');
  const status = page.locator('#status');
  const grade = page.locator('#grade');
  await expect(status).toHaveText('Ready');
  await expect(grade).toBeHidden();

  await source.fill(PARTIAL);
  const partial = await engine('kql', 'spl', PARTIAL);
  const lossy = partial.carried!.filter(part => part.lossy).length;
  await expect(status).toHaveText('Partly translated', { timeout: 60_000 });
  await expect(grade).toHaveText(lossy === 1 ? '1 part kept as text' : `${lossy} parts kept as text`);
  await expect(grade).toHaveAttribute('data-grade', 'partial');

  await page.getByRole('combobox', { name: 'Target language' }).selectOption('kql');
  const same = await engine('kql', 'kql', PARTIAL);
  await expect(status).toHaveText('Translated', { timeout: 60_000 });
  // The same language keeps the source; the grade is the one the engine gives.
  if (same.fidelity === 'exact') await expect(grade).toHaveText('Exact');
  else await expect(grade).toBeHidden();

  const filter = 'YourTable | where EventID == 4625';
  const noted = await engine('kql', 'spl', filter);
  await page.getByRole('combobox', { name: 'Target language' }).selectOption('spl');
  await source.fill(filter);
  await expect(status).toHaveText('Translated', { timeout: 60_000 });
  const count = noted.notes?.length ?? 0;
  await expect(grade).toHaveText(noted.fidelity === 'exact' ? 'Exact' : count === 0 ? 'With notes' : count === 1 ? '1 note' : `${count} notes`);
  await expect(grade).toHaveAttribute('data-grade', noted.fidelity!);

  await source.fill(INCOMPLETE);
  await expect(status).toHaveText('Incomplete');
  await expect(grade).toBeHidden();
});

test('a note selects the text it is about in the source editor', async ({ page }) => {
  const expected = await translate(page, 'spl', 'kql', DEDUP_WIDE);
  const notes = expected.notes!.filter(note => note.end > note.start);
  expect(notes.length).toBeGreaterThan(0);
  await expect(page.locator('#grade')).toHaveText(expected.notes!.length === 1 ? '1 note' : `${expected.notes!.length} notes`);
  const controls = page.locator('#diagnostics').getByRole('button', { name: 'Show in source' });
  await expect(controls).toHaveCount(notes.length);
  for (const [index, note] of notes.entries()) {
    await expect(controls.nth(index)).toHaveAttribute('aria-label', new RegExp(`^Show in source for note ${index + 1}:`));
    await controls.nth(index).click();
    const state = await editorState(page, 'query');
    expect(state.selected).toBe(slice(DEDUP_WIDE, note));
    expect(state.focused).toBe(true);
  }
});

test('parts kept as text are listed, explained and selectable', async ({ page }) => {
  const expected = await translate(page, 'kql', 'spl', PARTIAL_WIDE);
  const listed = expected.carried!.filter(part => part.reason !== 'comment');
  const lossy = listed.filter(part => part.lossy);
  const other = listed.filter(part => !part.lossy);
  expect(lossy.length).toBeGreaterThan(0);

  const section = page.locator('#carried');
  await expect(section).toBeVisible();
  await expect(section.getByRole('heading', { name: /not translated/i })).toBeVisible();
  const items = section.locator('#carried-lossy li');
  await expect(items).toHaveCount(lossy.length);
  if (other.length) {
    await expect(section.locator('details')).not.toHaveAttribute('open');
    await expect(section.locator('details li')).toHaveCount(other.length);
    await expect(section.locator('details li').first().locator('button').first()).toHaveAttribute('aria-label', `Show in source for part ${lossy.length + 1}: ${other[0].what ?? other[0].text}`);
  } else await expect(section.locator('details')).toBeHidden();

  for (const [index, part] of lossy.entries()) {
    const item = items.nth(index);
    if (part.what) await expect(item).toContainText(part.what);
    await expect(item).toContainText(capitalised(part.why!));
    await expect(item).toContainText(LABEL[part.language]!);
    // A space separates what and why in the text content.
    expect(await item.locator('p').textContent()).toContain(`${part.what} ${capitalised(part.why!)}`);
    expect(await item.locator('pre').textContent()).toBe(part.text);
    const sourceButton = item.getByRole('button', { name: 'Show in source' });
    await expect(sourceButton).toHaveAttribute('aria-label', `Show in source for part ${index + 1}: ${part.what ?? part.text}`);
    await sourceButton.click();
    const source = await editorState(page, 'query');
    expect(source.selected).toBe(slice(PARTIAL_WIDE, part));
    expect(source.focused).toBe(true);
    const outputButton = item.getByRole('button', { name: 'Show in output' });
    await expect(outputButton).toHaveAttribute('aria-label', `Show in output for part ${index + 1}: ${part.what ?? part.text}`);
    await outputButton.click();
    const output = await editorState(page, 'output');
    expect(output.selected).toBe(slice(expected.output, part.place!));
    expect(output.focused).toBe(true);
  }
});

test('parts that do not change the translation are closed by default', async ({ page }) => {
  const query = 'title: Example rule\nid: 1b0e0000-0000-4000-8000-000000000000\nlevel: high\nlogsource:\n  product: windows\ndetection:\n  keywords:\n    - mimikatz\n  condition: keywords\n';
  const expected = await translate(page, 'sigma', 'kql', query);
  const other = expected.carried!.filter(part => !part.lossy && part.reason !== 'comment');
  expect(expected.carried!.some(part => part.lossy)).toBe(false);
  expect(other.length, 'the example must carry parts that do not make the result partial').toBeGreaterThan(0);
  const details = page.locator('#carried details');
  await expect(details).not.toHaveAttribute('open');
  await expect(details.locator('li')).toHaveCount(other.length);
  await expect(details.locator('li').first()).toBeHidden();
  await details.locator('summary').click();
  await expect(details.locator('li').first()).toBeVisible();
  await expect(page.locator('#carried-lossy')).toBeHidden();
});

test('comments are not listed as parts', async ({ page }) => {
  const query = 'index=main ```a remark``` | dedup host';
  const expected = await translate(page, 'spl', 'kql', query);
  expect(expected.carried!.some(part => part.reason === 'comment'), 'the example must carry a comment').toBe(true);
  await expect(page.locator('#carried li')).toHaveCount(expected.carried!.filter(part => part.reason !== 'comment').length);
  await expect(page.locator('#carried')).not.toContainText('a remark');
});

test('a result with nothing translated says so', async ({ page }) => {
  const source = await open(page, 'kql', 'eql');
  const nothing = 'T | evaluate bag_unpack(d)';
  await source.fill(nothing);
  const empty = await engine('kql', 'eql', nothing);
  expect(empty.status).toBe('partial');
  expect(empty.output).toBe('');
  await expect(page.locator('#status')).toHaveText('Not translated', { timeout: 60_000 });
  await expect(copyButton(page)).toBeDisabled();
  await expect(page.locator('#carried')).toBeVisible();

  // Unread text is kept in the output as text, but it is not a translation.
  const prose = 'hello world foo';
  const unread = await engine('kql', 'spl', prose);
  expect(unread.fidelity).toBe('unread');
  await source.fill(prose);
  await page.getByRole('combobox', { name: 'Target language' }).selectOption('spl');
  await expect(page.locator('#grade')).toHaveText('Not read', { timeout: 60_000 });
  await expect(page.locator('#status')).toHaveText('Not translated');
  expect((await editorState(page, 'output')).document).toBe(unread.output);
  await expect(copyButton(page)).toBeEnabled();
});

test('every carried part is marked in the output, lossy ones more strongly', async ({ page }) => {
  const expected = await translate(page, 'kql', 'spl', PARTIAL_WIDE);
  const placed = expected.carried!.filter(part => part.place);
  expect(placed.some(part => part.lossy)).toBe(true);
  const output = page.locator('#output');
  const marked = async (selector: string): Promise<string> => (await output.locator(selector).allTextContents()).join('');
  await expect(output.locator('.cm-carried').first()).toBeVisible();
  expect(await marked('.cm-carried')).toBe(placed.map(part => slice(expected.output, part.place!)).join('').replaceAll('\n', ''));
  expect(await marked('.cm-carried-lossy')).toBe(placed.filter(part => part.lossy).map(part => slice(expected.output, part.place!)).join('').replaceAll('\n', ''));
  const lossyStyle = await output.locator('.cm-carried-lossy').first().evaluate(node => getComputedStyle(node).backgroundColor);
  expect(lossyStyle).not.toBe('rgba(0, 0, 0, 0)');
});

for (const target of ['leql', 'fql']) {
  test(`${target} shows what it cannot hold beside the output, with its own copy`, async ({ page }) => {
    const expected = await translate(page, 'kql', target, UNPACK);
    expect(expected.beside).toBeTruthy();
    const beside = page.locator('#beside');
    await expect(beside).toBeVisible();
    await expect(beside.getByRole('heading')).toContainText(LABEL[target]!);
    await expect(beside.getByRole('heading')).toContainText(/cannot hold/i);
    expect(await beside.locator('pre').textContent()).toBe(expected.beside);
    await page.locator('#copy-beside').click();
    await expect(page.locator('#copy-beside')).toHaveText('Copied');
    expect(await clipboard(page)).toBe(expected.beside);
    await page.getByRole('combobox', { name: 'Target language' }).selectOption('spl');
    await expect(beside).toBeHidden();
  });
}

test('a partly translated query can be reported after preview and consent', async ({ page }) => {
  const received: { status?: string; query?: string }[] = [];
  const allow = { 'Access-Control-Allow-Origin': 'http://127.0.0.1:4183', 'Access-Control-Allow-Credentials': 'true' };
  await page.route('https://www.google.com/recaptcha/enterprise.js?*', route => route.fulfill({ contentType: 'text/javascript', body: 'window.grecaptcha={enterprise:{ready:fn=>fn(),execute:async()=>"test-bot-token"}};' }));
  await page.route('https://reports.example.test/v1/csrf', route => route.fulfill({ json: { csrfToken: 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA' }, headers: allow }));
  await page.route('https://reports.example.test/v1/reports', async route => {
    if (route.request().method() === 'OPTIONS') return route.fulfill({ status: 204, headers: { ...allow, 'Access-Control-Allow-Headers': 'content-type,x-bot-token,x-csrf-token', 'Access-Control-Allow-Methods': 'POST' } });
    received.push(route.request().postDataJSON());
    await route.fulfill({ status: 202, headers: allow, body: '{}' });
  });
  const expected = await translate(page, 'kql', 'spl', PARTIAL);
  expect(expected.status).toBe('partial');
  expect(expected.reportable, 'the example must be one the engine lets the user report').toBe(true);
  await page.getByRole('button', { name: 'Report issue', exact: true }).click();
  await expect(page.locator('#report-preview')).toHaveText(PARTIAL);
  await expect(page.getByRole('button', { name: 'Send report', exact: true })).toBeDisabled();
  await page.getByRole('checkbox').check();
  await page.getByRole('button', { name: 'Send report', exact: true }).click();
  await expect(page.locator('#report-message')).toContainText('Thank you');
  expect(received).toHaveLength(1);
  expect(received[0]).toMatchObject({ status: 'unsupported', query: PARTIAL, consent: true, completed: true });
});

for (const change of ['an edit', 'a language change'] as const) {
  test(`${change} clears every part of the previous answer at once`, async ({ page }) => {
    await translate(page, 'kql', 'leql', UNPACK);
    await expect(page.locator('#beside')).toBeVisible();
    await expect(page.locator('#carried')).toBeVisible();
    await page.getByRole('button', { name: 'Report issue', exact: true }).click();
    await expect(page.locator('#report-panel')).toBeVisible();
    // Read in the same task as the change, before any new answer can arrive.
    const after = await page.evaluate(kind => {
      if (kind === 'an edit') {
        const content = document.querySelector('#query')!.shadowRoot!.querySelector<HTMLElement>('.cm-content')!;
        content.focus();
        document.execCommand('insertText', false, ' ');
      } else {
        const select = document.querySelector<HTMLSelectElement>('#target-language')!;
        select.value = 'spl';
        select.dispatchEvent(new Event('change'));
      }
      return new Promise<Record<string, unknown>>(resolve => queueMicrotask(() => setTimeout(() => resolve({
        output: document.querySelector('#output')!.shadowRoot!.querySelectorAll('.cm-carried').length,
        grade: document.querySelector<HTMLElement>('#grade')!.hidden,
        carried: document.querySelector<HTMLElement>('#carried')!.hidden,
        items: document.querySelectorAll('#carried li').length,
        beside: document.querySelector<HTMLElement>('#beside')!.hidden,
        besideText: document.querySelector('#beside pre')!.textContent,
        report: document.querySelector<HTMLElement>('#report-panel')!.hidden,
        preview: document.querySelector('#report-preview')!.textContent,
        copy: document.querySelector<HTMLButtonElement>('#copy')!.disabled,
        status: document.querySelector('#status')!.textContent,
      }), 0)));
    }, change);
    expect(after).toEqual({ output: 0, grade: true, carried: true, items: 0, beside: true, besideText: '', report: true, preview: '', copy: true, status: 'Translating…' });
  });
}

test('a long note message is cut to the collector limit in the report', async ({ page }) => {
  const received: { diagnostics?: { message?: string }[] }[] = [];
  const allow = { 'Access-Control-Allow-Origin': 'http://127.0.0.1:4183', 'Access-Control-Allow-Credentials': 'true' };
  await page.route('https://www.google.com/recaptcha/enterprise.js?*', route => route.fulfill({ contentType: 'text/javascript', body: 'window.grecaptcha={enterprise:{ready:fn=>fn(),execute:async()=>"test-bot-token"}};' }));
  await page.route('https://reports.example.test/v1/csrf', route => route.fulfill({ json: { csrfToken: 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA' }, headers: allow }));
  await page.route('https://reports.example.test/v1/reports', async route => {
    if (route.request().method() === 'OPTIONS') return route.fulfill({ status: 204, headers: { ...allow, 'Access-Control-Allow-Headers': 'content-type,x-bot-token,x-csrf-token', 'Access-Control-Allow-Methods': 'POST' } });
    received.push(route.request().postDataJSON());
    await route.fulfill({ status: 202, headers: allow, body: '{}' });
  });
  const hint = 'hint.' + 'a'.repeat(1100);
  const query = `T | summarize ${hint}=1 count() by a | evaluate f(d)`;
  const expected = await translate(page, 'kql', 'spl', query);
  expect(expected.status).toBe('partial');
  expect(expected.reportable).toBe(true);
  await page.getByRole('button', { name: 'Report issue', exact: true }).click();
  await page.getByRole('checkbox').check();
  await page.getByRole('button', { name: 'Send report', exact: true }).click();
  await expect(page.locator('#report-message')).toContainText('Thank you');
  expect(received).toHaveLength(1);
  const messages = received[0].diagnostics!.map(d => d.message!);
  for (const message of messages) expect(new TextEncoder().encode(message).length).toBeLessThanOrEqual(1024);
  expect(messages.some(message => message.endsWith('…'))).toBe(true);
});

test('a long carried list renders a bounded number of parts and says how many more', async ({ page }) => {
  const query = 'T' + Array.from({ length: 60 }, (_, i) => ` | extend c${i}=ABS(${i})`).join('');
  const expected = await translate(page, 'kql', 'spl', query);
  expect(expected.status).toBe('partial');
  expect(expected.carried!.filter(part => part.lossy).length).toBe(60);
  const items = page.locator('#carried-lossy li');
  await expect(items).toHaveCount(51);
  await expect(items.last()).toContainText('and 10 more');
  expect((await editorState(page, 'output')).document).toBe(expected.output);
  expect(expected.output).toContain('extend c59=ABS(59)');
});

test('the partial-translation row stays visible with more than 15 notes', async ({ page }) => {
  const query = 'T' + Array.from({ length: 20 }, (_, i) => ` | evaluate bag_unpack(d${i})`).join('') + ' | extend z=ABS(1)';
  const expected = await translate(page, 'kql', 'spl', query);
  expect(expected.status).toBe('partial');
  expect(expected.notes!.length).toBe(20);
  await expect(page.locator('#diagnostics .diagnostic')).toHaveCount(16);
  await expect(page.locator('#diagnostics')).toContainText('1 part(s) of the source are not translated');
  await expect(page.locator('#grade')).toHaveText('1 part kept as text');
});
