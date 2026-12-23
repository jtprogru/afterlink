import { createHash } from 'node:crypto';
import { expect, fits, open, test } from './fixtures';

const item = '/articles/' + createHash('sha256').update('habr.com:1').digest('hex');

test.describe('Обзор', () => {
  test.use({ library: 'large' });
  test('5 000 статей: компактная сводка и обновление', async ({ page, javaScriptEnabled }) => {
    const response = await open(page, '/');
    expect((await response.body()).length).toBeLessThan(50_000);
    if (javaScriptEnabled) {
      await page.locator('#sync').click();
      await expect(page.locator('#notice')).toContainText('обновлены');
      await expect(page.locator('#sync')).not.toHaveAttribute('aria-busy', 'true');
    } else await page.getByRole('link', { name: 'Обновить сейчас' }).click();
    await expect(page.locator('#count-total')).toHaveText('5000');
    await expect(page.locator('#authors .rank')).toHaveCount(5);
    await fits(page);
  });
});

test.describe('Локальные страницы', () => {
  test.use({ library: 'corpus' });
  test('Общая шапка, темы и масштаб 200% на 320/768/1280/1440 px', async ({ app, page }) => {
    app.run('search', 'rebuild');
    const sections = ['Обзор', 'Каталог', 'Источники', 'Обработка'];
    const nav = page.getByRole('navigation', { name: 'Разделы' });
    const paths = new Map([
      ['/', 0], ['/catalog', 1], ['/sources', 2], ['/inbox', 2], ['/processing', 3],
      ['/search?q=CI%2FCD', 1], [item, 1], [item + '/read', 1], ['/collection?first=' + item.split('/').pop(), 0],
    ]);
    for (const [path, index] of paths) {
      await open(page, path);
      await expect(page.locator('h1')).toHaveCount(1);
      await expect(nav.getByRole('link')).toHaveText(sections);
      await expect(nav.locator('[aria-current=page]')).toHaveText(sections[index]);
      await expect(page.getByRole('link', { name: 'Afterlink' })).toHaveAttribute('href', '/');
      await expect(page.locator('html')).toHaveAttribute('data-theme', 'auto');
      await page.locator('details').evaluateAll(nodes => nodes.forEach(node => node.setAttribute('open', '')));
      for (const width of [320, 768, 1280, 1440]) {
        await page.setViewportSize({ width, height: 900 });
        for (const colorScheme of ['light', 'dark'] as const) {
          await page.emulateMedia({ colorScheme });
          for (const size of ['100%', '200%']) {
            await page.evaluate(value => document.documentElement.style.fontSize = value, size);
            await fits(page);
          }
        }
        for (const link of await nav.getByRole('link').all()) await expect(link).toBeInViewport({ ratio: 1 });
      }
    }
  });

  test('Явная тема сохраняется и возвращается к системной; чтение не требует скриптов', async ({ page }) => {
    await page.emulateMedia({ colorScheme: 'dark' });
    await open(page, item + '/read');
    const toggle = page.locator('#theme button');
    await expect(toggle).toHaveAccessibleName(/системная/);
    const root = page.locator('html');
    const dark = await root.evaluate(el => getComputedStyle(el).backgroundColor);
    for (const mode of ['light', 'dark', 'auto']) {
      await toggle.press('Enter');
      await expect(page).toHaveURL(item + '/read');
      await expect(page.locator('html')).toHaveAttribute('data-theme', mode);
      await expect(toggle.locator('svg:visible')).toHaveCount(1);
      await page.reload();
      await expect(page.locator('html')).toHaveAttribute('data-theme', mode);
      if (mode === 'light') await expect(root).not.toHaveCSS('background-color', dark);
      else await expect(root).toHaveCSS('background-color', dark);
    }
    await expect(page.locator('script, [data-live], iframe, [onclick], [srcset]')).toHaveCount(0);
    const image = page.getByAltText('Схема');
    await expect(image).toHaveAttribute('src', new RegExp(`^${item}/assets/`));
    await expect(image).toHaveJSProperty('naturalWidth', 1);
    for (const element of ['pre', 'table']) {
      const area = page.locator('.prose ' + element);
      await area.focus();
      await expect(area).toBeFocused();
      await page.keyboard.press('ArrowRight');
      await expect(area).not.toHaveJSProperty('scrollLeft', 0);
    }
    await fits(page);
  });
});
