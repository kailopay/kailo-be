import 'dotenv/config';
import { defineConfig } from '@playwright/test';

const baseURL = process.env.API_BASE_URL ?? 'http://localhost:8080';

export default defineConfig({
  testDir: './tests',
  // The suite shares one database, so keep specs serial by default.
  fullyParallel: false,
  workers: 1,
  timeout: 30_000,
  expect: {
    timeout: 10_000,
  },
  reporter: [
    ['list'],
    ['html', { open: 'never', outputFolder: 'playwright-report' }],
  ],
  globalSetup: './tests/global-setup.ts',
  globalTeardown: './tests/global-teardown.ts',
  use: {
    baseURL,
    extraHTTPHeaders: {
      Accept: 'application/json',
    },
  },
  // Request-only: no browser project and no browser download required.
  projects: [
    {
      name: 'api',
      testMatch: /.*\.spec\.ts$/,
    },
  ],
});
