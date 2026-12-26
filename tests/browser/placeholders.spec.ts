import { test, expect } from '@playwright/test';
import type { Page } from '@playwright/test';

async function outputDocument(page: Page): Promise<string> {
  return page.evaluate(async () => {
    const path = '/node_modules/.vite/deps/@codemirror_view.js';
    const { EditorView } = await import(/* @vite-ignore */ path);
    const content = document.querySelector('#output')!.shadowRoot!.querySelector('.cm-content');
    return EditorView.findFromDOM(content).state.doc.toString();
  });
}

test('empty source examples follow the selected language without starting conversion', async ({ page }) => {
  const conversionOrOutboundRequests: string[] = [];
  page.on('request', request => {
    const url = new URL(request.url());
    if (url.origin !== 'http://127.0.0.1:4183' || /(?:\/worker\.ts|\.wasm(?:\.gz)?|\/wasm_exec[^/]*)\b/.test(url.pathname)) {
      conversionOrOutboundRequests.push(request.url());
    }
  });
  await page.goto('/');
  const source = page.getByRole('textbox', { name: 'Source query' });
  const placeholder = source.locator('.cm-placeholder');
  const language = page.getByRole('combobox', { name: 'Source language' });
  await expect(placeholder).toContainText('YourTable');

  await language.selectOption('sigma');
  await expect(placeholder).toContainText('logsource:');
  await expect(placeholder).toContainText('detection:');
  await expect(placeholder).toContainText('condition: selection');
  expect(await placeholder.textContent()).toContain('\n  selection:\n    EventID: 4625\n');

  for (const [value, syntax] of [
    ['spl', 'search index=YOUR_INDEX'],
    ['eql', 'any where'],
    ['fql', 'EventID:4625+LogonType:3'],
    ['leql', 'where(EventID = 4625 AND LogonType = 3)'],
    ['kql', 'YourTable'],
  ]) {
    await language.selectOption(value);
    await expect(placeholder).toContainText(syntax);
  }
  await expect(page.locator('#query-size')).toHaveText('0 / 128 KB');
  await expect(page.getByRole('textbox', { name: 'Translated query' }).locator('.cm-placeholder')).toHaveText('Your translation will appear here.');
  await expect(page.locator('#status')).toHaveText('Ready');
  await expect(page.getByRole('button', { name: 'Copy', exact: true })).toBeDisabled();
  await expect(page.getByRole('button', { name: 'Report issue', exact: true })).toBeHidden();
  // Give the conversion debounce time to expire: placeholder changes stay idle.
  await page.waitForTimeout(500);
  expect(conversionOrOutboundRequests).toEqual([]);
});

test('changing source language preserves the draft and clearing reveals the latest example', async ({ page }) => {
  await page.goto('/');
  const source = page.getByRole('textbox', { name: 'Source query' });
  const language = page.getByRole('combobox', { name: 'Source language' });
  const draft = 'Events\n| where EventID == 4625';
  await source.fill(draft);
  await language.selectOption('sigma');
  await expect(source.locator('.cm-line')).toHaveText(['Events', '| where EventID == 4625']);
  await expect(source.locator('.cm-placeholder')).toHaveCount(0);
  await language.selectOption('eql');
  await language.selectOption('sigma');
  await expect(source.locator('.cm-line')).toHaveText(['Events', '| where EventID == 4625']);
  await source.fill('');
  await expect(source.locator('.cm-placeholder')).toContainText('condition: selection');
  await expect(page.locator('#query-size')).toHaveText('0 / 1 MB');
  await expect(page.locator('#status')).toHaveText('Ready');
});

test('the displayed source examples produce the expected filter with the pinned engine', async ({ page }) => {
  await page.goto('/');
  const source = page.getByRole('textbox', { name: 'Source query' });
  const expected: Record<string, string> = {
    kql: '// DATA SOURCE (kql): replace the placeholder with your data source.\n// > YourTable\nany where EventID == 4625 and LogonType == 3',
    spl: 'any where EventID == 4625 and LogonType == 3',
    eql: 'Source\n| where EventID == 4625 and LogonType == 3',
    sigma: '// RULE METADATA (sigma, title)\n// > title: Failed network logon\n// DATA SOURCE (sigma): replace the placeholder with your data source.\n// > logsource:\n// >   product: windows\n// >   service: security\nany where EventID == 4625 and LogonType == 3',
    fql: 'any where EventID == 4625 and LogonType == 3',
    leql: 'any where EventID == 4625 and LogonType == 3',
  };
  for (const value of ['kql', 'spl', 'eql', 'sigma', 'fql', 'leql']) {
    await source.fill('');
    await page.getByRole('combobox', { name: 'Source language' }).selectOption(value);
    await page.getByRole('combobox', { name: 'Target language' }).selectOption(value === 'eql' ? 'kql' : 'eql');
    const example = await source.locator('.cm-placeholder').textContent();
    expect(example).toBeTruthy();
    await source.fill(example!);
    await expect.poll(() => outputDocument(page), { timeout: 20_000 }).toBe(expected[value]);
  }
});
