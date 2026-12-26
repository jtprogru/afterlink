import { expect } from '@playwright/test';

export async function check(page) {
  const query = page.getByRole('searchbox', { name: 'Слова или фраза' });
  const filters = page.getByRole('button', { name: 'Фильтры', exact: true });
  const dialog = page.getByRole('dialog', { name: 'Фильтры' });
  const hits = page.locator('.listing .item');
  const fragment = hits.getByRole('link', { name: 'Проверить фрагмент' });
  const fits = async () => expect(await page.evaluate(() => [document.documentElement, ...document.querySelectorAll('dialog[open]')]
    .every(el => el.scrollWidth <= el.clientWidth + 1))).toBe(true);

  const empty = await (await page.request.get('/api/ui/v1/search')).json();
  for (const [flags, notice] of [
    [{ Missing: true, Documents: 0 }, 'Индекс ещё не построен'],
    [{ Partial: true }, 'Индекс отстаёт'],
    [{ Empty: false, Incomplete: true }, 'Проверка не завершена'],
  ]) {
    await page.route('**/api/ui/v1/search', route => route.fulfill({ json: { ...empty, data: { ...empty.data, ...flags } } }), { times: 1 });
    await page.goto('/search');
    await expect(page.locator('.listing')).toContainText(notice);
    await expect(hits).toHaveCount(0);
  }
  await page.goto('/search?q=%22abc');
  await expect(query).toHaveValue('"abc');
  await expect(page.getByText(/Закройте кавычки/)).toBeVisible();
  for (const q of ['CI/CD', 'error_budget']) {
    await query.fill(q);
    await query.press('Enter');
    await expect(hits.locator('mark')).toHaveText(q);
    await expect(hits).toHaveCount(1);
    await fits();
  }
  await query.fill('НетТакогоСлова');
  await query.press('Enter');
  await expect(page.locator('.listing .empty')).toContainText('совпадений на этой странице нет');
  await expect(page.locator('.listing .pager')).toHaveCount(0);
  await query.fill('API');
  await query.press('Enter');
  await expect(hits).toHaveCount(11);
  await expect(hits.first()).toContainText('Совпадение только в названии');
  await expect(fragment).toHaveCount(0);

  const phrase = '"свежесть данных"';
  await query.fill(phrase);
  await filters.press('Enter');
  await dialog.getByLabel('Сайт').selectOption('habr.com');
  await dialog.getByLabel('На странице').selectOption('10');
  await dialog.getByLabel('Опубликовано с').fill('2020-05-01');
  await dialog.getByLabel('По день включительно').fill('2020-05-01');
  await dialog.getByLabel('Автор').fill('Автор'.repeat(30));
  await fits();
  await dialog.getByRole('button', { name: 'Применить' }).press('Enter');
  await expect(hits).toHaveCount(10);
  await expect(hits.first().locator('mark')).toHaveText('свежесть данных');
  const first = await fragment.evaluateAll(links => links.map(a => a.pathname));
  const { data } = await (await page.request.get('/api/ui/v1/search' + new URL(page.url()).search)).json();
  expect(first).toEqual(data.Hits.map(h => `/search/${h.ID}/${h.SnapshotID}/blocks/${h.BlockNo}`));
  await expect(page.locator('.pager input')).toHaveCount(0);
  await page.locator('.pager').getByRole('link', { name: 'Далее' }).last().press('Enter');
  await expect(hits).toHaveCount(1);
  const second = new URL(page.url());
  expect(Object.fromEntries(second.searchParams)).toMatchObject({
    page: '2', size: '10', site: 'habr.com', published_from: '2020-05-01', published_to: '2020-05-01',
    author: 'Автор'.repeat(30), q: phrase, generation: expect.stringMatching(/^[a-f0-9]{64}$/),
  });
  await page.reload();
  await expect(fragment).toHaveCount(1);
  for (const view of ['grid', 'compact', 'list']) {
    await page.locator(`.views [value=${view}]`).check();
    if (view === 'compact') await hits.getByText('Подробности совпадения').press('Enter');
    await expect(hits.locator('mark')).toBeVisible();
    await expect(hits.locator('.meta time')).toHaveText('01.05.2020');
    await expect(page).toHaveURL(second.href);
    await fits();
  }
  await fragment.press('Enter');
  const quote = page.locator('.fragment pre');
  await expect(quote).toHaveCount(3);
  await expect(quote.nth(1)).toHaveText('Синтетическая публикация: свежесть данных.');
  await expect(quote.first()).toContainText('Проверка результата');
  await expect(quote.last()).toContainText(/CI[ /]CD/);
  const link = new URL(page.url());
  expect(first).not.toContain(link.pathname);
  const [, , id, version] = link.pathname.split('/');
  const panel = page.locator('.reading');
  await expect(panel).toContainText(`Версия ${version}`);
  await expect(panel.getByRole('link', { name: 'Читать локально' })).toHaveAttribute('href', `/articles/${id}/read?snapshot_id=${version}`);
  await expect(panel.getByRole('link', { name: 'Карточка' })).toHaveAttribute('href', `/articles/${id}?snapshot_id=${version}`);
  for (const fmt of ['html', 'md']) {
    const path = `/api/ui/v1/articles/${id}/snapshots/${version}/files/${fmt}`;
    await expect(panel.locator(`a[download][href="${path}"]`)).toBeVisible();
    const file = await page.request.get(path);
    expect(file.status()).toBe(200);
    expect(file.headers()['content-disposition']).toContain('attachment');
  }
  await fits();
  await panel.getByRole('button', { name: 'К результатам' }).press('Enter');
  await expect(page).toHaveURL(second.href);
  await expect(query).toHaveValue(phrase);
  await filters.press('Enter');
  await dialog.getByLabel('Подписка').selectOption('1');
  await dialog.getByRole('button', { name: 'Применить' }).click();
  await expect(page).toHaveURL(/subscription_id=1/);
  await expect(page.locator('.listing .pager')).toHaveCount(0);
  await expect(hits).toContainText('Проверка API 01');
  expect(new URL(page.url()).searchParams.has('generation')).toBe(false);
  expect(new URL(page.url()).searchParams.has('page')).toBe(false);

  second.searchParams.set('q', 'CI/CD');
  await page.goto(second.href);
  await expect(page.getByRole('link', { name: 'Повторить поиск с первой страницы' })).toBeVisible();
  await expect(hits).toHaveCount(0);
  await page.getByRole('link', { name: 'Повторить поиск с первой страницы' }).click();
  await expect(hits.locator('mark')).toHaveText('CI/CD');
  link.searchParams.set('version', 'old');
  await page.goto(link.href);
  await expect(page.getByText(/Редакция изменилась/)).toBeVisible();
  await expect(quote).toHaveCount(0);
}
