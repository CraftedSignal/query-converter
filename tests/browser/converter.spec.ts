import { test, expect } from '@playwright/test';

test('live conversion is local and incomplete input cannot be reported or copied', async ({ page }) => {
  const outbound: string[] = [];
  page.on('request', request => { if (!request.url().startsWith('http://127.0.0.1:4183')) outbound.push(request.url()); });
  await page.goto('/');
  await expect(page.getByRole('button', { name: 'Copy', exact: true })).toBeDisabled();
  await page.getByRole('button', { name: 'Try an example' }).click();
  await expect(page.getByRole('textbox', { name: 'Translated query' })).toHaveValue(/4625/, { timeout: 20_000 });
  await expect(page.getByRole('button', { name: 'Copy', exact: true })).toBeEnabled();
  await page.getByRole('textbox', { name: 'Source query' }).fill('YourTable | where EventID ==');
  await page.getByRole('heading', { name: 'Query converter' }).click();
  await expect(page.locator('#status')).toHaveText('Incomplete');
  await expect(page.getByRole('button', { name: 'Copy', exact: true })).toBeDisabled();
  await expect(page.getByRole('button', { name: 'Report issue', exact: true })).toBeHidden();
  await page.getByRole('combobox', { name: 'Target language' }).selectOption('eql');
  await expect(page.locator('#status')).toHaveText('Incomplete');
  expect(outbound).toEqual([]);
});

test('report preview is deliberate and changes invalidate the reviewed snapshot', async ({ page }) => {
  const requests: string[] = [];
  page.on('request', request => { if (request.method() === 'POST' || request.url().includes('recaptcha')) requests.push(request.url()); });
  await page.goto('/');
  await page.getByRole('textbox', { name: 'Source query' }).fill('YourTable | where EventID > 4625');
  await page.getByRole('button', { name: 'Report issue', exact: true }).click();
  await expect(page.locator('#report-preview')).toHaveText('YourTable | where EventID > 4625');
  await expect(page.getByRole('button', { name: 'Send report', exact: true })).toBeDisabled();
  await page.getByRole('checkbox').check();
  await expect(page.getByRole('button', { name: 'Send report', exact: true })).toBeEnabled();
  expect(requests).toEqual([]);
  await page.getByRole('textbox', { name: 'Source query' }).fill('YourTable | where EventID >');
  await expect(page.locator('#report-panel')).toBeHidden();
  expect(requests).toEqual([]);
});

test('only a consented snapshot is sent and no visible captcha is created', async ({ page }) => {
  const received: unknown[] = [];
  await page.route('https://www.google.com/recaptcha/enterprise.js?*', route => route.fulfill({ contentType: 'text/javascript', body: 'window.grecaptcha={enterprise:{ready:fn=>fn(),execute:async()=>"test-bot-token"}};' }));
  await page.route('https://reports.example.test/v1/reports', async route => {
    if (route.request().method() === 'OPTIONS') return route.fulfill({ status: 204, headers: { 'Access-Control-Allow-Origin': 'http://127.0.0.1:4183', 'Access-Control-Allow-Headers': 'content-type,x-bot-token', 'Access-Control-Allow-Methods': 'POST' } });
    received.push(route.request().postDataJSON());
    await route.fulfill({ status: 202, headers: { 'Access-Control-Allow-Origin': 'http://127.0.0.1:4183' }, body: '{}' });
  });
  await page.goto('/');
  await page.getByRole('textbox', { name: 'Source query' }).fill('YourTable | where EventID > 4625');
  await page.getByRole('button', { name: 'Report issue', exact: true }).click();
  await page.getByRole('checkbox').check();
  await page.getByRole('button', { name: 'Send report', exact: true }).click();
  await expect(page.locator('#report-message')).toContainText('Thank you');
  expect(received).toHaveLength(1);
  expect(received[0]).toMatchObject({ query: 'YourTable | where EventID > 4625', consent: true, completed: true });
  await expect(page.locator('iframe')).toHaveCount(0);
});

test('editor and footer fit on a small screen', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto('/');
  await expect(page.getByRole('textbox', { name: 'Source query' })).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
});

test('pasting an oversized query never truncates away a predicate', async ({ page }) => {
  await page.goto('/');
  const source = page.getByRole('textbox', { name: 'Source query' });
  const prefix = 'Events | where a == 1';
  const original = prefix + ' '.repeat(16_384 - prefix.length) + ' and b == 2';
  await source.focus();
  await page.keyboard.insertText(original);
  expect((await source.inputValue()).length).toBe(original.length);
  expect((await source.inputValue()).endsWith(' and b == 2')).toBe(true);
  await expect(page.locator('#diagnostics')).toContainText('exceeds 16 KB');
  await expect(page.getByRole('textbox', { name: 'Translated query' })).toHaveValue('');
  await expect(page.getByRole('button', { name: 'Copy', exact: true })).toBeDisabled();
  await expect(page.getByRole('button', { name: 'Report issue', exact: true })).toBeHidden();
});
