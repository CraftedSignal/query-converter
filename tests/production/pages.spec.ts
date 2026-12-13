import { test, expect } from '@playwright/test';

test('production Pages path, strict CSP and compressed WASM work without automatic uploads', async ({ page }) => {
  const errors: string[] = [], outside: string[] = [];
  page.on('pageerror', error => errors.push(error.message));
  page.on('request', request => { if (!request.url().startsWith('http://127.0.0.1:4186/')) outside.push(request.url()); });
  await page.goto('/query-converter/');
  await page.getByRole('button', { name: 'Try an example' }).click();
  await expect(page.getByRole('textbox', { name: 'Translated query' })).toHaveValue(/4625/, { timeout: 20_000 });
  await page.getByRole('textbox', { name: 'Source query' }).fill('YourTable | where EventID > 4625');
  await expect(page.locator('#status')).toHaveText('Unsupported');
  if (await page.getByRole('button', { name: 'Report issue', exact: true }).isDisabled()) {
    await expect(page.locator('#report-unavailable')).toBeVisible();
  }
  expect(errors).toEqual([]);
  expect(outside).toEqual([]);
});
