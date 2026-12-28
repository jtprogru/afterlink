import { expect } from '@playwright/test';
import { demo } from '../../frontend/demo.mjs';

export async function checkIntake(browser, width, colorScheme) {
  const app = await demo({ library: 'intake' });
  try {
    const page = await browser.newPage({ baseURL: app.origin, colorScheme, viewport: { width, height: 800 }, serviceWorkers: 'block' });
    page.setDefaultTimeout(7500);
    const posts = [];
    page.on('request', r => {
      expect(new URL(r.url()).origin).toBe(app.origin);
      if (r.method() === 'POST') posts.push(new URL(r.url()).pathname);
    });
    await page.goto('/');
    let target;
    for (const message of ['', 'Уже в библиотеке']) {
      await page.getByRole('button', { name: 'Добавить статью', exact: true }).press('Enter');
      const dialog = page.getByRole('dialog', { name: 'Добавить статью' });
      const input = dialog.getByLabel('Ссылка на статью');
      await input.fill('https://habr.com/ru/articles/42/');
      const saved = page.waitForResponse(r => r.url() === app.origin + '/api/ui/v1/articles' && r.request().method() === 'POST');
      await input.press('Enter');
      const response = await saved;
      expect(response.status()).toBe(200);
      const body = await response.json();
      target ??= body.target;
      expect(target).toMatch(/^\/articles\/[0-9a-f]{64}$/);
      expect(body).toEqual({ target, message });
      await expect(dialog).toBeHidden();
      await expect(page).toHaveURL(app.origin + target);
      await expect(page.locator('#article')).toBeVisible();
      if (message) await expect(page.getByRole('status')).toContainText(message);
    }
    await page.reload();
    await expect(page.locator('#article')).toBeVisible();
    expect(posts).toEqual(['/api/ui/v1/articles', '/api/ui/v1/articles']);
    await page.close();
  } finally {
    await app.close();
  }
}
