import { test as base, expect, type Locator, type Page } from '@playwright/test';
import { resolve } from 'node:path';
import { startAPI } from './api.mjs';

type App = {
  origin: string;
  restart: () => Promise<void>;
};

export const test = base.extend<{ library: 'empty' | 'corpus' | 'large' | 'subscriptions'; live: boolean; app: App }>({
  library: ['empty', { option: true }],
  live: [false, { option: true }],
  app: async ({ library, live }, use) => {
    const api = await startAPI(resolve(__dirname, '../../dist/embedded-demo'), live ? `live-${library}` : library);
    try {
      const health = await fetch(api.origin + '/healthz', { redirect: 'error' });
      expect(health.status).toBe(200);
      await use(api);
    } finally { await api.close(); }
  },
  baseURL: async ({ app }, use) => use(app.origin),
  context: async ({ context, app }, use) => {
    const errors: string[] = [];
    context.on('request', request => {
      if (new URL(request.url()).origin !== app.origin) errors.push(request.url());
    });
    context.on('weberror', error => errors.push(error.error().message));
    context.on('console', message => {
      if (message.type() === 'error' && message.text().includes('Content Security Policy')) errors.push(message.text());
    });
    await context.route('**/*', route => new URL(route.request().url()).origin === app.origin
      ? route.continue() : route.abort());
    await context.routeWebSocket('**/*', socket => {
      errors.push(socket.url());
      socket.close();
    });
    await use(context);
    expect(errors).toEqual([]);
  },
});

export { expect };

export async function open(page: Page, path: string, status = 200) {
  const response = await page.goto(path);
  expect(response?.status(), path).toBe(status);
  return response!;
}

export async function submit(button: Locator, status = 303) {
  const page = button.page();
  const post = page.waitForResponse(r => r.request().method() === 'POST');
  await button.press('Enter');
  const response = await post;
  expect(response.status(), response.url()).toBe(status);
  await page.waitForLoadState();
  return response;
}

export async function fits(page: Page) {
  expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), page.url()).toBeLessThanOrEqual(0);
}

export async function upload(page: Page, html: string) {
  await page.locator('summary').filter({ hasText: 'Загрузить HTML из браузера' }).click();
  await page.locator('#html-file').setInputFiles({ name: 'article.html', mimeType: 'text/html', buffer: Buffer.from(html) });
  await submit(page.getByRole('button', { name: 'Обновить из файла' }));
  await expect(page.locator('#article')).toContainText('Сохранена · Из браузера');
  await expect(page.locator('#article')).not.toContainText('В очереди');
}
