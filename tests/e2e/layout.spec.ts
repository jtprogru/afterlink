import { createHash } from 'node:crypto';
import { expect, fits, open, test } from './fixtures';
import { checkTopbar } from './shared-topbar.mjs';

const item = '/articles/' + createHash('sha256').update('habr.com:1').digest('hex');

test.describe('Обзор', () => {
  test.use({ library: 'large', live: true });
  test('5 000 статей: компактная сводка и обновление', async ({ page, javaScriptEnabled }) => {
    const response = await open(page, '/');
    expect((await response.body()).length).toBeLessThan(50_000);
    if (javaScriptEnabled) {
      await page.locator('#sync').click();
      await expect(page.locator('#notice')).toContainText('обновлены');
      await expect(page.locator('#sync')).not.toHaveAttribute('aria-busy', 'true');
    } else await page.getByRole('link', { name: 'Обновить сейчас' }).click();
    await expect(page.locator('#count-total')).toHaveText('5000');
    await expect(page.locator('#authors, #dashboard-groups, #dashboard a[href*="author"]')).toHaveCount(0);
    await expect(page.getByText('Другие группировки')).toHaveCount(0);
    await fits(page);
  });
});

test.describe('Узкая шапка', () => {
  test.use({ library: 'corpus', hasTouch: true, viewport: { width: 320, height: 400 } });
  test('Свёрнутое меню с JS или открытая форма в потоке без JS', async ({ page, javaScriptEnabled }) => {
    await open(page, '/catalog');
    if (javaScriptEnabled) {
      await page.locator('[aria-controls="sidebar"]').tap();
      await expect(page.locator('aside')).toBeHidden();
      await expect(page.locator('#add')).not.toHaveAttribute('open');
    } else {
      await expect(page.locator('aside')).toBeVisible();
      await page.locator('#add summary').press('Enter');
      await expect(page.locator('#url')).toBeVisible();
    }
    await page.locator('.global input').fill('Длинный запрос '.repeat(30));
    for (const colorScheme of ['light', 'dark'] as const) {
      await page.emulateMedia({ colorScheme });
      if (javaScriptEnabled) await checkTopbar(page);
      else {
        const bottom = await page.locator('#add form').evaluate(el => el.getBoundingClientRect().bottom);
        expect(bottom).toBeLessThanOrEqual(await page.locator('main').evaluate(el => el.getBoundingClientRect().top));
      }
      await fits(page);
    }
  });
});

test.describe('Локальные страницы', () => {
  test.use({ library: 'corpus' });
  test('Общая шапка, темы и масштаб 200% на 320/768/1280/1440 px', async ({ page }) => {
    const sections = ['Обзор', 'Каталог', 'Подборка', 'По тексту', 'Найдено', 'Подписки', 'Обработка'];
    const nav = page.getByRole('navigation', { name: 'Разделы' });
    const paths = new Map([
      ['/', 0], ['/catalog', 1], ['/sources', 5], ['/sources?kind=section', 5], ['/inbox', 4], ['/processing', 6],
      ['/search?q=CI%2FCD', 3], [item, 1], [item + '/read', 1], ['/collection?first=' + item.split('/').pop(), 2],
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
        for (const link of await nav.getByRole('link').all()) {
          await link.evaluate(el => el.scrollIntoView({ block: 'center' }));
          await expect(link).toBeInViewport({ ratio: 1 });
        }
      }
    }
  });

  test('Боковое меню, общий поиск, формы и вид каждого списка', async ({ page, javaScriptEnabled }) => {
    await open(page, '/collection');
    const search = page.locator('.global input');
    const nav = page.locator('aside');
    await expect(nav).toBeVisible();
    expect(await nav.locator('use').first().evaluate(el => el.getBoundingClientRect().width)).toBeGreaterThan(0);
    if (javaScriptEnabled) {
      await page.locator('[aria-controls="sidebar"]').click();
      await expect(nav).toBeHidden();
      await expect(page.getByRole('link', { name: 'Afterlink' }).locator('svg')).toBeInViewport();
      await page.keyboard.press('Control+k');
      await expect(search).toBeFocused();
    }
    await page.locator('#grid').check();
    await expect(page.locator('.listing .items')).toHaveCSS('display', 'grid');
    await search.fill('Проверка API');
    await search.press('Enter');
    await expect(page).toHaveURL(/\/catalog\?q=/);
    await expect(page.locator('#list')).toBeChecked();
    await page.locator('#add summary').press('Enter');
    await expect(page.locator('#url')).toBeVisible();
    if (javaScriptEnabled) {
      await expect(page.getByRole('dialog')).toBeVisible();
      await page.keyboard.press('Escape');
      await expect(page.locator('#add summary')).toBeFocused();
      await expect(nav).toBeHidden();
      await page.locator('[aria-controls="sidebar"]').click();
      await nav.getByRole('link', { name: 'Подборка' }).click();
      await expect(page.locator('#grid')).toBeChecked();
    }
    await fits(page);
  });

  test('Из меню карточки можно перейти к версии и изменить размер текста без скриптов', async ({ page }) => {
    await open(page, item);
    await page.locator('#article-more-title').press('Enter');
    await page.locator('#article-more a[href="#history"]').click();
    await expect(page).toHaveURL(/#history$/);
    await expect(page.getByRole('dialog')).toHaveCount(0);
    await page.locator('#compact').check();
    await expect(page.locator('#history .title').first()).toBeVisible();
    await page.locator('#history a[id^="read-"]').first().click();
    const size = () => page.locator('.prose').evaluate(el => parseFloat(getComputedStyle(el).fontSize));
    const normal = await size();
    await page.locator('#text-small').check();
    expect(await size()).toBeLessThan(normal);
    await page.locator('#text-large').check();
    expect(await size()).toBeGreaterThan(normal);
    await fits(page);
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
      const icon = mode === 'auto' ? 'monitor' : mode === 'dark' ? 'moon' : 'sun';
      await expect(toggle.locator('svg:visible use')).toHaveAttribute('href', `/static/assets/icons.svg#i-${icon}`);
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
