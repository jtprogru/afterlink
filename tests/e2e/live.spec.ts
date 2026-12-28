import type { Page } from '@playwright/test';
import { expect, fits, open, submit, test, upload } from './fixtures';

test.use({ live: true });

async function tick(page: Page, seconds = 5) {
  const next = page.waitForResponse(r => r.request().resourceType() === 'fetch', { timeout: 5000 });
  await page.clock.fastForward(seconds * 1000 + 100);
  const response = await next;
  await expect(page.locator('#sync')).not.toHaveAttribute('aria-busy', 'true');
  return response;
}

async function add(page: Page, n: number) {
  await open(page, '/');
  await page.locator('#add summary').click();
  await page.locator('#url').fill(`https://habr.com/ru/articles/${n}/`);
  await submit(page.locator('#add form button'));
}

test('Закрытие «Новой партии» не перехватывает фокус у «Продолжить»', async ({ page }) => {
  await page.clock.install();
  await add(page, 41);
  await open(page, '/processing?limit=1');
  await submit(page.locator('#start-batch button'));
  const control = page.locator('#control-1');
  await submit(control);
  await expect(control).toHaveAccessibleName('Продолжить');
  await page.locator('#summary-1').press('Enter');
  const trigger = page.locator('#new-batch');
  const dialog = page.getByRole('dialog', { name: 'Новая партия' });
  await trigger.press('Enter');
  await page.locator('#limit').fill('123');
  await page.keyboard.press('Escape');
  await expect(page.locator('dialog')).toHaveCount(0);
  await expect(trigger).toBeFocused();
  await control.focus();
  await expect(control).toBeFocused();

  await trigger.press('Enter');
  await expect(dialog.locator('#limit')).toHaveValue('123');
  // Выбрать следующую цель в той же задаче, до отложенного события close.
  await control.evaluate(button => {
    document.querySelector('dialog')!.close();
    button.focus();
  });
  await expect(page.locator('dialog')).toHaveCount(0);
  await expect(control).toBeFocused();
});

test('ETag, интервалы, 503 и восстановление: не потерять черновик, фокус и раскрытую форму', async ({ page }) => {
  await page.clock.install();
  await open(page, '/');
  const interval = page.getByLabel('Автообновление');
  const notice = page.locator('#notice');
  const response = await tick(page);
  expect(response.status()).toBe(200);
  const tag = response.headers().etag;
  expect(tag).toBeTruthy();
  for (const seconds of [15, 30, 60]) {
    await interval.selectOption(String(seconds));
    const unchanged = await tick(page, seconds);
    expect(unchanged.status()).toBe(304);
    expect(unchanged.request().headers()['if-none-match']).toBe(tag);
  }
  await interval.selectOption('5');
  await page.locator('#add summary').click();
  const draft = page.locator('#url');
  const url = 'https://habr.com/ru/articles/99/';
  await draft.fill(url);
  const other = await page.context().newPage();
  await add(other, 89);
  await other.close();
  await page.route(page.url(), route => route.fulfill({ status: 503 }), { times: 1 });
  expect((await tick(page)).status()).toBe(503);
  await expect(notice).toContainText('Не удалось обновить');
  await expect(page.locator('#count-total')).toHaveText('0');
  await expect(draft).toBeFocused();
  const updated = await tick(page);
  expect(updated.status()).toBe(200);
  expect(updated.headers().etag).not.toBe(tag);
  await expect(page.locator('#count-total')).toHaveText('1');
  await expect(notice).not.toContainText('Не удалось обновить');
  await expect(page.locator('#add')).toHaveAttribute('open', '');
  await expect(draft).toHaveValue(url);
  await expect(draft).toBeFocused();
  await page.keyboard.press('Escape');
  await interval.selectOption('0');
  await open(page, '/catalog');
  await expect(interval).toHaveValue('0');
  let requests = 0;
  page.on('request', r => { if (r.resourceType() === 'fetch') requests++; });
  await page.clock.fastForward(61_000);
  expect(requests).toBe(0);
  await interval.selectOption('5');
  await page.evaluate(() => {
    Object.defineProperty(document, 'hidden', { value: true, configurable: true });
    document.dispatchEvent(new Event('visibilitychange'));
  });
  await page.clock.fastForward(61_000);
  expect(requests).toBe(0);
  const resumed = page.waitForResponse(r => r.request().resourceType() === 'fetch');
  await page.evaluate(() => {
    Reflect.deleteProperty(document, 'hidden');
    document.dispatchEvent(new Event('visibilitychange'));
  });
  expect((await resumed).status()).toBe(200);
});

test('Обновление подсказок сайтов сохраняет ввод и фокус в фильтрах', async ({ page }) => {
  await page.clock.install();
  await open(page, '/catalog');
  await page.locator('#filters-more summary').press('Enter');
  const dialog = page.getByRole('dialog', { name: 'Фильтры' });
  const input = dialog.getByLabel('Сайт');
  await input.fill('habr');
  const scroll = await dialog.evaluate(el => el.scrollTop);
  const other = await page.context().newPage();
  await add(other, 89);
  await other.close();
  expect((await tick(page)).status()).toBe(200);
  await expect(dialog.locator('#sites option')).toHaveAttribute('value', 'habr.com');
  await expect(input).toHaveValue('habr');
  await expect(input).toBeFocused();
  expect(await dialog.evaluate(el => el.scrollTop)).toBe(scroll);
});

test.describe('Динамические области', () => {
  test.use({ library: 'corpus', live: false });
  test('Прогресс, история и повторы обновляются без потери фокуса, правок и подтверждения', async ({ page }) => {
    await page.clock.install();
    const editor = await page.context().newPage();
    await add(editor, 90);
    await upload(editor, '<article data-article-id="90"><h1>Готовая копия</h1><div id="post-content-body">Результат</div></article>');
    await add(editor, 91);
    await open(page, '/processing?period=10&zone=UTC&cap=2');
    const expected = page.locator('#start-batch [name=expected]');
    const confirmation = await expected.inputValue();
    await expect(page.locator('#activity')).toContainText('HTTP 429: сайт ограничил запросы');
    await page.locator('#summary-23').click();
    await page.locator('#retry-summary').click();
    await page.locator('#retry-12').check();
    await page.locator('#zone').selectOption('Europe/Berlin');
    await page.locator('#job-23').focus();
    await add(editor, 92);
    await editor.close();
    // Второе добавление переключило ответ истории: задание №23 выполнено.
    expect((await tick(page)).status()).toBe(200);
    await expect(page.locator('#batch-23 progress')).toHaveAttribute('value', '1');
    await expect(page.locator('#details-23')).toHaveAttribute('open', '');
    await expect(page.locator('#job-23')).toHaveText('Готовая копия');
    await expect(page.locator('#job-23')).toBeFocused();
    await expect(page.locator('#retry-12')).toBeChecked();
    await expect(page.locator('#zone')).toHaveValue('Europe/Berlin');
    await expect(page.locator('#enable')).toBeHidden();
    await expect(page.locator('#recheck')).toBeVisible();
    await expect(expected).toHaveValue(confirmation);
    await expect(page.locator('#start-batch [name=limit]')).toHaveValue('1');
    const announcement = page.locator('#activity [data-announce]');
    await expect(announcement).toContainText('HTTP 429');
    await expect(announcement).not.toContainText('ещё');
    const previous = await announcement.textContent();
    await page.locator('#new-batch').click();
    await page.locator('#limit').fill('2');
    // Force a new 200 even if the server clock is still in the same second.
    await page.route(page.url(), route => route.continue({ headers: { ...route.request().headers(), 'if-none-match': '' } }), { times: 1 });
    const announcements = await page.locator('#notice').evaluateHandle(el => {
      const updates: string[] = [];
      new MutationObserver(() => updates.push(el.textContent ?? '')).observe(el, { childList: true, subtree: true, characterData: true });
      return updates;
    });
    expect((await tick(page)).status()).toBe(200);
    await expect(announcement).toHaveText(previous!);
    expect(await announcements.jsonValue()).toEqual([]);
    await expect(page.locator('#limit')).toBeFocused();
    await expect(page.locator('#limit')).toHaveValue('2');
    await expect(page.locator('#recalculate')).toBeVisible();
    await expect(page.locator('#start-batch')).toBeHidden();
    await page.getByRole('button', { name: 'Рассчитать' }).click();
    await expect(page.locator('#start-batch [name=limit]')).toHaveValue('2');
    await fits(page);
  });
});
