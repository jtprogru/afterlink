import { expect, fits, open, submit, test } from './fixtures';

test('Источник: проверка области, включение без опроса, пауза и защита от устаревшей формы', async ({ page }) => {
  await open(page, '/sources');
  await page.locator('#new-source summary').click();
  const form = page.locator('form[action="/sources"][method=post]');
  const host = 'technical-'.repeat(5) + 'blog.example';
  const name = 'Инфраструктура ' + 'Development'.repeat(12);
  const feed = `https://${host}/path-marker/rss?lang=ru`;
  for (const [key, value] of Object.entries({ name, home_url: `https://${host}/team/`, host,
    path_prefix: '/team//other/', question: 'Как проверяют свежесть?', feed_url: feed })) {
    const field = form.locator(`[name=${key}]`);
    await expect(field).toHaveAccessibleName(/.+/);
    await field.fill(value);
  }
  await submit(form.getByRole('button'), 422);
  await expect(form.locator('[name=name]')).toHaveValue(name);
  const url = form.locator('[name=feed_url]');
  await expect(url).toHaveValue('');
  await expect(url).toHaveAttribute('autocomplete', 'off');
  await expect(page.getByRole('alert')).toContainText('заново');
  await form.locator('[name=path_prefix]').fill('/team/');
  await page.keyboard.press('Tab');
  await page.keyboard.press('Tab');
  await expect(url).toBeFocused();
  await url.fill(feed);
  await submit(form.getByRole('button'));
  await expect(page.locator('main')).toContainText(name);
  await expect(page.locator('main')).toContainText(host);
  await fits(page);
  const stale = await page.context().newPage();
  await open(stale, '/sources');
  const enable = page.getByRole('button', { name: 'Включить', exact: true });
  await submit(enable);
  await expect(page.locator('article h3.badge')).toContainText('Ожидает первой проверки');
  await expect(page.locator('main')).not.toContainText(/lang=ru|path-marker/);
  await submit(stale.getByRole('button', { name: 'Включить', exact: true }), 409);
  await expect(stale.getByRole('alert')).toBeVisible();
  await stale.close();
  await submit(page.getByRole('button', { name: 'Пауза' }));
  await expect(enable).toBeVisible();
  await page.getByRole('button', { name: /Проверка и интервал/ }).click();
  await page.locator('summary').filter({ hasText: 'Отсоединить подписку' }).click();
  await submit(page.getByRole('button', { name: 'Отсоединить', exact: true }));
  await expect(page.locator('article')).toContainText('Только ручной поиск');
  await expect(page.locator('article a[href^="/inbox?"]')).toHaveCount(0);
  const archive = page.getByRole('link', { name: /Архив 1/ });
  await archive.press('Enter');
  await expect(archive).toHaveAttribute('aria-current', 'page');
  await expect(page.locator('article h3.badge')).toContainText('В архиве');
  await expect(page.locator('article')).toContainText(name);
  await expect(enable).toHaveCount(0);
  await fits(page);
  await page.locator('#question').fill('другое');
  await page.locator('#question').press('Enter');
  await expect(page.locator('.empty')).toContainText('В архиве ничего не найдено');
  await page.getByRole('link', { name: 'Сбросить' }).click();
  await expect(archive).toHaveAttribute('aria-current', 'page');
  await page.getByRole('button', { name: 'Подключить ленту' }).click();
  const attach = page.locator('form[action$="/subscriptions"]');
  await attach.locator('[name=feed_url]').fill(feed);
  await submit(attach.getByRole('button'));
  await expect(enable).toBeVisible();
  await expect(page.getByRole('link', { name: /Архив 0/ })).toBeVisible();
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
    await expect(save).toHaveAccessibleDescription(/извлечь текст.*расписании.*следующая партия/);
    for (const view of ['compact', 'grid', 'list']) {
      await page.locator(`.views [value=${view}]`).check();
      await expect(page.locator('article').getByText(/извлечь текст/)).toBeVisible();
      await fits(page);
    }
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
    await expect(page.locator('main [name=q]')).toHaveValue('31');
    await expect(page.locator('[name=subscription_id]')).toHaveValue('1');
    await open(page, '/catalog?subscription_id=1');
    await expect(page.locator('.catalog .item')).toHaveCount(2);
    await expect(page.locator('.catalog')).toContainText('Статья 31');
    await expect(page.locator('.catalog')).not.toContainText('Статья 32');
  });

  test('Фраза, технические литералы и возврат со второй страницы поиска', async ({ app, page }) => {
    app.run('search', 'rebuild');
    await open(page, '/search?q=%22abc', 422);
    await expect(page.locator('#q')).toHaveValue('"abc');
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
    await expect(page.locator('#q')).toHaveValue(query);
    await expect(page.locator('article')).toHaveCount(1);
    await expect(page.locator('[data-live]')).toHaveCount(0);
    await open(page, '/search?q=' + encodeURIComponent(query) + '&subscription_id=1');
    await expect(page.locator('article')).toHaveCount(1);
    await expect(page.locator('article')).toContainText('Проверка API 01');
  });
});
