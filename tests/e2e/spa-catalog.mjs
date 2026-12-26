import { expect } from '@playwright/test';

export async function check(page) {
  const articles = page.locator('.catalog .item');
  const dialog = page.getByRole('dialog');
  const fits = async () => {
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
    if (await dialog.count()) {
      expect(await dialog.evaluate(el => {
        const box = el.getBoundingClientRect();
        return box.left >= 0 && box.right <= innerWidth && box.top >= 0 && box.bottom <= innerHeight && el.scrollWidth <= el.clientWidth;
      })).toBe(true);
    }
  };
  const box = page.locator('#suggestion');
  const geometry = () => box.evaluate(el => {
    const rect = el.getBoundingClientRect();
    const actions = el.querySelector('.row').getBoundingClientRect();
    return [rect.height, actions.top - rect.top, actions.bottom <= rect.bottom, el.scrollHeight <= el.clientHeight + 1];
  });
  let baseline;
  for (const long of [false, true]) {
    const title = long ? 'ДлинныйЗаголовок'.repeat(60) : 'Текст';
    await page.route('**/api/ui/v1/dashboard', async route => {
      const response = await route.fetch();
      const json = await response.json();
      Object.assign(json.data.Suggestion, { Title: title, Author: long ? 'Автор'.repeat(100) : '', Topics: long ? [title,title] : [] });
      for (const list of [json.data.Recent, json.data.Older]) {
        Object.assign(list[0], { Title: title, Author: title, Topics: [title] });
      }
      await route.fulfill({ response, json });
    }, { times: 1 });
    await page.goto('/');
    await expect(box.locator('h3 a')).toHaveAccessibleName(title);
    await page.evaluate(() => document.fonts.ready);
    for (const section of ['#recent', '#discovery']) {
      const row = page.locator(`${section} .recent`).first();
      await expect(row.locator('h3 a')).toHaveAccessibleName(title);
      expect((await row.boundingBox()).height, section).toBeLessThanOrEqual(70);
    }
    baseline ??= await geometry();
    expect(await geometry()).toEqual([baseline[0],baseline[1],true,true]);
    await fits();
  }
  await page.goto('/');
  await expect(page.locator('#recent .recent')).toHaveCount(3);
  await expect(page.locator('#archive')).toContainText('Можно читать локально');
  await fits();
  await page.locator('#recent .recent').first().getByRole('button', { name: /Ещё/ }).press('Enter');
  await expect(dialog.getByText('Карточка статьи')).toBeVisible();
  await fits();
  await expect(dialog).toHaveAttribute('popover','auto');
  await page.mouse.click(2,2);
  await expect(dialog).toHaveCount(0);
  const old = page.locator('#discovery .recent .title').first();
  const initial = await old.getAttribute('href');
  await page.locator('#other-old').click();
  await expect(old).not.toHaveAttribute('href', initial);
  await expect(page.getByText('Другие группировки')).toHaveCount(0);
  await expect(page.locator('#dashboard a[href*="author"]')).toHaveCount(0);
  await expect(page.locator('#years')).toBeVisible();
  await page.getByRole('link', { name: 'Все тематики' }).click();
  await expect(dialog.locator('#topic')).toBeFocused();
  await expect(dialog.locator('#author')).toBeVisible();
  await fits();
  await page.keyboard.press('Escape');
  await page.goBack();
  await expect(old).not.toHaveAttribute('href', initial);
  await page.locator('#metric-errors').click();
  await expect(page.locator('#applied')).toContainText('Нужны действия');
  await expect(articles.first()).toContainText('Оригинал недоступен');
  await expect(articles.first().locator('.read-link')).toHaveCount(0);

  await page.goto('/catalog?subscription_id=1&sort=published');
  await expect(articles).toHaveCount(1);
  await expect(articles.first().locator('.feed-origins')).toContainText('Инфраструктура');
  await expect(articles.first().locator('.meta')).toContainText('01.05.2020');
  await page.goto('/catalog?size=10&page=2');
  await expect(page.locator('.pager')).toHaveCount(2);
  await page.locator('#search').fill('Проверка API');
  await page.locator('#sort').selectOption('title');
  await page.getByRole('button', { name: 'Фильтры', exact: true }).press('Enter');
  await expect(dialog).toBeVisible();
  await fits();
  await expect(dialog.locator('#size option')).toHaveText(['10', '25', '50', '100', '500']);
  await dialog.locator('#topic').selectOption('C++ & Go');
  await dialog.locator('#site').selectOption('habr.com');
  await dialog.locator('#readable').check();
  await dialog.getByRole('button', { name: 'Применить', exact: true }).click();
  await expect(dialog).toHaveCount(0);
  await expect(page.locator('.range')).toContainText('1–10 из 11');
  expect(new URL(page.url()).searchParams.has('page')).toBe(false);
  await page.locator('#metric-saved').click();
  await expect(page.locator('#metric-saved')).toHaveAttribute('aria-current', 'true');
  await expect(page.locator('.pager [name=page]')).toHaveCount(0);
  const sizes = page.locator('.pager select[name=size]');
  await expect(sizes).toHaveCount(2);
  await expect(sizes.first().locator('option')).toHaveText(['10', '25', '50', '100', '500']);
  await page.locator('#pager-top [rel=next]').click();
  await expect(articles).toHaveCount(1);
  await sizes.last().selectOption('25');
  await page.locator('#pager-bottom button').click();
  await expect(articles).toHaveCount(11);
  expect(new URL(page.url()).searchParams.has('page')).toBe(false);
  await expect(sizes.first()).toHaveValue('25');
  await expect(sizes.last()).toHaveValue('25');
  await sizes.first().selectOption('10');
  await page.locator('#pager-top button').click();
  await expect(articles).toHaveCount(10);
  await page.locator('#pager-bottom [rel=next]').click();
  await expect(articles).toHaveCount(1);
  await expect(articles).toContainText('Проверка API 11');
  for (const view of ['grid', 'list', 'compact']) {
    await page.locator(`.views [value=${view}]`).check();
    await expect(articles.locator('.states .badge').first()).toBeVisible();
    await fits();
  }
  await articles.getByRole('button', { name: /Ещё/ }).click();
  await expect(dialog).toContainText('История версий');
  await fits();
  await page.keyboard.press('Escape');
  await expect(articles.getByRole('button', { name: /Ещё/ })).toBeFocused();
  await articles.locator('a.title').click();
  await expect(page).toHaveURL(/\/articles\//);
  await page.goBack();
  await expect(articles).toHaveCount(1);
  expect(Object.fromEntries(new URL(page.url()).searchParams)).toMatchObject({
    q: 'Проверка API', topic: 'C++ & Go', site: 'habr.com', size: '10', page: '2', sort: 'title', status: 'saved', readable: '1',
  });
  await expect(page.locator('.views [value=compact]')).toBeChecked();
  await page.getByRole('link', { name: /Снять: Сайт/ }).click();
  await expect(articles).toHaveCount(10);
  expect(new URL(page.url()).searchParams.has('page')).toBe(false);
  await page.locator('#search').fill('Заведомо отсутствующее название');
  await page.locator('#search').press('Enter');
  await expect(page.locator('#articles .empty')).toContainText('Нет статей по заданным условиям');
  await page.getByRole('link', { name: 'Показать все статьи' }).click();
  await expect(articles).toHaveCount(10);

  await page.goto('/');
  const suggestion = page.locator('#suggestion');
  await expect(suggestion).toHaveAttribute('data-suggestion', /.+/);
  const previous = await suggestion.getAttribute('data-suggestion');
  await page.locator('#another').click();
  await expect(suggestion).not.toHaveAttribute('data-suggestion', previous);
  const selected = await suggestion.getAttribute('data-suggestion');
  await suggestion.getByRole('link', { name: 'Подборка' }).click();
  const readers = articles.locator('a.read-link');
  await expect(readers).toHaveCount(5);
  const ids = () => readers.evaluateAll(links => links.map(link => link.pathname.split('/')[2]));
  const order = await ids();
  expect(order[0]).toBe(selected);
  expect(new Set(order).size).toBe(5);
  expect(new URL(page.url()).searchParams.get('collection')).toBe(order.join(','));
  await readers.nth(1).click();
  await expect(page).toHaveURL(/\/read/);
  await page.goBack();
  await expect.poll(ids).toEqual(order);
  await page.reload();
  await expect.poll(ids).toEqual(order);
  const draw = page.waitForResponse(r => r.url().endsWith('/api/ui/v1/collection'));
  await page.getByRole('link', { name: 'Перемешать' }).click();
  expect((await draw).status()).toBe(200);
  await expect(page).toHaveURL(/\/collection\?collection=/);
  await expect(readers).toHaveCount(5);
  await fits();
  await page.goto('/collection?collection=' + selected);
  await expect(readers).toHaveCount(1);
  await page.goto('/collection?collection=' + '0'.repeat(64));
  await expect(page.locator('#collection .empty')).toContainText('В этой подборке нет статей');

  await page.getByRole('button', { name: 'Добавить статью', exact: true }).click();
  const field = dialog.getByLabel('Ссылка на статью');
  await field.fill(`https://habr.com/ru/articles/${Date.now()}/`);
  await field.press('Enter');
  await expect(page.locator('#article')).toBeVisible();
  const path = new URL(page.url()).pathname;
  await page.goto('/catalog?status=waiting');
  const form = page.locator(`form[action="${path}/jobs"]`);
  await expect(form.locator('input[name=snapshot_id]')).toHaveValue('0');
  await form.getByRole('button', { name: /Обработать/ }).press('Enter');
  await expect(page.locator('#article')).toContainText('В очереди');
  await page.goBack();
  await expect(articles.filter({ has: page.locator(`[href="${path}"]`) })).toContainText('В очереди');
  await expect(form).toHaveCount(0);
}
