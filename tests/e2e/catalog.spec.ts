import { expect, fits, open, submit, test, upload } from './fixtures';

test.use({ library: 'corpus' });

test('Точный сайт за пределами подсказок в каталоге и поиске', async ({ app, page }) => {
  const { check } = await import('./spa-site-filter.mjs');
  app.run('search', 'rebuild');
  await check(page);
});

test('Метрики, быстрый фильтр, виды, размер страницы и возврат из читалки после постановки', async ({ page, javaScriptEnabled }) => {
  await open(page, '/');
  await expect(page.locator('#count-total')).toHaveText('22');
  await page.getByRole('link', { name: /Нужны действия/ }).click();
  await expect(page.locator('.catalog .item')).toHaveCount(11);
  expect(new URL(page.url()).searchParams.get('attention')).toBe('1');
  await open(page, '/catalog?size=10&sort=title&topic=C%2B%2B+%26+Go&site=habr.com');
  const views = page.locator('.views input');
  await expect(views).toHaveCount(3);
  for (const view of await views.all()) {
    await view.check();
    await expect(view).toBeChecked();
    await expect(page.locator('.catalog .states .badge').first()).toBeVisible();
    await fits(page);
  }
  await page.locator('#compact').check();
  const draft = page.locator('#search');
  await draft.fill('черновик');
  await page.locator('#metric-saved').click();
  await expect(page.locator('#status')).toHaveValue('saved');
  if (javaScriptEnabled) {
    await expect(draft).toHaveValue('черновик');
    await expect(page.locator('#compact')).toBeChecked();
  }
  await expect(page.locator('.catalog .item')).toHaveCount(10);
  await expect(page.locator('.pager [name=page]')).toHaveCount(0);
  await page.locator('#pager-top [rel=next]').click();
  await expect(page.locator('.catalog .item')).toHaveCount(1);
  await page.locator('#pager-bottom select[name=size]').selectOption('25');
  await page.locator('#pager-bottom button').click();
  await expect(page.locator('.catalog .item')).toHaveCount(11);
  expect(new URL(page.url()).searchParams.has('page')).toBe(false);
  await expect(page.locator('#pager-top select[name=size]')).toHaveValue('25');
  await page.locator('#pager-top select[name=size]').selectOption('10');
  await page.locator('#pager-top button').click();
  await page.locator('#pager-bottom [rel=next]').click();
  await expect(page.locator('.catalog .item')).toHaveCount(1);
  await expect(page.locator('.catalog')).toContainText('Проверка API 11');
  await page.locator('.catalog a[id^=article-]').click();
  await submit(page.locator('#rebuild'));
  await page.locator('#read').click();
  await expect(page.locator('.prose')).toContainText('свежесть данных');
  await page.locator('#theme button').press('Enter');
  await page.locator('#back').click();
  await page.locator('#back').click();
  expect(Object.fromEntries(new URL(page.url()).searchParams)).toMatchObject({
    topic: 'C++ & Go', site: 'habr.com', size: '10', page: '2', sort: 'title', status: 'saved',
  });
  if (javaScriptEnabled) await expect(page.locator('#compact')).toBeChecked();
  await expect(page.locator('.catalog')).toContainText('Проверка API 11');
  await page.getByRole('link', { name: /Снять: Сайт/ }).click();
  const params = new URL(page.url()).searchParams;
  expect(params.has('site')).toBe(false);
  expect(params.has('page')).toBe(false);
  expect(params.get('topic')).toBe('C++ & Go');
});

test('Выбранная рекомендация открывает подборку; порядок сохраняется после возврата', async ({ page }) => {
  await open(page, '/');
  const suggestion = page.locator('#suggestion');
  const first = await suggestion.getAttribute('data-suggestion');
  await page.locator('#another').click();
  await expect(suggestion).not.toHaveAttribute('data-suggestion', first!);
  const picked = await suggestion.getAttribute('data-suggestion');
  await suggestion.locator('a[href^="/collection"]').click();
  const readers = page.locator('main a[href*="/read?"]');
  await expect(readers).toHaveCount(5);
  const ids = () => readers.evaluateAll(links => links.map(link => link.getAttribute('href')!.split('/')[2]));
  const order = await ids();
  expect(order[0]).toBe(picked);
  expect(new Set(order).size).toBe(5);
  await readers.nth(1).click();
  await page.locator('#back').click();
  await submit(page.locator('#rebuild'));
  await page.getByRole('link', { name: 'В подборку' }).click();
  expect(await ids()).toEqual(order);
});

test('После HTTP 403 ручная публикация опустошает последнюю страницу ошибок', async ({ app, page, javaScriptEnabled }) => {
  const path = '/catalog?size=10&page=2&status=errors&unavailable=1';
  await open(page, path);
  await expect(page.locator('.catalog .item')).toHaveCount(1);
  const card = await page.context().newPage();
  await open(card, (await page.locator('.catalog a[id^=article-]').getAttribute('href'))!);
  await expect(card.locator('#article')).toContainText('HTTP 403');
  await expect(card.locator('#retry')).toBeVisible();
  await upload(card, '<article data-article-id="12"><h1>Публикация</h1><div id="post-content-body">Копия после отказа</div></article>');
  app.run('work-once');
  for (const current of [card, page]) {
    if (javaScriptEnabled) await current.locator('#sync').click();
    else await current.getByRole('link', { name: 'Обновить сейчас' }).click();
  }
  await expect(card.locator('#article')).toContainText('Сохранена · Из браузера');
  await expect(card.locator('#retry, #article [role=alert]')).toHaveCount(0);
  await card.close();
  await expect(page.locator('.catalog .item')).toHaveCount(10);
  await expect(page.locator('.pager')).toHaveCount(0);
  await expect(page.locator('.catalog a[id^=article-]').first()).toHaveAttribute('href', /page%3D1/);
  await open(page, '/catalog?manual_html=1&unavailable=1');
  await expect(page.locator('.catalog .item')).toHaveCount(1);
  await page.locator('.catalog a[href*="/read?"]').click();
  await expect(page.locator('.prose')).toContainText('Копия после отказа');
});
