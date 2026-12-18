import { test, expect } from '@playwright/test';
import type { Page } from '@playwright/test';

// CodeMirror virtualizes long lines; verify the complete document through its
// public view API rather than mistaking a rendered viewport for source text.
async function queryDocument(page: Page): Promise<string> {
  return page.evaluate(async () => {
    const path = '/node_modules/.vite/deps/@codemirror_view.js';
    const { EditorView } = await import(/* @vite-ignore */ path);
    const content = document.querySelector('#query')!.shadowRoot!.querySelector('.cm-content');
    return EditorView.findFromDOM(content).state.doc.toString();
  });
}

test('live conversion is local and incomplete input cannot be reported or copied', async ({ page }) => {
  const outbound: string[] = [];
  page.on('request', request => { if (!request.url().startsWith('http://127.0.0.1:4183')) outbound.push(request.url()); });
  await page.goto('/');
  await expect(page.getByRole('button', { name: 'Copy', exact: true })).toBeDisabled();
  await page.getByRole('textbox', { name: 'Source query' }).fill('DeviceEvents | where foo == 1');
  await expect(page.getByRole('textbox', { name: 'Translated query' })).toHaveText('search index=YOUR_INDEX | where foo = 1', { timeout: 20_000 });
  await expect(page.locator('#diagnostics')).toContainText('DeviceEvents');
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
  await page.getByRole('textbox', { name: 'Source query' }).fill('YourTable | where EventID == 4625 | summarize dcount(User)');
  await page.getByRole('button', { name: 'Report issue', exact: true }).click();
  await expect(page.locator('#report-preview')).toHaveText('YourTable | where EventID == 4625 | summarize dcount(User)');
  await expect(page.getByRole('button', { name: 'Send report', exact: true })).toBeDisabled();
  await page.getByRole('checkbox').check();
  await expect(page.getByRole('button', { name: 'Send report', exact: true })).toBeEnabled();
  expect(requests).toEqual([]);
  await page.getByRole('textbox', { name: 'Source query' }).fill('YourTable | where EventID ==');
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
  await page.getByRole('textbox', { name: 'Source query' }).fill('YourTable | where EventID == 4625 | summarize dcount(User)');
  await page.getByRole('button', { name: 'Report issue', exact: true }).click();
  await page.getByRole('checkbox').check();
  await page.getByRole('button', { name: 'Send report', exact: true }).click();
  await expect(page.locator('#report-message')).toContainText('Thank you');
  expect(received).toHaveLength(1);
  expect(received[0]).toMatchObject({ query: 'YourTable | where EventID == 4625 | summarize dcount(User)', consent: true, completed: true });
  await expect(page.locator('iframe')).toHaveCount(0);
});

test('editor and footer fit on a small screen', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto('/');
  await expect(page.getByRole('textbox', { name: 'Source query' })).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
  await page.getByRole('textbox', { name: 'Source query' }).fill('DeviceEvents | where foo >= 1.5');
  await expect(page.getByRole('textbox', { name: 'Translated query' })).toContainText('search index=YOUR_INDEX', { timeout: 60_000 });
  await expect(page.locator('#diagnostics')).toContainText('DeviceEvents');
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
});

test('pasting an oversized query never truncates away a predicate', async ({ page }) => {
  await page.goto('/');
  const source = page.getByRole('textbox', { name: 'Source query' });
  const prefix = 'Events | where a == 1';
  const original = prefix + ' '.repeat(131_072 - prefix.length) + ' and b == 2';
  await source.focus();
  await page.keyboard.insertText(original);
  expect((await queryDocument(page)) === original, 'The complete pasted document must remain intact').toBe(true);
  await expect(page.locator('#diagnostics')).toContainText('exceeds the 128 KB');
  await expect(page.getByRole('textbox', { name: 'Translated query' }).locator('.cm-line')).toHaveText('Your translation will appear here.');
  await expect(page.getByRole('button', { name: 'Copy', exact: true })).toBeDisabled();
  await expect(page.getByRole('button', { name: 'Report issue', exact: true })).toBeHidden();
  const multibyte = '😀'.repeat(32769) + ' and b == 2';
  await source.fill(multibyte);
  expect((await queryDocument(page)) === multibyte, 'UTF-8 over-limit text must remain intact').toBe(true);
  await expect(page.locator('#diagnostics')).toContainText('exceeds the 128 KB');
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
      await page.getByRole('textbox', { name: 'Source query' }).fill('YourTable | where EventID == 4625 | summarize dcount(User)');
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

test('queries above the former 16 KB cap translate locally and parser budgets follow the language', async ({ page }) => {
  const outbound: string[] = [];
  page.on('request', request => { if (!request.url().startsWith('http://127.0.0.1:4183')) outbound.push(request.url()); });
  await page.goto('/');
  const source = page.getByRole('textbox', { name: 'Source query' });
  await source.fill('Events | where a == 1' + ' '.repeat(17_000) + ' and b == 2');
  await expect(page.getByRole('textbox', { name: 'Translated query' })).toContainText('b = 2', { timeout: 60_000 });
  await expect(page.getByRole('button', { name: 'Copy', exact: true })).toBeEnabled();
  await expect(page.locator('#query-size')).toContainText('/ 128 KB');
  await page.getByRole('combobox', { name: 'Source language' }).selectOption('eql');
  await expect(page.locator('#query-size')).toContainText('/ 1 MB');
  expect(outbound).toEqual([]);
});

test('SPL wildcard exclusions cannot become positive matches and sort direction survives', async ({ page }) => {
  await page.goto('/');
  await page.getByRole('combobox', { name: 'Source language' }).selectOption('spl');
  await page.getByRole('combobox', { name: 'Target language' }).selectOption('kql');
  const source = page.getByRole('textbox', { name: 'Source query' });
  await source.fill('search index=security user!="Ali*"');
  await expect(page.locator('#status')).toHaveText('Unsupported', { timeout: 60_000 });
  await expect(page.getByRole('button', { name: 'Copy', exact: true })).toBeDisabled();
  await source.fill('search index=security | sort 0 score desc');
  await expect(page.getByRole('textbox', { name: 'Translated query' })).toHaveText('Source | sort by score desc');
  await expect(page.locator('#diagnostics')).toContainText('security');
});

test('multi-source queries preserve repeated filters, sort keys and row limits locally', async ({ page }) => {
  const outbound: string[] = [];
  page.on('request', request => { if (!request.url().startsWith('http://127.0.0.1:4183')) outbound.push(request.url()); });
  await page.goto('/');
  const source = page.getByRole('textbox', { name: 'Source query' });
  await source.fill('union SecurityEvent, DeviceEvents | where score > 1 | where score < 3 | sort by timestamp asc, record_id asc | take 7');
  await expect(page.getByRole('textbox', { name: 'Translated query' })).toHaveText('search (index=YOUR_INDEX_1 OR index=YOUR_INDEX_2) | where (score > 1 AND score < 3) | sort 0 -timestamp, -record_id | reverse | head 7', { timeout: 20_000 });
  await expect(page.locator('#diagnostics')).toContainText('SecurityEvent');
  await expect(page.locator('#diagnostics')).toContainText('DeviceEvents');
  await expect(page.getByRole('button', { name: 'Copy', exact: true })).toBeEnabled();
  await source.fill('union kind=inner SecurityEvent, DeviceEvents | where score > 1');
  await expect(page.locator('#status')).toHaveText('Unsupported');
  await expect(page.getByRole('button', { name: 'Copy', exact: true })).toBeDisabled();
  expect(outbound).toEqual([]);
});

test('nullable inequality and negation keep their source selection policy locally', async ({ page }) => {
  const outbound: string[] = [];
  page.on('request', request => { if (!request.url().startsWith('http://127.0.0.1:4183')) outbound.push(request.url()); });
  await page.goto('/');
  const source = page.getByRole('textbox', { name: 'Source query' });
  const output = page.getByRole('textbox', { name: 'Translated query' });
  await source.fill('T | where isnull(x) and x != 1');
  await expect(output).toHaveText('search index=YOUR_INDEX | where (isnull(x) AND (isnull(x) OR x != 1))', { timeout: 60_000 });
  await page.getByRole('combobox', { name: 'Source language' }).selectOption('spl');
  await page.getByRole('combobox', { name: 'Target language' }).selectOption('kql');
  await source.fill('search index=a | where NOT (x=1)');
  await expect(output).toHaveText('Source | where (not (isnull(x)) and not (x == 1))');
  expect(outbound).toEqual([]);
});


test('the reported bare KQL union converts locally to all four native filter targets', async ({ page }) => {
  const outbound: string[] = [];
  page.on('request', request => { if (!request.url().startsWith('http://127.0.0.1:4183')) outbound.push(request.url()); });
  await page.goto('/');
  await page.getByRole('combobox', { name: 'Source language' }).selectOption('kql');
  await page.getByRole('textbox', { name: 'Source query' }).fill('DeviceEvents\n| union Foo');
  const output = page.getByRole('textbox', { name: 'Translated query' });
  for (const target of ['sigma', 'eql', 'fql', 'leql']) {
    await page.getByRole('combobox', { name: 'Target language' }).selectOption(target);
    await expect(output).toContainText('YOUR_SOURCE_FIELD', { timeout: 20_000 });
    await expect(output).toContainText('YOUR_SOURCE_1');
    await expect(output).toContainText('YOUR_SOURCE_2');
    await expect(page.locator('#diagnostics')).toContainText('DeviceEvents');
    await expect(page.locator('#diagnostics')).toContainText('Foo');
    await expect(page.locator('#diagnostics')).toContainText('identical complete field schemas');
    await expect(page.getByRole('button', { name: 'Copy', exact: true })).toBeEnabled();
  }
  expect(outbound).toEqual([]);
});
