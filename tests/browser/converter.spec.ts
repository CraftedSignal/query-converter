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

async function outputDocument(page: Page): Promise<string> {
  return page.evaluate(async () => {
    const path = '/node_modules/.vite/deps/@codemirror_view.js';
    const { EditorView } = await import(/* @vite-ignore */ path);
    const content = document.querySelector('#output')!.shadowRoot!.querySelector('.cm-content');
    return EditorView.findFromDOM(content).state.doc.toString();
  });
}

// A query the engine translates only in part, which is what can be reported.
const REPORTABLE = 'Events | extend a=ABS(1)';

test('live conversion is local and incomplete input cannot be reported or copied', async ({ page }) => {
  const outbound: string[] = [];
  page.on('request', request => { if (!request.url().startsWith('http://127.0.0.1:4183')) outbound.push(request.url()); });
  await page.goto('/');
  await expect(page.getByRole('button', { name: 'Copy', exact: true })).toBeDisabled();
  await page.getByRole('textbox', { name: 'Source query' }).fill('DeviceEvents | where foo == 1');
  await expect.poll(() => outputDocument(page), { timeout: 20_000 }).toBe('```DATA SOURCE (kql): replace the placeholder with your data source.\n> DeviceEvents```\nsearch index=YOUR_INDEX foo=1');
  await expect(page.locator('#diagnostics')).toContainText('YOUR_INDEX');
  await expect(page.locator('#carried')).toContainText('DeviceEvents');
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
  await page.getByRole('textbox', { name: 'Source query' }).fill(REPORTABLE);
  await page.getByRole('button', { name: 'Report issue', exact: true }).click();
  await expect(page.locator('#report-preview')).toHaveText(REPORTABLE);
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
  await page.getByRole('textbox', { name: 'Source query' }).fill(REPORTABLE);
  await page.getByRole('button', { name: 'Report issue', exact: true }).click();
  await page.getByRole('checkbox').check();
  await page.getByRole('button', { name: 'Send report', exact: true }).click();
  await expect(page.locator('#report-message')).toContainText('Thank you');
  expect(received).toHaveLength(1);
  expect(received[0]).toMatchObject({ query: REPORTABLE, consent: true, completed: true });
  await expect(page.locator('iframe')).toHaveCount(0);
});

test('editor and footer fit on a small screen', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto('/');
  await expect(page.getByRole('textbox', { name: 'Source query' })).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
  await page.getByRole('textbox', { name: 'Source query' }).fill('DeviceEvents | where foo >= 1.5');
  await expect.poll(() => outputDocument(page), { timeout: 60_000 }).toBe('```DATA SOURCE (kql): replace the placeholder with your data source.\n> DeviceEvents```\nsearch index=YOUR_INDEX foo>=1.5');
  await expect(page.locator('#diagnostics')).toContainText('YOUR_INDEX');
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
      await page.getByRole('textbox', { name: 'Source query' }).fill(REPORTABLE);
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
  await expect.poll(() => outputDocument(page), { timeout: 60_000 }).toBe('```DATA SOURCE (kql): replace the placeholder with your data source.\n> Events```\nsearch index=YOUR_INDEX a=1 b=2');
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
  await expect.poll(() => outputDocument(page), { timeout: 60_000 }).toBe('// DATA SOURCE (spl): replace the placeholder with your data source.\n// > index=security\nSource\n| where isnotempty(user) and user !startswith "Ali"');
  await source.fill('search index=security | sort 0 score desc');
  await expect.poll(() => outputDocument(page), { timeout: 60_000 }).toBe('// DATA SOURCE (spl): replace the placeholder with your data source.\n// > index=security\nSource\n| sort by score desc');
  await expect(page.locator('#diagnostics')).toContainText('Source');
  await expect(page.locator('#carried')).toContainText('index=security');
});

test('multi-source queries preserve repeated filters, sort keys and row limits locally', async ({ page }) => {
  const outbound: string[] = [];
  page.on('request', request => { if (!request.url().startsWith('http://127.0.0.1:4183')) outbound.push(request.url()); });
  await page.goto('/');
  const source = page.getByRole('textbox', { name: 'Source query' });
  await source.fill('union SecurityEvent, DeviceEvents | where score > 1 | where score < 3 | sort by timestamp asc, record_id asc | take 7');
  await expect.poll(() => outputDocument(page), { timeout: 20_000 }).toBe('```DATA SOURCE (kql, index=YOUR_INDEX_1): replace the placeholder with your data source.\n> SecurityEvent```\n```DATA SOURCE (kql, index=YOUR_INDEX_2): replace the placeholder with your data source.\n> DeviceEvents```\n| union [search index=YOUR_INDEX_1] [search index=YOUR_INDEX_2]\n| where score > 1\n| where score < 3\n| eval sort_key=if(isnull(timestamp), 0, 1)\n| eval sort_key_3=if(isnull(record_id), 0, 1)\n| sort 0 sort_key, timestamp, sort_key_3, record_id\n| fields - sort_key sort_key_3\n| head 7');
  await expect(page.locator('#diagnostics')).toContainText('YOUR_INDEX');
  await expect(page.locator('#carried')).toContainText('SecurityEvent');
  await expect(page.locator('#carried')).toContainText('DeviceEvents');
  await expect(page.getByRole('button', { name: 'Copy', exact: true })).toBeEnabled();
  await source.fill('union kind=inner SecurityEvent, DeviceEvents | where score > 1');
  await expect(page.locator('#status')).toHaveText('Partly translated');
  await expect(page.locator('#grade')).toHaveText('1 part kept as text');
  await expect.poll(() => outputDocument(page), { timeout: 60_000 }).toBe('```PARTIAL TRANSLATION: 1 part is not translated (union). Each is kept below in a NOT TRANSLATED comment at its place.```\n```NOT TRANSLATED (kql, not-mapped, union): no translation rule for this step yet.\n> union kind=inner SecurityEvent, DeviceEvents```\nsearch index=YOUR_INDEX score>1');
  await expect(page.locator('#carried-lossy pre')).toHaveText('union kind=inner SecurityEvent, DeviceEvents');
  await expect(page.getByRole('button', { name: 'Copy', exact: true })).toBeEnabled();
  expect(outbound).toEqual([]);
});

test('nullable inequality and negation keep their source selection policy locally', async ({ page }) => {
  const outbound: string[] = [];
  page.on('request', request => { if (!request.url().startsWith('http://127.0.0.1:4183')) outbound.push(request.url()); });
  await page.goto('/');
  const source = page.getByRole('textbox', { name: 'Source query' });
  const output = page.getByRole('textbox', { name: 'Translated query' });
  await source.fill('T | where isnull(x) and x != 1');
  await expect.poll(() => outputDocument(page), { timeout: 60_000 }).toBe('```DATA SOURCE (kql): replace the placeholder with your data source.\n> T```\nsearch index=YOUR_INDEX NOT x=* NOT x=1');
  await page.getByRole('combobox', { name: 'Source language' }).selectOption('spl');
  await page.getByRole('combobox', { name: 'Target language' }).selectOption('kql');
  await source.fill('search index=a | where NOT (x=1)');
  await expect.poll(() => outputDocument(page), { timeout: 60_000 }).toBe('// DATA SOURCE (spl): replace the placeholder with your data source.\n// > index=a\nSource\n| where isnotempty(x) and x != 1');
  expect(outbound).toEqual([]);
});


test('the reported bare KQL union is kept as text for all four filter targets', async ({ page }) => {
  const outbound: string[] = [];
  page.on('request', request => { if (!request.url().startsWith('http://127.0.0.1:4183')) outbound.push(request.url()); });
  await page.goto('/');
  await page.getByRole('combobox', { name: 'Source language' }).selectOption('kql');
  await page.getByRole('textbox', { name: 'Source query' }).fill('DeviceEvents\n| union Foo');
  for (const target of ['sigma', 'eql', 'fql', 'leql']) {
    await page.getByRole('combobox', { name: 'Target language' }).selectOption(target);
    await expect(page.locator('#status')).toHaveText('Not translated', { timeout: 20_000 });
    await expect(page.locator('#grade')).toHaveText('1 part kept as text');
    await expect(page.locator('#carried-lossy pre')).toHaveText('union Foo');
    await expect(page.locator('#carried')).toContainText('DeviceEvents');
    await expect(page.locator('#diagnostics')).toContainText('Nothing of this query can be written in the target language');
    await expect(page.getByRole('button', { name: 'Copy', exact: true })).toBeDisabled();
    if (target === 'fql' || target === 'leql') {
      await expect(page.locator('#beside')).toBeVisible();
      await expect(page.locator('#beside pre')).toContainText('NOT TRANSLATED');
      await expect(page.locator('#beside pre')).toContainText('union Foo');
    } else {
      await expect(page.locator('#beside')).toBeHidden();
    }
  }
  expect(outbound).toEqual([]);
});
