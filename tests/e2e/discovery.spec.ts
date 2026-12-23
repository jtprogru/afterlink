import { expect, fits, open, submit, test } from './fixtures';

test('Источник: проверка области, включение без опроса, пауза и защита от устаревшей формы', async ({ page }) => {
  await open(page, '/sources');
  const form = page.locator('form[action="/sources"][method=post]');
  const host = 'technical-'.repeat(5) + 'blog.example';
  const name = 'Инфраструктура ' + 'Development'.repeat(12);
  for (const [key, value] of Object.entries({ name, home_url: `https://${host}/team/`, host,
    path_prefix: '/team//other/', question: 'Как проверяют свежесть?', feed_url: `https://${host}/rss?lang=ru` })) {
    const field = form.locator(`[name=${key}]`);
    await expect(field).toHaveAccessibleName(/.+/);
    await field.fill(value);
  }
  await submit(form.getByRole('button'), 422);
  await expect(form.locator('[name=name]')).toHaveValue(name);
  await form.locator('[name=path_prefix]').fill('/team/');
  await submit(form.getByRole('button'));
  await expect(page.locator('main')).toContainText(name);
  await expect(page.locator('main')).toContainText(host);
  await fits(page);
  const stale = await page.context().newPage();
  await open(stale, '/sources');
  const enable = page.getByRole('button', { name: 'Включить', exact: true });
  await submit(enable);
  await expect(page.locator('article h3')).toContainText('Ожидает первой проверки');
  await expect(page.locator('main')).not.toContainText('lang=ru');
  await submit(stale.getByRole('button', { name: 'Включить', exact: true }), 409);
  await expect(stale.getByRole('alert')).toBeVisible();
  await stale.close();
  await submit(page.getByRole('button', { name: 'Пауза' }));
  await expect(enable).toBeVisible();
  await open(page, '/inbox');
  await expect(page.locator('form[action$="/save"]')).toHaveCount(0);
  await expect(page.locator('[data-live]')).toHaveCount(0);
});

test.describe('Доставка и локальный поиск', () => {
  test.use({ library: 'corpus' });
  test('Пропустить, вернуть, сохранить: одна находка, происхождение и возврат через карточку', async ({ page }) => {
    await open(page, '/sources');
    await expect(page.locator('main')).toContainText('429');
    await open(page, '/inbox?q=31&subscription_id=1');
    await expect(page.locator('main')).toContainText('Статья 31');
    const save = page.getByRole('button', { name: 'В библиотеку', exact: true });
    await expect(save).toHaveCount(1);
    await submit(page.getByRole('button', { name: 'Пропустить' }));
    await expect(save).toHaveCount(0);
    await open(page, '/inbox?state=skipped&q=31&subscription_id=1');
    await submit(page.getByRole('button', { name: 'Вернуть' }));
    await open(page, '/inbox?q=31&subscription_id=1');
    await submit(save);
    const saved = '/inbox?state=saved&q=31&subscription_id=1';
    await open(page, saved);
    await page.locator('main a[href^="/articles/"]').click();
    await expect(page.locator('#article')).toContainText('Инфраструктура');
    await expect(page.locator('#article')).toContainText('Ожидает');
    await expect(page.locator('#article')).not.toContainText('В очереди');
    await page.getByRole('link', { name: 'К найденным статьям' }).click();
    await expect(page.locator('[name=q]')).toHaveValue('31');
    await expect(page.locator('[name=subscription_id]')).toHaveValue('1');
    await open(page, '/catalog?subscription_id=1');
    await expect(page.locator('tbody tr')).toHaveCount(2);
    await expect(page.locator('tbody')).toContainText('Статья 31');
    await expect(page.locator('tbody')).not.toContainText('Статья 32');
  });

  test('Фраза, технические литералы и возврат со второй страницы поиска', async ({ app, page }) => {
    app.run('search', 'rebuild');
    await open(page, '/search?q=%22abc', 422);
    await expect(page.locator('[name=q]')).toHaveValue('"abc');
    for (const term of ['CI/CD', 'error_budget']) {
      await open(page, '/search?q=' + encodeURIComponent(term));
      await expect(page.locator('article')).toHaveCount(1);
      await expect(page.locator('article')).toContainText('Проверка API 01');
      const marked = await page.locator('article mark').first().innerText();
      expect(marked.replaceAll('\\_', '_')).toBe(term);
      await fits(page);
    }
    const query = '"свежесть данных"';
    await open(page, '/search?q=' + encodeURIComponent(query) + '&site=habr.com&size=10');
    await expect(page.locator('article')).toHaveCount(10);
    const pageOne = await page.locator('article a[href*="/read?"]').evaluateAll(links => links.map(a => a.getAttribute('href')!.split('?')[0]));
    await page.getByRole('link', { name: 'Далее' }).click();
    const pageTwo = new URL(page.url());
    expect(pageTwo.searchParams.get('page')).toBe('2');
    await expect(page.locator('article')).toHaveCount(1);
    await page.locator('article').getByRole('link', { name: 'Карточка' }).click();
    await page.locator('#theme button').press('Enter');
    await page.locator('#read').click();
    expect(pageOne).not.toContain(new URL(page.url()).pathname);
    await expect(page.locator('.prose')).toContainText('свежесть данных');
    await page.getByRole('link', { name: 'К карточке статьи' }).click();
    await page.getByRole('link', { name: 'К результатам поиска' }).click();
    expect(Object.fromEntries(new URL(page.url()).searchParams)).toEqual(Object.fromEntries(pageTwo.searchParams));
    await expect(page.locator('[name=q]')).toHaveValue(query);
    await expect(page.locator('article')).toHaveCount(1);
    await expect(page.locator('[data-live]')).toHaveCount(0);
    await open(page, '/search?q=' + encodeURIComponent(query) + '&subscription_id=1');
    await expect(page.locator('article')).toHaveCount(1);
    await expect(page.locator('article')).toContainText('Проверка API 01');
  });
});
