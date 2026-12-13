import { test, expect } from '@playwright/test';

test('live conversion is local and incomplete input cannot be reported or copied', async ({ page }) => {
  const outbound: string[] = [];
  page.on('request', request => { if (!request.url().startsWith('http://127.0.0.1:4183')) outbound.push(request.url()); });
  await page.goto('/');
  await expect(page.getByRole('button', { name: 'Copy', exact: true })).toBeDisabled();
  await page.getByRole('textbox', { name: 'Source query' }).fill('DeviceEvents | where foo == 1');
  await expect(page.getByRole('textbox', { name: 'Translated query' })).toHaveText('| where foo = 1', { timeout: 20_000 });
  await expect(page.locator('#diagnostics')).toContainText('Only the filter is translated. Select the matching data source in your target SIEM.');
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
  page.on('request', request => { if (request.url().startsWith('https://reports.example.test') || request.url().includes('recaptcha')) requests.push(request.url()); });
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
  await page.route('https://reports.example.test/v1/csrf', route => route.fulfill({ json: { csrfToken: 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA' }, headers: { 'Access-Control-Allow-Origin': 'http://127.0.0.1:4183', 'Access-Control-Allow-Credentials': 'true' } }));
  await page.route('https://reports.example.test/v1/reports', async route => {
    if (route.request().method() === 'OPTIONS') return route.fulfill({ status: 204, headers: { 'Access-Control-Allow-Origin': 'http://127.0.0.1:4183', 'Access-Control-Allow-Headers': 'content-type,x-bot-token,x-csrf-token', 'Access-Control-Allow-Methods': 'POST', 'Access-Control-Allow-Credentials': 'true' } });
    expect(route.request().headers()['x-csrf-token']).toBe('AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA');
    received.push(route.request().postDataJSON());
    await route.fulfill({ status: 202, headers: { 'Access-Control-Allow-Origin': 'http://127.0.0.1:4183', 'Access-Control-Allow-Credentials': 'true' }, body: '{}' });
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
  expect(await source.locator('.cm-line').allTextContents()).toEqual([original]);
  await expect(page.locator('#diagnostics')).toContainText('exceeds 16 KB');
  await expect(page.getByRole('textbox', { name: 'Translated query' }).locator('.cm-line')).toHaveText('Your translation will appear here.');
  await expect(page.getByRole('button', { name: 'Copy', exact: true })).toBeDisabled();
  await expect(page.getByRole('button', { name: 'Report issue', exact: true })).toBeHidden();
  const multibyte = '😀'.repeat(4097) + ' and b == 2';
  await source.fill(multibyte);
  await expect(source.locator('.cm-line')).toHaveText(multibyte);
  await expect(page.locator('#diagnostics')).toContainText('exceeds 16 KB');
  await expect(page.getByRole('button', { name: 'Copy', exact: true })).toBeDisabled();
});


test('CraftedSignal editors provide highlighting, line numbers, bracket completion, undo and local search', async ({ page }) => {
  await page.goto('/');
  const source = page.getByRole('textbox', { name: 'Source query' });
  const output = page.getByRole('textbox', { name: 'Translated query' });
  await source.fill('Events\n| where Name == "sample"');
  await expect(page.locator('#query .cm-lineNumbers')).toContainText('2');
  await expect(source.locator('span').filter({ hasText: /^where$/ })).toHaveCSS('color', 'rgb(124, 156, 191)');
  await expect(source.locator('span').filter({ hasText: /^"sample"$/ })).toHaveCSS('color', 'rgb(110, 173, 126)');
  await source.fill('');
  await source.press('(');
  await expect(source).toHaveText('()');
  await expect(source.locator('.cm-matchingBracket')).toHaveCount(2);
  await source.press('ControlOrMeta+z');
  await expect(source.locator('.cm-line')).toHaveText(['Events', '| where Name == \"sample\"']);
  await source.press(process.platform === 'darwin' ? 'Meta+Shift+z' : 'Control+y');
  await expect(source).toHaveText('()');
  await source.fill('Events | where EventID == 4625');
  await expect(output).toContainText('4625', { timeout: 20_000 });
  const translated = await output.textContent();
  await expect(output).toHaveAttribute('aria-readonly', 'true');
  await output.focus();
  await page.keyboard.type('should not edit');
  expect(await output.textContent()).toBe(translated);
  await source.focus();
  await source.press('ControlOrMeta+f');
  const find = page.locator('#query').getByRole('textbox', { name: 'Find', exact: true });
  await expect(find).toBeVisible();
  await find.pressSequentially('EventID');
  await expect(source.locator('.cm-searchMatch')).toHaveText('EventID');
  await find.press('Escape');
  await expect(find).toBeHidden();
  await source.focus();
  await source.press('Tab');
  await expect(page.getByRole('combobox', { name: 'Target language' })).toBeFocused();
});

for (const revoke of ['consent', 'preview'] as const) {
  test(`a pending security token cannot send after ${revoke === 'consent' ? 'consent is revoked' : 'the report preview is replaced'}`, async ({ page }) => {
    const posts: string[] = [];
    page.on('request', request => { if (request.method() === 'POST') posts.push(request.url()); });
    let release!: () => void;
    const held = new Promise<void>(resolve => { release = resolve; });
    let tokenRequested!: () => void;
    const requested = new Promise<void>(resolve => { tokenRequested = resolve; });
    await page.route('https://www.google.com/recaptcha/enterprise.js?*', route => route.fulfill({ contentType: 'text/javascript', body: 'window.grecaptcha={enterprise:{ready:fn=>fn(),execute:async()=>"test-bot-token"}};' }));
    await page.route('https://reports.example.test/v1/csrf', async route => {
      expect(route.request().postData()).toBe(null);
      tokenRequested();
      await held;
      await route.fulfill({ json: { csrfToken: 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA' }, headers: { 'Access-Control-Allow-Origin': 'http://127.0.0.1:4183', 'Access-Control-Allow-Credentials': 'true' } });
    });
    try {
      await page.goto('/');
      await page.getByRole('textbox', { name: 'Source query' }).fill('YourTable | where EventID > 4625');
      await page.getByRole('button', { name: 'Report issue', exact: true }).click();
      await page.getByRole('checkbox').check();
      await page.getByRole('button', { name: 'Send report', exact: true }).click();
      await requested;
      const aborted = page.waitForEvent('requestfailed', { predicate: request => request.url() === 'https://reports.example.test/v1/csrf' });
      if (revoke === 'consent') {
        await page.getByRole('checkbox').uncheck();
        await expect(page.getByRole('button', { name: 'Send report', exact: true })).toBeDisabled();
      } else {
        await page.getByRole('button', { name: 'Report issue', exact: true }).click();
        await expect(page.getByRole('checkbox')).not.toBeChecked();
        await page.getByRole('checkbox').check();
        await expect(page.getByRole('button', { name: 'Send report', exact: true })).toBeEnabled();
      }
      await aborted;
      release();
      await expect(page.locator('#report-message')).toHaveText('');
      expect(posts).toEqual([]);
    } finally { release(); }
  });
}
