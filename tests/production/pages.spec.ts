import { test, expect } from '@playwright/test';

type Violation = { directive: string; uri: string; source: string; line: number; column: number };
type InspectedWindow = Window & { cspViolations: Violation[] };

test('production Pages path, strict CSP and compressed WASM work without automatic uploads', async ({ page }) => {
  const errors: string[] = [], outside: string[] = [];
  page.on('pageerror', error => errors.push(error.message));
  page.on('request', request => { if (!request.url().startsWith('http://127.0.0.1:4186/')) outside.push(request.url()); });
  await page.addInitScript(() => {
    (window as InspectedWindow).cspViolations = [];
    document.addEventListener('securitypolicyviolation', event => {
      (window as InspectedWindow).cspViolations.push({ directive: event.violatedDirective, uri: event.blockedURI, source: event.sourceFile, line: event.lineNumber, column: event.columnNumber });
    });
  });
  await page.goto('/query-converter/');
  await page.getByRole('textbox', { name: 'Source query' }).fill('YourTable | where EventID == 4625');
  await expect(page.getByRole('textbox', { name: 'Translated query' })).toHaveText(/4625/, { timeout: 20_000 });
  // EQL has no aggregate step; SPL supports dcount's distinct-count lowering.
  // Pin the same EQL partial contract as the compiled WASM smoke test.
  await page.getByRole('combobox', { name: 'Target language' }).selectOption('eql');
  await page.getByRole('textbox', { name: 'Source query' }).fill('YourTable | where EventID == 4625 | summarize dcount(User)');
  await expect(page.locator('#status')).toHaveText('Partly translated');
  await expect(page.locator('#grade')).toHaveText('1 part kept as text');
  await expect(page.locator('#grade')).toHaveAttribute('data-grade', 'partial');
  await expect(page.getByRole('textbox', { name: 'Translated query' })).toHaveText('// PARTIAL TRANSLATION: 1 part is not translated (aggregate). Each is kept below in a NOT TRANSLATED comment at its place.\n// DATA SOURCE (kql): replace the placeholder with your data source.\n// > YourTable\nany where EventID == 4625\n// NOT TRANSLATED (kql, no-equivalent, aggregate): EQL has no equivalent for this step.\n// > summarize dcount(User)', { useInnerText: true });
  await expect(page.locator('#carried-lossy pre')).toHaveText('summarize dcount(User)');
  if (await page.getByRole('button', { name: 'Report issue', exact: true }).isDisabled()) {
    await expect(page.locator('#report-unavailable')).toBeVisible();
  }
  await expect(page.locator('#query .cm-lineNumbers')).toBeVisible();
  await expect(page.getByRole('textbox', { name: 'Source query' })).toHaveCSS('font-size', '13px');
  await expect(page.getByRole('textbox', { name: 'Source query' })).toHaveCSS('line-height', '20.8px');
  await expect(page.locator('#query .cm-scroller')).toHaveCSS('font-family', /ui-monospace/);
  await expect(page.getByRole('textbox', { name: 'Source query' }).locator('span').filter({ hasText: /^where$/ })).toHaveCSS('color', 'rgb(124, 156, 191)');
  await page.getByRole('textbox', { name: 'Source query' }).press('ControlOrMeta+f');
  await expect(page.locator('#query').getByRole('textbox', { name: 'Find', exact: true })).toBeVisible();
  // Chromium can attempt a source-less inline color style while replacing a
  // highlighted multiline selection. CSP blocks that native editing no-op.
  // All application-generated violations (including inline style elements) fail.
  const violations = await page.evaluate(() => (window as InspectedWindow).cspViolations);
  expect(violations.filter(item => !(item.directive === 'style-src-attr' && item.uri === 'inline' && item.source === '' && item.line === 0 && item.column === 0))).toEqual([]);
  expect(violations.length).toBeLessThanOrEqual(1);
  expect(await page.locator('#query').evaluate(host => ({ styles: host.shadowRoot!.querySelectorAll('style').length, sheets: host.shadowRoot!.adoptedStyleSheets.length }))).toEqual({ styles: 0, sheets: 1 });
  expect(errors).toEqual([]);
  expect(outside).toEqual([]);
});
