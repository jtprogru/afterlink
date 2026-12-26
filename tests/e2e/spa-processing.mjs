import { expect } from '@playwright/test';

export async function checkLargeBatch(page) {
  await page.goto('/processing?limit=500');
  await page.getByRole('button', { name: 'Обработать ожидающие (500)' }).click();
  const detail = page.locator('#batch-detail');
  await expect(detail).toContainText('Всего: 500');
  await expect(detail.locator('.job-list li')).toHaveCount(25);
  await expect(detail.locator('.pager')).toHaveCount(2);
  const jump = detail.locator('.pager').first().getByLabel('Номер страницы');
  await jump.fill('20');
  await jump.press('Enter');
  await expect(page).toHaveURL(/batch=1&jobs=20$/);
  await expect(detail.locator('#job-500')).toBeVisible();
  await expect(detail.locator('.job-list li')).toHaveCount(25);
  await expect(page.locator('#batches, #job-1')).toHaveCount(0);
  await page.reload();
  await expect(detail.locator('#job-500')).toBeVisible();
  await detail.getByRole('button', { name: 'Пауза' }).click();
  await expect(detail).toContainText('На паузе');
  await expect(detail.locator('#job-500')).toBeVisible();
  await detail.locator('#job-500').click();
  await page.locator('.back').click();
  await expect(detail.locator('#job-500')).toBeInViewport();
  await detail.locator('.pager').last().locator('[rel=prev]').click();
  await expect(detail.locator('#job-475')).toBeVisible();
  await page.getByRole('link', { name: 'К истории обработки' }).click();
  await expect(page.locator('#summary-1')).toBeFocused();
  await expect(page.locator('.job-list')).toHaveCount(0);
  await page.goto('/processing?size=50#job-500');
  await expect(detail.locator('.job-list li')).toHaveCount(50);
  await expect(detail.locator('#job-500')).toBeFocused();
  await expect(detail.locator('#job-500')).toBeInViewport();
  await expect(page).toHaveTitle('Состав партии №1 · Afterlink');

  // В демо нет внешнего таймера. Журнал ссылается на настоящую партию вне фильтра.
  const batch = (await (await page.request.get('/api/ui/v1/processing?batch=1')).json()).data.History[0];
  await page.route('**/api/ui/v1/processing?status=failed', async route => {
    const response = await route.fetch();
    const json = await response.json();
    json.data.Runs = [{ Batch: batch, FirstSeq: '1', LastSeq: '500', Reason: 'По расписанию', ScheduledAt: 1000, RunAt: 2000 }];
    json.data.RunPaging.Total = 1;
    await route.fulfill({ response, json });
  }, { times: 1 });
  await page.goto('/processing?status=failed');
  await expect(page.locator('#batches')).toContainText('Нет заданий');
  await page.locator('#runs').getByRole('link', { name: 'Партия №1' }).press('Enter');
  await expect(detail.locator('.job-list li')).toHaveCount(25);
  expect(new URL(page.url()).searchParams.has('status')).toBe(false);
}

export async function check(page) {
  await page.clock.install();
  const fits = async () => expect(await page.evaluate(() =>
    [document.documentElement, ...document.querySelectorAll('dialog[open]')].every(el => {
      const box = el.getBoundingClientRect();
      return el.scrollWidth <= el.clientWidth + 1 && box.left >= 0 && box.right <= innerWidth + 1 &&
        (el.tagName !== 'DIALOG' || (box.top >= 0 && box.bottom <= innerHeight + 1));
    })
  )).toBe(true);
  const bootstrap = await page.request.get('/api/ui/v1/bootstrap');
  const { csrf } = await bootstrap.json();
  const add = await page.request.post('/api/ui/v1/articles', {
    headers: { Origin: new URL(bootstrap.url()).origin, 'Sec-Fetch-Site': 'same-origin', 'X-CSRF-Token': csrf },
    form: { url: 'https://habr.com/ru/articles/371205/' },
  });
  expect(add.ok()).toBe(true);
  await page.goto('/processing?size=10#job-8');
  await expect(page.locator('#job-8')).toBeVisible();
  await expect(page.locator('#job-8')).toContainText('Проверка API');
  await expect(page.locator('.job-list li')).toHaveCount(1);
  const history = page.getByRole('link', { name: 'К истории обработки' });
  await expect(page.locator('main h1')).toContainText('Подробности задания');
  await expect(page.locator('#history-title, #activity, #retries, #runs')).toHaveCount(0);
  await fits();
  await history.click();
  await expect(page.locator('#summary-8')).toBeFocused();
  await expect(page.locator('#batches .batch').first()).not.toHaveId('batch-22');
  const activity = page.locator('#activity');
  const announcement = activity.locator('.sr[role=status]');
  await expect(activity.locator('li').first()).toContainText('HTTP 429');
  await expect(announcement).toContainText('HTTP 429: habr.com');
  await expect(announcement).not.toContainText('ещё');
  for (const view of ['compact', 'grid', 'list']) {
    await page.locator(`.views [value=${view}]`).check();
    const badges = page.locator('#batches .batch > .badge');
    await expect(badges.first()).toBeVisible();
    expect(await badges.evaluateAll(nodes => nodes.every(el => el.textContent.trim() && el.clientWidth && el.scrollWidth <= el.clientWidth + 1))).toBe(true);
    await fits();
  }

  const filters = page.getByRole('navigation', { name: 'Фильтр по статусу' });
  await filters.getByRole('link', { name: /Неудачные задания/ }).click();
  await expect(page).toHaveURL(/\/processing\?size=10&status=failed$/);
  await expect(filters.locator('[aria-current]')).toContainText('Неудачные задания');
  const first = page.locator('#batches .batch a.copy').first();
  await first.press('Enter');
  await expect(page.locator('#batches')).toHaveCount(0);
  await expect(page.locator('.job-list .badge').first()).toHaveClass(/failed/);
  await page.locator('#sync').click();
  await expect(page.locator('.job-list .badge').first()).toBeVisible();
  await history.click();
  await expect(first).toBeFocused();
  await expect(filters.locator('[aria-current]')).toContainText('Неудачные задания');
  await filters.getByRole('link', { name: /В работе/ }).click();
  await expect(page.locator('#batches')).toContainText('Нет заданий с таким статусом');
  await filters.getByRole('link', { name: /Все статусы/ }).click();
  await expect(page).toHaveURL(/\/processing\?size=10$/);
  await expect(page.locator('#batches .batch')).toHaveCount(10);
  await page.locator('#interval').selectOption('0');
  await page.route('**/api/ui/v1/processing*', async route => {
    const response = await route.fetch({ headers: { ...route.request().headers(), 'if-none-match': '' } });
    const json = await response.json();
    json.data.Limits = [];
    json.data.Counts.retry_wait = 1;
    await route.fulfill({ response, json });
  }, { times: 1 });
  await page.locator('#sync').click();
  await expect(activity).toContainText('Ограничений HTTP нет');
  await expect(announcement).toHaveText('Ограничений HTTP 429 нет.');
  const retries = page.locator('#retry-selection');
  await retries.locator('summary').click();
  await retries.getByRole('checkbox').first().check();
  await retries.locator('a[rel="next"]').click();
  await expect(retries.getByRole('checkbox')).toHaveCount(1);
  await retries.getByRole('checkbox').check();
  await expect(retries).toContainText('Выбрано: 2');
  await retries.getByRole('button', { name: 'Снять выбор' }).click();
  await expect(retries.locator('#retry')).toBeDisabled();

  const trigger = page.getByRole('button', { name: 'Новая партия' });
  const dialog = page.getByRole('dialog', { name: 'Новая партия' });
  // Число проходит HTML pattern, но больше максимального int64 на сервере.
  const overflow = '9223372036854775808';
  const rejectPreview = async (field, button) => {
    const before = page.url();
    await field.fill(overflow);
    const rejected = page.waitForResponse(r => r.url().includes(overflow));
    await button.press('Enter');
    expect((await rejected).status()).toBe(422);
    await expect(page.getByRole('dialog').getByRole('alert')).toBeInViewport();
    await expect(field).toHaveValue(overflow);
    await expect(page).toHaveURL(before);
  };
  await trigger.press('Enter');
  await rejectPreview(dialog.locator('#limit'), dialog.getByRole('button', { name: 'Рассчитать' }));
  await dialog.locator('#limit').fill('1');
  await expect(dialog.locator('#start-batch')).toBeHidden();
  await dialog.getByRole('button', { name: 'Рассчитать' }).click();
  await expect(dialog).toContainText('В партию войдут: 1');
  await fits();
  const stale = await page.context().newPage();
  await stale.goto('/processing?limit=1');
  const staleStart = stale.getByRole('button', { name: 'Обработать ожидающие (1)' });
  await expect(staleStart).toBeVisible();
  await dialog.getByRole('button', { name: 'Обработать ожидающие (1)' }).click();
  await expect(dialog).toBeHidden();
  const detail = page.locator('#batch-detail');
  await expect(detail).toContainText('Активна');
  await expect(page.locator('main h1')).toContainText('Состав партии №');
  await expect(page.locator('#batches')).toHaveCount(0);
  const conflict = stale.waitForResponse(r => r.request().method() === 'POST');
  await staleStart.click();
  expect((await conflict).status()).toBe(409);
  await expect(stale.getByRole('dialog').getByRole('alert')).toBeVisible();
  await expect(staleStart).toBeHidden();
  await stale.close();
  await detail.getByRole('button', { name: 'Пауза' }).click();
  await expect(detail).toContainText('На паузе');
  await expect(page.locator('.job-list')).toBeVisible();
  await history.click();
  const batch = page.locator('#batches .batch').first();
  await expect(first).toBeFocused();
  await first.press('Enter');
  await expect(detail).toContainText('На паузе');
  await page.goBack();
  await expect(first).toBeFocused();
  await expect(batch).toContainText('На паузе');
  const resume = batch.getByRole('button', { name: 'Продолжить' });
  await page.locator('#interval').selectOption('5');
  await trigger.press('Enter');
  await dialog.locator('#limit').fill('123');
  const scroll = await page.evaluate(() => scrollY);
  // Инспектор WebKit показывает 200 для 304. Проверяем код, который видит само приложение.
  await page.evaluate(() => {
    const fetch = window.fetch;
    window.fetch = async (...args) => {
      const response = await fetch(...args);
      if (response.url.includes('/api/ui/v1/processing')) window.updateStatus = response.status;
      return response;
    };
  });
  for (const status of [200, 304, 503, 200, 502, 200]) {
    // 304 возвращает сам Go по ETag, без эмуляции ответа в браузере.
    if (status !== 304) await page.route('**/api/ui/v1/processing*', route => status === 200
      ? route.continue({ headers: { ...route.request().headers(), 'if-none-match': '' } })
      : route.fulfill(status===503 ? {status,json:{error:{code:'unavailable',message:'Нет связи с сервером.'}}} : {status}), { times: 1 });
    const response = page.waitForResponse(r => r.url().includes('/api/ui/v1/processing'));
    await page.clock.fastForward(5100);
    const update = await response;
    await expect.poll(() => page.evaluate(() => window.updateStatus)).toBe(status);
    if (status === 304) expect(update.request().headers()['if-none-match']).toBeTruthy();
    await expect(dialog.getByRole('alert')).toHaveCount(status >= 500 ? 1 : 0);
    await expect(dialog.locator('#limit')).toBeFocused();
    await expect(dialog.locator('#limit')).toHaveValue('123');
    await expect(batch).toContainText('На паузе');
    await expect(page.locator('.job-list')).toHaveCount(0);
    expect(await page.evaluate(() => scrollY)).toBe(scroll);
  }
  await page.keyboard.press('Escape');
  await expect(trigger).toBeFocused();
  await trigger.press('Enter');
  await expect(dialog.locator('#limit')).toHaveValue('123');
  await resume.evaluate(button => {
    document.querySelector('dialog[open]').close();
    button.focus();
  });
  await expect(resume).toBeFocused();
  await resume.press('Enter');
  await expect(batch).toContainText('Активна');
  await batch.getByRole('button', { name: 'Остановить' }).click();
  await expect(batch).toContainText('Остановлена пользователем');
  await expect(batch.locator('progress')).toHaveAttribute('value', '1');
  await first.click();
  await expect(page.locator('.job-list')).toContainText('Отменено');
  await history.click();
  await expect(first).toBeFocused();

  await page.getByRole('button', { name: 'Расписание', exact: true }).click();
  const schedule = page.getByRole('dialog', { name: /Расписание/ });
  await schedule.locator('#zone').selectOption('Europe/Berlin');
  await fits();
  const checkPlan = schedule.getByRole('button', { name: 'Проверить расписание' });
  await rejectPreview(schedule.locator('#cap'), checkPlan);
  await expect(schedule.locator('#zone')).toHaveValue('Europe/Berlin');
  await schedule.locator('#cap').fill('10');
  await checkPlan.click();
  const enable = schedule.getByRole('button', { name: 'Включить расписание' });
  await expect(enable).toBeVisible();
  await schedule.locator('#cap').fill('2');
  await expect(enable).toBeHidden();
  await checkPlan.click();
  await enable.click();
  await page.getByRole('button', { name: 'Расписание включено' }).click();
  await expect(schedule).toContainText('Europe/Berlin');
  // Устаревшее подтверждение не может отключить заменившее расписание.
  const replacement = await page.context().newPage();
  await replacement.goto('/processing');
  await replacement.getByRole('button', { name: 'Расписание включено' }).click();
  await replacement.getByRole('button', { name: 'Выключить расписание' }).click();
  await replacement.getByRole('button', { name: 'Расписание', exact: true }).click();
  await replacement.locator('#cap').fill('7');
  await replacement.getByRole('button', { name: 'Проверить расписание' }).click();
  await replacement.getByRole('button', { name: 'Включить расписание' }).click();
  await expect(replacement.getByRole('button', { name: 'Расписание включено' })).toBeVisible();
  await replacement.close();
  const disable = schedule.getByRole('button', { name: 'Выключить расписание' });
  const staleDisable = page.waitForResponse(r => r.url().endsWith('/schedule/disable'));
  await disable.click();
  expect((await staleDisable).status()).toBe(409);
  await expect(schedule).toContainText('до 7 статей');
  await expect(disable).toHaveCount(0);
  await schedule.getByRole('button', { name: 'Параметры проверены' }).press('Enter');
  await disable.click();
  await expect(page.getByRole('button', { name: 'Расписание', exact: true })).toBeVisible();
  await fits();

  // Две вкладки повторяют одни и те же ошибки с разных страниц списка.
  const other = await page.context().newPage();
  const path = '/processing?size=10&status=failed';
  for (const tab of [page, other]) {
    await tab.goto(path);
    await tab.locator('#interval').selectOption('0');
    const list = tab.locator('#retry-selection');
    await list.locator('summary').click();
    await list.getByRole('checkbox').first().check();
    await list.locator('a[rel=next]').click();
    await expect(list.getByRole('checkbox')).toHaveCount(1);
    await list.getByRole('checkbox').check();
    await expect(list).toContainText('Выбрано: 2');
  }
  await other.locator('#retry').press('Enter');
  await expect(other.locator('#batch-detail .job-list li')).toHaveCount(2);
  await other.close();
  const rejected = page.waitForResponse(r => r.request().method() === 'POST');
  await retries.locator('#retry').press('Enter');
  expect((await rejected).status()).toBe(409);
  await expect(filters.locator('[aria-current]')).toContainText('Неудачные задания');
  await expect(page.locator('#size')).toHaveValue('10');
  await expect(retries.locator('#retry')).toBeDisabled();
  await expect(page.locator('.ui-error')).toContainText('выберите');
  await expect(page.locator('.ui-error')).toBeInViewport();
}
