import { defineConfig } from '@playwright/test';

export default defineConfig({
  testDir: './tests/production',
  outputDir: './test-results/production',
  use: { baseURL: 'http://127.0.0.1:4186', trace: 'retain-on-failure' },
  webServer: { command: 'node scripts/serve-test.mjs', url: 'http://127.0.0.1:4186/query-converter/', reuseExistingServer: false },
});
