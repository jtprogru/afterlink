import { expect, fits, open, submit, test } from './fixtures';

test('Расчёт, защита от устаревшей партии, пауза, продолжение и расписание без исполнителя', async ({ page, javaScriptEnabled }) => {
  for (const id of [41, 42]) {
    await open(page, '/');
    await page.locator('summary').filter({ hasText: 'Добавить статью' }).click();
    const form = page.locator('form[action="/articles"]');
    await form.locator('[name=url]').fill(`https://habr.com/ru/articles/${id}/`);
    await submit(form.getByRole('button'));
  }
  await open(page, '/processing?limit=1');
  const stale = await page.context().newPage();
  await open(stale, '/processing?limit=1');
  await expect(page.locator('main')).toContainText('В партию войдут: 1');
  const start = 'form:has([name=expected]) button';
  await submit(page.locator(start));
  await submit(stale.locator(start), 409);
  await stale.close();
  await expect(page.locator('#batches .batch')).toHaveCount(1);
  await expect(page.locator('#activity')).toContainText('Ограничений HTTP нет');
  for (const view of ['compact', 'grid', 'list']) {
    await page.locator(`.views [value=${view}]`).check();
    await expect(page.locator('#batch-1 > .badge')).toBeVisible();
    await fits(page);
  }
  await submit(page.locator('#control-1'));
  await expect(page.locator('#batch-1')).toContainText('На паузе');
  await submit(page.locator('#control-1'));
  await expect(page.locator('#batch-1')).toContainText('Активна');
  await submit(page.locator('#stop-1'));
  await expect(page.locator('#batch-1')).toContainText('Остановлена');
  await expect(page.locator('#activity')).not.toContainText('Ограничений HTTP нет');
  const filters = page.getByRole('navigation', { name: 'Фильтр по статусу' });
  await filters.getByRole('link', { name: /В очереди/ }).click();
  await expect(page.locator('#batches')).toContainText('Нет заданий с таким статусом');
  await filters.getByRole('link', { name: /Отменено/ }).click();
  await expect(filters.locator('[aria-current]')).toContainText('Отменено');
  await expect(page.locator('#batch-1')).toBeVisible();
  if (javaScriptEnabled) {
    await expect(filters.locator('[aria-current]')).toBeFocused();
    await page.locator('#summary-1').press('Enter');
  }
  await filters.getByRole('link', { name: /Все статусы/ }).click();
  await expect(page).toHaveURL(/\/processing$/);
  if (javaScriptEnabled) await expect(page.locator('#details-1')).toHaveAttribute('open', '');
  await expect(page.locator('main')).toContainText('В партию войдут: 2');
  await page.locator('#schedule-title').click();
  await page.locator('.schedule-form [name=zone]').selectOption('Europe/Berlin');
  await page.getByRole('button', { name: 'Проверить расписание' }).click();
  await submit(page.getByRole('button', { name: 'Включить расписание' }));
  await expect(page.locator('#schedule')).toContainText('Europe/Berlin');
  await page.locator('#schedule-title').click();
  await submit(page.locator('#disable'));
  await expect(page.locator('#schedule')).toContainText('Расписание выключено');
  await fits(page);
});
