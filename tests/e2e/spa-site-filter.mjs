import { expect } from '@playwright/test';

// Один сценарий для встроенной формы (с JS и без него) и Vue.
export async function check(page) {
  const last = 'z'.repeat(60) + '.notes.example';
  const sites = [...Array.from({ length: 100 }, (_, i) => `notes-${i}.example`), last];
  const response = await page.request.post('/api/v1/articles', {
    headers: { 'Afterlink-Allow-Generic': '1' }, data: sites.map(site => `https://${site}/post`),
  });
  expect((await response.json()).added).toBe(101);
  const filters = page.locator('#filters-more > summary, button[aria-label="Фильтры"]');
  const input = page.getByLabel('Сайт', { exact: true });
  const options = page.locator('#sites option');
  for (const path of ['/catalog', '/search?q=API']) {
    await page.goto(path);
    await filters.press('Enter');
    await expect(input).toHaveAttribute('list', 'sites');
    await expect(options).toHaveCount(100);
    await expect(page.locator(`#sites option[value="${last}"]`)).toHaveCount(0);
    await input.fill(last);
    await page.locator('#filters-more').getByRole('button', { name: 'Применить', exact: true }).press('Enter');
    await expect(page).toHaveURL(new RegExp(`site=${last}`));
    if (path === '/catalog') {
      const items = page.locator('.catalog .item');
      await expect(items).toHaveCount(1);
      await expect(items).toContainText(last);
    } else await expect(page.locator('.listing .empty')).toContainText('совпадений на этой странице нет');
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1)).toBe(true);
    await filters.press('Enter');
    await expect(input).toHaveValue(last);
    await expect(options).toHaveCount(101);
    await expect(options.last()).toHaveAttribute('value', last);
  }
}
