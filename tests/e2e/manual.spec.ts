import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import type { Locator, Page } from '@playwright/test';
import { expect, fits, open, submit, test, upload } from './fixtures';

const card = '/articles/a23f9f9bad78e2ac1d59ee8a98e38c532b4811b7a6df73296e6944621bb22a52';
const original = 'https://habr.com/ru/articles/42/';
const raw = readFileSync(join(__dirname, '../smoke/testdata/article42.html'), 'utf8');

async function download(link: Locator) {
  const saved = link.page().waitForEvent('download');
  await link.click();
  return readFileSync(await (await saved).path(), 'utf8');
}

async function search(page: Page) {
  await open(page, '/search');
  const form = page.locator('form[action="/search"]');
  const input = form.locator('[name=q]');
  await expect(input).toHaveAccessibleName(/.+/);
  await input.fill('"свежесть данных"');
  await form.getByRole('button', { name: 'Найти' }).press('Enter');
  const result = page.locator('article');
  await expect(result).toHaveCount(1);
  await expect(result).toContainText('Пример');
  await expect(result).toContainText('Проверка');
  await expect(result.locator('mark').first()).toContainText('свежесть');
  return result;
}

test('Общий адрес: пояснение до сохранения, одна карточка без загрузки', async ({ page }) => {
  const url = 'https://notes.example/posts/' + 'storage'.repeat(40);
  let card = '';
  for (const raw of [url + '#backup', url]) {
    await open(page, '/');
    await page.locator('summary').filter({ hasText: 'Добавить статью' }).press('Enter');
    const form = page.locator('form[action="/articles"]');
    const input = form.getByLabel('Ссылка на статью');
    await expect(input).toHaveAccessibleDescription(/извлечь текст.*расписании.*следующая партия/);
    await input.fill(raw);
    await fits(page);
    await submit(form.getByRole('button'));
    await expect(page.locator('#article')).toContainText('Ожидает');
    await expect(page.locator('#article')).not.toContainText('В очереди');
    if (card) await expect(page).toHaveURL(card);
    card = page.url();
  }
});

test('Пустая установка → ссылка, дубль, ручная копия, поиск и история после перезапуска', async ({ app, page }) => {
  for (const path of ['/', '/catalog', '/processing', '/sources', '/inbox', '/search']) {
    await open(page, path);
    await expect(page.locator('a[href^="/imports"], input[type=file], a[href^="/articles/"]')).toHaveCount(0);
    await fits(page);
  }
  await open(page, '/imports', 404);
  await open(page, '/imports/history', 404);
  await open(page, '/');
  await expect(page.locator('aside a[href="/inbox"]')).toBeVisible();
  await expect(page.locator('aside a[href="/sources"]')).toBeVisible();
  await expect(page.locator('aside a[href="/search"]')).toBeVisible();
  await page.keyboard.press('Tab');
  const skip = page.locator('a:focus-visible');
  await expect(skip).toHaveAttribute('href', /^#/);
  await expect(skip).not.toHaveCSS('outline-style', 'none');
  await page.keyboard.press('Enter');

  const add = page.locator('form[action="/articles"]');
  const field = add.locator('[name=url]');
  await page.locator('summary').filter({ hasText: 'Добавить статью' }).press('Enter');
  await expect(field).toHaveAccessibleName(/Ссылка/);
  const invalid = 'https://unsupported.invalid/' + 'word'.repeat(90);
  await field.fill(invalid);
  await submit(add.getByRole('button'), 422);
  await expect(field).toHaveValue(invalid);
  await fits(page);
  for (const url of [original, 'https://habr.com/en/companies/acme/articles/00042?ref=test#section']) {
    if (url !== original) {
      await open(page, '/');
      await page.locator('summary').filter({ hasText: 'Добавить статью' }).press('Enter');
    }
    await field.fill(url);
    const response = await submit(add.getByRole('button'));
    expect(response.headers().location).toBe(card);
    await expect(page).toHaveURL(card);
    await expect(page.locator(`a[href="${original}"]`).first()).toBeVisible();
    await expect(page.locator('#article')).not.toContainText('В очереди');
  }
  await expect(page.locator('body')).toContainText('Уже в библиотеке');
  const previous = await page.locator('[name=csrf]').first().inputValue();
  await open(page, '/articles/42', 404);
  await app.restart();
  await open(page, card);
  await expect(page.locator('[name=csrf]').first()).not.toHaveValue(previous);
  await upload(page, raw);
  await app.restart();
  await open(page, card);
  await expect(page.locator('#article')).toContainText('Сохранена · Из браузера');
  await expect(page.locator('#article')).toContainText('Попыток HTTP: 0');
  await expect(page.locator('#article')).toContainText('Нет данных о проверке');
  await page.locator('#read').click();
  await expect(page.locator('.prose')).toContainText('свежесть данных');
  await expect(page.locator('pre code')).toContainText('const limit = 42');
  await expect(page.locator('[data-live],script')).toHaveCount(0);

  const result = await search(page);
  const block = result.getByRole('link', { name: 'Проверить фрагмент' });
  const reader = await result.getByRole('link', { name: 'Читать локально' }).getAttribute('href');
  expect(reader).toContain('snapshot_id=');
  await block.click();
  const first = page.url();
  await expect(page.locator('main')).toContainText('свежесть данных');
  await page.getByRole('link', { name: 'К результатам' }).click();
  await expect(result).toHaveCount(1);
  await open(page, card);
  const markdown = page.locator('#history a[href$="/files/md"]');
  await expect(markdown).toHaveCount(1);
  await submit(page.locator('#rebuild'));
  await expect.poll(async () => {
    await page.reload();
    return markdown.count();
  }).toBe(2);
  await app.restart();
  await open(page, first, 409);
  await open(page, reader!, 409);
  await search(page);
  const second = await block.getAttribute('href');
  await open(page, card);
  await upload(page, raw.replace('Пример</h1>', 'Редакция</h1>').replace('свежесть данных', 'новую версию'));
  await expect(page.locator('h1')).toContainText('Редакция');
  await open(page, second!, 409);
  await open(page, '/search?q=' + encodeURIComponent('"свежесть данных"'));
  await expect(page.locator('article mark')).toHaveCount(0);
  await open(page, card);
  await expect(page.locator('h1')).toContainText('Редакция');
  const history = page.locator('#history');
  expect(await download(markdown.last())).toContain('свежесть данных');
  const prefix = (await markdown.last().getAttribute('href'))!.split('/files/')[0];
  expect(await download(history.locator(`a[href="${prefix}/files/html"]`))).toBe(raw);
  await history.locator(`a[href^="${prefix}/read"]`).click();
  await expect(page.locator('.prose')).toContainText('свежесть данных');
  await expect(page.locator('h1')).toContainText('Пример');
});
