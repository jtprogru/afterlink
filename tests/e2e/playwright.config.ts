import { defineConfig } from '@playwright/test';

export default defineConfig({
  testMatch: '**/*.spec.ts',
  outputDir: '../../test-results/e2e',
  reporter: 'list',
  workers: 2,
  timeout: 60_000,
  use: {
    browserName: 'chromium',
    serviceWorkers: 'block',
    screenshot: 'only-on-failure',
    actionTimeout: 5_000,
    launchOptions: {
      // Also block redirects (Playwright only routes the first URL in a chain).
      args: ['--proxy-server=http://127.0.0.1:1', '--proxy-bypass-list=127.0.0.1',
             '--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1'],
    },
  },
  projects: [
    { name: 'без JS', testIgnore: '**/live.spec.ts', use: { javaScriptEnabled: false, viewport: { width: 320, height: 800 } } },
    { name: 'с JS', use: { javaScriptEnabled: true, viewport: { width: 1280, height: 800 } } },
  ],
});
