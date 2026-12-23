import { defineConfig, devices } from '@playwright/test';
import { existsSync } from 'node:fs';

const localChrome = '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome';

export default defineConfig({
  testDir: './tests/browser',
  outputDir: './test-results/browser',
  fullyParallel: true,
  workers: 2,
  forbidOnly: !!process.env.CI,
  retries: 0,
  use: { baseURL: 'http://127.0.0.1:4183', trace: 'retain-on-failure', launchOptions: existsSync(localChrome) ? { executablePath: localChrome } : {} },
  projects: [{ name: 'chromium', use: { ...devices['Desktop Chrome'] } }],
  webServer: {
    command: 'npm run dev -- --port 4183 --strictPort',
    url: 'http://127.0.0.1:4183',
    reuseExistingServer: false,
    env: { VITE_REPORT_ENDPOINT: 'https://reports.example.test/v1/reports', VITE_BOT_SITE_KEY: 'testsitekey_for_browser_tests_only_000001' },
  },
});
