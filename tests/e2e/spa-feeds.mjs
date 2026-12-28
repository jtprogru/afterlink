import { expect } from '@playwright/test'

export async function check(page) {
  const main = page.locator('main')
  const button = (where, name) => where.getByRole('button', { name, exact: true })
  const dialog = page.getByRole('dialog')
  const fits = async () => {
    expect(await page.evaluate(() => [document.documentElement, ...document.querySelectorAll('dialog[open]')]
      .every(el => el.scrollWidth <= el.clientWidth + 1))).toBe(true)
  }
  await page.goto('/inbox?q=31&subscription_id=1&state=all&size=10')
  const finding = main.locator('article').filter({ hasText: 'Статья 31' })
  await expect(finding).toContainText('Инфраструктура')
  await expect(main.locator('form[action$="/reaction"]')).toHaveCount(0)
  await button(main, 'Фильтры').click()
  await expect(dialog.locator('[name=subscription_id]')).toHaveValue('1')
  await fits()
  await page.keyboard.press('Escape')
  const details = button(finding, 'Подробности')
  await expect(details).toHaveText('')
  await expect(details.locator('use')).toHaveAttribute('href', /#i-info$/)
  await details.click()
  await expect(dialog).toContainText('Последнее наблюдение')
  await fits()
  await page.keyboard.press('Escape')
  if (await button(finding, 'Пропустить').count()) {
    await button(finding, 'Пропустить').click()
    await expect(button(finding, 'Вернуть')).toBeVisible()
  }
  if (await button(finding, 'Вернуть').count()) {
    await button(finding, 'Вернуть').click()
    await expect(button(finding, 'Пропустить')).toBeVisible()
    const save = button(finding, 'В библиотеку')
    await expect(save).toHaveAccessibleDescription(/извлечь текст.*расписании.*следующая партия/)
    for (const view of ['compact', 'grid', 'list']) {
      await page.locator(`.views [value=${view}]`).check()
      await expect(finding.getByText(/извлечь текст/)).toBeVisible()
      await fits()
    }
    await save.click()
  }
  const card = finding.getByRole('link', { name: 'Карточка' })
  await expect(card).toBeVisible()
  await expect(finding).toContainText('Локальной копии нет')
  await expect(card).toHaveText('')
  await expect(card.locator('use')).toHaveAttribute('href', /#i-file-text$/)
  expect(new URL(page.url()).searchParams.get('subscription_id')).toBe('1')
  await fits()
  await page.goto('/sources')
  await expect(main.locator('article').filter({hasText: 'Инфраструктура'})).toContainText('429')
  await expect(main.getByRole('navigation', { name: 'Виды подписок' })).toHaveCount(0)
  await expect(main.locator('form[action="/sources/discover"]')).toHaveCount(0)
  await button(main, 'Добавить источник').click()
  await expect(dialog.locator('[name=kind]')).toHaveValue('section')
  const id = Date.now()
  const name = 'Раздел ' + id + 'длинноеназвание'.repeat(12)
  const host = `feed-${id}.example`
  const address = `https://${host}/private-marker`
  for (const [field, value] of Object.entries({ name, home_url: `https://${host}/`, host, path_prefix: '/bad//path', feed_url: address })) {
    await dialog.locator(`[name=${field}]`).fill(value)
  }
  await fits()
  await button(dialog, 'Добавить источник').click()
  await expect(dialog).toContainText('заново')
  await expect(dialog.locator('[name=feed_url]')).toHaveValue('')
  await expect(dialog.locator('[name=name]')).toHaveValue(name)
  await dialog.locator('[name=path_prefix]').fill('/team/')
  await dialog.locator('[name=feed_url]').fill(address)
  await button(dialog, 'Добавить источник').click()
  const row = main.locator('article').filter({ hasText: name })
  await expect(row).toContainText('На паузе')
  await button(row, 'Включить').click()
  await expect(row).toContainText('Ожидает первой проверки')
  await button(row, 'Пауза').click()
  await expect(row).toContainText('На паузе')
  await button(row, 'Подключить ленту').click()
  await dialog.locator('[name=feed_url]').fill(address + '/2')
  await button(dialog, 'Подключить').click()
  await expect(button(row, 'Включить')).toHaveCount(2)
  await button(row, 'Об источнике').press('Enter')
  await expect(dialog).toContainText(name)
  await fits()
  await page.keyboard.press('Escape')
  await button(row, 'Изменить источник').press('Enter')
  await dialog.locator('[name=question]').fill('Что изменилось?')
  await button(dialog, 'Сохранить').press('Enter')
  await expect(row).toContainText('Что изменилось?')
  const subscription = row.locator('.subscription').first()
  await button(subscription, 'Интервал').press('Enter')
  await dialog.locator('[name=interval_minutes]').fill('45')
  await button(dialog, 'Изменить общий интервал').press('Enter')
  await expect(subscription).toContainText('Каждые 45 мин')
  await button(subscription, 'Отсоединить').press('Enter')
  await button(dialog, 'Отсоединить').press('Enter')
  await expect(row.locator('.subscription')).toHaveCount(1)
  await expect(button(row, 'Включить')).toHaveCount(1)
  const archive = main.getByRole('link', { name: /^Архив/ })
  await archive.press('Enter')
  await expect(archive).toHaveAttribute('aria-current', 'page')
  await expect(row.locator('.subscription')).toHaveCount(1)
  await expect(row).toContainText('В архиве')
  await expect(button(row, 'Включить')).toHaveCount(0)
  await expect(button(row, 'Удалить навсегда')).toHaveCount(0)
  await fits()
  await main.locator('[name=q]').fill('Нет такого вопроса')
  await button(main, 'Применить').click()
  await expect(main.locator('.empty')).toContainText('В архиве ничего не найдено')
  await main.getByRole('link', { name: 'Сбросить' }).click()
  await expect(row).toContainText('В архиве')
  await button(row, 'Подключить ленту').click()
  await dialog.locator('[name=feed_url]').fill(address)
  await button(dialog, 'Подключить').click()
  await expect(button(row, 'Включить')).toHaveCount(2)
  expect(await page.evaluate(() => JSON.stringify([location.href, document.body.innerHTML, localStorage, sessionStorage]))).not.toContain('private-marker')
  await fits()
  await checkDirect(page, fits)
  await fits()
  await page.unroute('**/api/ui/v1/**')
  await checkReactions(page)
}

// Синтетическая библиотека предоставляет разделы. Для второго экрана подменяем только контракт браузера.
async function checkDirect(page, fits) {
  const active = { ID: '1', SubscriptionID: '91', Revision: '9007199254740993', Host: 'rss.example', Name: 'Новости', State: 'active', IntervalMinutes: 45, URLMask: false }
  const feeds = [active, { ...active, ID: '2', SubscriptionID: '92', State: 'paused' }, { ...active, ID: '3', SubscriptionID: '93', URLMask: true }]
  const result = { screen: 'direct_feeds', title: 'Подписки', data: {
    Candidates: [], Feeds: feeds, Query: '', State: '', Paging: { Page: 1, Size: 25, Total: feeds.length, HasNext: false },
  } }
  const calls = []
  const rss = 'https://rss.example/rss'
  const atom = 'https://rss.example/atom'
  const tag = '"feeds-unchanged"'
  const capabilities = { directFeeds: true, inbox: true, add: true }
  const shared = { ID: '31', FeedID: '1', Revision: '8', Host: active.Host, State: 'active', IntervalMinutes: 45, Blocked: false }
  await page.route('**/api/ui/v1/**', async route => {
    const request = route.request()
    const path = new URL(request.url()).pathname.slice('/api/ui/v1'.length)
    if (path === '/bootstrap') return route.fulfill({ json: { version: 1, csrf: 'mock', theme: 'auto', capabilities } })
    if (request.method() === 'GET') {
      const params = new URL(request.url()).searchParams
      const State = params.get('state') || ''
      if (params.get('kind') === 'section') {
        const Query = params.get('q') || ''
        const Paging = { Page: 1, Size: Number(params.get('size') || 25), Total: 1, HasNext: false }
        const sub = State === 'retired' ? { ...shared, ID: '32', State } : shared
        const Rules = [{ ID: '2', Revision: '3', Name: 'Команда', Question: 'team', Host: 'example.org', PathPrefix: '/team/', Subscriptions: [sub], Paging }]
        return route.fulfill({ json: { screen: 'sources', title: 'Источники', data: { Rules, State, Query, Paging, Archived: 1 } } })
      }
      const Feeds = feeds.filter(f => (f.State === 'retired') === (State === 'retired'))
      const Archived = feeds.filter(f => f.State === 'retired').length
      const Paging = { ...result.data.Paging, Total: Feeds.length }
      return route.fulfill({ json: { ...result, data: { ...result.data, Feeds, State, Archived, Paging } }, headers: { ETag: tag } })
    }
    const fields = Object.fromEntries(new URLSearchParams(request.postData()))
    calls.push([path, fields])
    if (path.startsWith('/sources/') && path !== '/sources/discover' || fields.kind === 'section') {
      if (path === '/sources/feeds/1/poll') shared.Blocked = true
      if (path === '/sources/feeds/1/unblock') shared.Blocked = false
      if (path === '/sources/feeds/1/interval') shared.IntervalMinutes = Number(fields.interval_minutes)
      return route.fulfill({ json: { target: '/sources?kind=section', message: 'Источник сохранён' } })
    }
    if (path === '/sources/discover') {
      if (fields.blog_url.endsWith('/empty')) return route.fulfill({ status: 422, json: { ...result, error: { message: 'Лента не найдена.' } } })
      if (fields.blog_url.endsWith('/busy')) return route.fulfill({ status: 429, json: { ...result, error: { message: 'Попробуйте позже.' } } })
      const Candidates = fields.blog_url.endsWith('/one') ? [rss] : [rss, atom]
      return route.fulfill({ json: { ...result, data: { ...result.data, Candidates } } })
    }
    if (path === '/sources' && fields.feed_url === rss) return route.fulfill({ json: { target: '/sources', message: 'Подписка №1 уже есть.' } })
    if (path === '/sources' && fields.feed_url.endsWith('/*')) return route.fulfill({ status: 422, json: { ...result, error: { message: 'Это адрес раздела, не ленты.' } } })
    if (path === '/feeds/1/pause') active.State = 'paused'
    if (path === '/feeds/1/enable') active.State = 'priming'
    if (path === '/feeds/1/poll') active.State = 'active'
    if (path === '/feeds/1/retire') active.State = 'retired'
    if (path === '/feeds/1/restore') active.State = 'paused'
    if (path === '/feeds/3/replace') return route.fulfill({ status: 422, json: { error: { code: 'invalid', message: 'Введите адрес заново.' } } })
    return route.fulfill({ json: { target: '/sources', message: 'Готово' } })
  })
  await page.goto('/sources')
  const rows = page.locator('main article')
  const dialog = page.getByRole('dialog')
  const button = (where, name) => where.getByRole('button', { name, exact: true })
  await expect(rows).toHaveCount(3)
  const kinds = page.getByRole('navigation', { name: 'Виды подписок' })
  await expect(kinds).toHaveCount(0)
  capabilities.sources = true
  await page.reload()
  await expect(kinds.getByRole('link', { name: 'Прямые подписки' })).toHaveAttribute('aria-current', 'page')
  await expect(button(rows.nth(1), 'Изменить')).toBeVisible()
  await expect(button(rows.nth(1), 'Включить')).toBeVisible()
  await expect(button(rows.nth(1), 'Пауза')).toHaveCount(0)
  await expect(button(rows.nth(2), 'Проверить сейчас')).toHaveCount(0)
  await rows.nth(2).locator('[name=feed_url]').fill('https://rss.example/private-marker')
  await rows.nth(2).locator('[name=confirm]').check()
  await button(rows.nth(2), 'Заменить адрес').click()
  await expect(page.getByRole('alert')).toContainText('заново')
  await expect(page.getByRole('alert')).toBeInViewport()
  await expect(rows.nth(2).locator('[name=feed_url]')).toHaveValue('')
  await expect(rows.nth(2).locator('[name=confirm]')).not.toBeChecked()
  await button(rows.first(), 'Импортировать текущий выпуск').click()
  await button(dialog, 'Импортировать текущий выпуск').click()
  expect(calls.length).toBe(1)
  await dialog.getByRole('checkbox').check()
  await button(dialog, 'Импортировать текущий выпуск').click()
  await expect(dialog).toHaveCount(0)
  await expect(page.getByRole('status')).toContainText('Готово')
  expect(calls[1]).toEqual(['/feeds/1/import', { revision: active.Revision, confirm: '1' }])
  await button(page, 'Найти ленту').click()
  await dialog.locator('[name=blog_url]').fill('https://rss.example/team/*')
  await button(dialog, 'Найти ленту').click()
  await expect(page.locator('[name=feed_url]:checked')).toHaveCount(0)
  await button(page, 'Отменить выбор').click()
  await expect(rows).toHaveCount(3)
  expect(calls.length).toBe(3)

  const find = async suffix => {
    await dialog.locator('[name=blog_url]').fill(`https://rss.example/${suffix}`)
    await button(dialog, 'Найти ленту').press('Enter')
  }
  await button(page, 'Найти ленту').press('Enter')
  await find('empty')
  await expect(dialog.getByRole('alert')).toHaveText('Лента не найдена.')
  await find('busy')
  await expect(dialog.getByRole('alert')).toHaveText('Попробуйте позже.')
  await find('one')
  const options = page.getByRole('radio', { name: /rss\.example/ })
  await expect(options).toBeChecked()
  await expect(options).toBeFocused()
  // При дубле список не меняется. Старый ETag вернул бы 304 вместо списка после выбора.
  const list = page.waitForRequest(r => r.method() === 'GET' && r.url().endsWith('/api/ui/v1/sources'))
  await button(page, 'Добавить и проверить').click()
  expect(await (await list).headerValue('if-none-match')).toBeNull()
  await expect(page.getByRole('status')).toContainText('уже есть')
  await expect(rows).toHaveCount(3)
  await expect(options).toHaveCount(0)
  expect(calls.at(-1)).toEqual(['/sources', { kind: 'direct', feed_url: rss, name: '', interval_minutes: '30', start: '1' }])

  await button(page, 'Найти ленту').press('Enter')
  await find('team/*')
  await expect(options).toHaveCount(2)
  await expect(options.first()).toBeFocused()
  await expect(options.first()).not.toBeChecked()
  await options.last().check()
  await button(page, 'Добавить на паузе').click()
  await expect(rows).toHaveCount(3)
  expect(calls.at(-1)).toEqual(['/sources', { kind: 'direct', feed_url: atom, name: '', interval_minutes: '30' }])

  const feed_url = 'https://rss.example/private-marker'
  await button(page, 'Новая подписка').press('Enter')
  await dialog.locator('[name=feed_url]').fill(feed_url + '/*')
  await dialog.locator('[name=name]').fill('Читаю')
  await dialog.locator('[name=interval_minutes]').fill('125')
  await button(dialog, 'Добавить на паузе').click()
  await expect(dialog.getByRole('alert')).toContainText('адрес раздела')
  await expect(dialog.locator('[name=feed_url]')).toHaveValue('')
  await expect(dialog.locator('[name=name]')).toHaveValue('Читаю')
  await expect(dialog.locator('[name=interval_minutes]')).toHaveValue('125')
  await dialog.locator('[name=feed_url]').fill(feed_url)
  await button(dialog, 'Добавить на паузе').press('Enter')
  await expect(dialog).toHaveCount(0)
  await expect(page.getByRole('status')).toContainText('Готово')
  expect(calls.at(-1)).toEqual(['/sources', { kind: 'direct', feed_url, name: 'Читаю', interval_minutes: '125' }])
  await button(rows.nth(1), 'Изменить').press('Enter')
  await dialog.locator('[name=name]').fill('Архив')
  await button(dialog, 'Сохранить').click()
  await expect(dialog).toHaveCount(0)
  expect(calls.at(-1)).toEqual(['/feeds/2/edit', { revision: active.Revision, name: 'Архив', interval_minutes: '45' }])
  await button(rows.first(), 'Пауза').press('Enter')
  await expect(rows.first()).toContainText('На паузе')
  await expect(button(rows.first(), 'Проверить сейчас')).toHaveCount(0)
  await button(rows.first(), 'Включить').press('Enter')
  await expect(rows.first()).toContainText('Ожидает первой проверки')
  await expect(button(rows.first(), 'Импортировать текущий выпуск')).toHaveCount(0)
  expect(calls.slice(-2)).toEqual(['pause', 'enable'].map(action => [`/feeds/1/${action}`, { revision: active.Revision }]))
  const confirmed = { confirm: '1' }
  for (const [id, label, action, fields] of [
    [1, 'Проверить сейчас', 'poll', confirmed],
    [1, 'Заменить адрес', 'replace', { feed_url, ...confirmed }],
    [1, 'Снять блокировку', 'unblock', confirmed],
    [1, 'Отписаться', 'retire', {}],
    [1, 'Восстановить', 'restore', { feed_url }],
  ]) {
    if (action === 'unblock') {
      Object.assign(active, { Blocked: true, Error: 'HTTP 403', ErrorCount: 1 })
      await page.reload()
      await expect(rows.first()).toContainText('Проверки заблокированы')
      await expect(button(rows.first(), 'Импортировать текущий выпуск')).toHaveCount(0)
    }
    if (action === 'restore') {
      await expect(rows).toHaveCount(2)
      const archive = page.getByRole('link', { name: /Архив 1/ })
      await archive.press('Enter')
      await expect(archive).toHaveAttribute('aria-current', 'page')
      expect(new URL(page.url()).searchParams.get('kind')).toBe('direct')
      await expect(rows).toHaveCount(1)
      await expect(rows).toContainText('В архиве')
      await expect(button(rows, 'Снять блокировку')).toHaveCount(0)
      await expect(button(page, 'Новая подписка')).toHaveCount(0)
      await expect(rows.getByRole('link', { name: 'Показать находки' })).toHaveAttribute('href', '/inbox?subscription_id=91&state=all')
      await fits()
    }
    const trigger = button(rows.nth(id - 1), label)
    const count = calls.length
    await trigger.press('Enter')
    await expect(dialog).toBeVisible()
    await fits()
    await page.keyboard.press('Escape')
    await expect(trigger).toBeFocused()
    await trigger.press('Enter')
    if (fields.feed_url) await dialog.locator('[name=feed_url]').fill(feed_url)
    if (fields.confirm) await dialog.getByRole('checkbox').check()
    await button(dialog, label).press('Enter')
    await expect(dialog).toHaveCount(0)
    await expect(page.getByRole('status')).toContainText('Готово')
    expect(calls.slice(count)).toEqual([[`/feeds/${id}/${action}`, { revision: active.Revision, ...fields }]])
    expect(await page.evaluate(() => JSON.stringify([location.href, document.body.innerHTML, localStorage, sessionStorage]))).not.toContain('private-marker')
  }
  await expect(rows).toHaveCount(3)
  await expect(rows.first()).toContainText('На паузе')
  await page.getByRole('link', { name: /Архив 0/ }).click()
  await expect(page.locator('.empty')).toContainText('Архив пока пуст')
  await page.getByRole('link', { name: 'Текущие' }).click()
  await kinds.getByRole('link', { name: 'Источники' }).press('Enter')
  await expect(kinds.getByRole('link', { name: 'Источники' })).toHaveAttribute('aria-current', 'page')
  await expect(rows.getByRole('link', { name: 'Показать находки' })).toHaveAttribute('href', '/inbox?subscription_id=31&state=all')
  await expect(rows.locator('form[action="/subscriptions/31/pause"]')).toHaveCount(1)
  const main = page.locator('main')
  await button(main, 'Добавить источник').press('Enter')
  for (const [field, value] of Object.entries({ name: 'Команда', home_url: 'https://example.org/', host: 'example.org', path_prefix: '/team/' })) {
    await dialog.locator(`[name=${field}]`).fill(value)
  }
  await button(dialog, 'Добавить источник').press('Enter')
  await expect(page.getByRole('status')).toContainText('Источник сохранён')
  expect(calls.at(-1)).toEqual(['/sources', expect.objectContaining({ kind: 'section', feed_url: '' })])
  await main.getByRole('searchbox', { name: 'Вопрос' }).fill('team')
  await main.locator('select[name=state]').selectOption('active')
  await main.locator('select[name=size]').selectOption('10')
  await button(main, 'Применить').click()
  await expect(main.getByRole('link', { name: 'Сбросить' })).toBeVisible()
  const filtered = page.url()
  expect(Object.fromEntries(new URL(filtered).searchParams)).toEqual({ kind: 'section', q: 'team', state: 'active', size: '10' })
  for (const [action, label] of [['poll', 'Проверить сейчас'], ['unblock', 'Снять блокировку'], ['interval', 'Интервал']]) {
    await button(rows, label).press('Enter')
    if (action === 'interval') await dialog.locator('[name=interval_minutes]').fill('55')
    else await dialog.getByRole('checkbox').check()
    await button(dialog, action === 'interval' ? 'Изменить общий интервал' : label).press('Enter')
    await expect(dialog).toHaveCount(0)
    await expect(page.getByRole('status')).toContainText('Источник сохранён')
    await expect(page).toHaveURL(filtered)
    expect(calls.at(-1)).toEqual([`/sources/feeds/1/${action}`, { revision: '8', ...(action === 'interval' ? { interval_minutes: '55' } : confirmed) }])
  }
  await expect(rows).toContainText('Каждые 55 мин')
  await main.getByRole('link', { name: /^Архив/ }).press('Enter')
  await expect(rows).toContainText('В архиве')
  await main.getByRole('searchbox', { name: 'Вопрос' }).fill('team')
  await button(main, 'Применить').click()
  await main.getByRole('link', { name: 'Сбросить' }).press('Enter')
  await expect(main.getByRole('link', { name: 'Сбросить' })).toHaveCount(0)
  expect(Object.fromEntries(new URL(page.url()).searchParams)).toEqual({ kind: 'section', state: 'retired', size: '10' })
  await expect(rows.getByRole('link', { name: 'Показать находки' })).toHaveAttribute('href', '/inbox?subscription_id=32&state=all')
  await button(rows, 'Подключить ленту').press('Enter')
  await dialog.locator('[name=feed_url]').fill(feed_url)
  await button(dialog, 'Подключить').press('Enter')
  await expect(rows).toContainText('Включена')
  expect(calls.at(-1)).toEqual(['/sources/2/subscriptions', { revision: '3', feed_url, interval_minutes: '30' }])
  await expect(page).toHaveURL('/sources?kind=section')
  await fits()
  await kinds.getByRole('link', { name: 'Прямые подписки' }).press('Enter')
  await expect(rows).toHaveCount(3)
  Object.assign(capabilities, { readOnly: true, add: false })
  await page.reload()
  await expect(rows).toHaveCount(3)
  await expect(page.locator('main form[method=post]')).toHaveCount(0)
  await expect(button(page, 'Новая подписка')).toHaveCount(0)
  await expect(button(page, 'Найти ленту')).toHaveCount(0)
  await expect(button(rows.first(), 'Изменить')).toHaveCount(0)
  await expect(button(rows.nth(1), 'Восстановить')).toHaveCount(0)
  await expect(rows.first().getByRole('link', { name: 'Показать находки' })).toHaveAttribute('href', '/inbox?subscription_id=91&state=all')
}

// В SQLite нет оценок. Оставляем настоящую выдачу, добавляем право и имитируем изменение отметки.
async function checkReactions(page) {
  const api = '/api/ui/v1'
  const calls = []
  const path = '/inbox?state=all&size=10'
  const bootstrap = await (await page.request.get(api + '/bootstrap')).json()
  bootstrap.capabilities.reactions = true
  const inbox = await (await page.request.get(api + path)).json()
  inbox.data.Reactions = true
  const item = inbox.data.Items[0]
  const origins = item.Feeds
  Object.assign(item, { Feeds: [], OriginRemoved: true })
  Object.assign(inbox.data.Items[1], { Feeds: [], OriginRemoved: false })
  await page.route(api + '/**', async route => {
    const request = route.request()
    if (request.method() === 'POST') {
      const fields = Object.fromEntries(new URLSearchParams(request.postData()))
      calls.push([new URL(request.url()).pathname, fields])
      item.Reaction = fields.reaction
      return route.fulfill({ json: { target: '/inbox', message: 'Отметка сохранена' } })
    }
    if (request.url().endsWith('/bootstrap')) return route.fulfill({ json: bootstrap })
    const q = new URL(request.url()).searchParams
    const second = q.get('subscriptions') === '2'
    const Subscriptions = Array.from({ length: second ? 1 : 25 }, (_, i) => ({ ID: String(second ? 26 : i + 1), Name: `Лента ${i + 1}` }))
    const Options = { Page: second ? 2 : 1, Size: 25, Total: 26, HasNext: !second }
    const Paging = { ...inbox.data.Paging, Page: Number(q.get('page') || 1) }
    const Items = q.get('subscription_id') === '999' ? [] : inbox.data.Items
    await route.fulfill({ json: { ...inbox, data: { ...inbox.data, Options, Subscriptions, Paging, Items,
      State: q.get('state') || 'new', Sort: q.get('sort') || 'seen',
      Query: q.get('q') || '', Reaction: q.get('reaction') || '', SubscriptionID: q.get('subscription_id') || '' } } })
  })
  await page.goto(path)
  const row = page.locator('main article').first()
  const like = row.getByRole('button', { name: 'Нравится', exact: true })
  await expect(page.getByText('Удалённая подписка', { exact: true })).toHaveCount(1)
  await expect(row).toContainText('Удалённая подписка')
  await expect(row.locator('a[href*="subscription_id"]')).toHaveCount(0)
  await row.getByRole('button', { name: 'Подробности' }).click()
  await expect(page.getByRole('dialog')).toContainText('Удалённая подписка')
  await page.keyboard.press('Escape')
  await expect(like).toHaveAttribute('aria-pressed', 'false')
  for (const [label, expected, next] of [['Нравится', 'none', 'like'], ['Не нравится', 'like', 'dislike'], ['Снять отметку', 'dislike', 'none']]) {
    const action = row.getByRole('button', { name: label, exact: true })
    await action.press('Enter')
    if (next === 'none') await expect(action).toHaveCount(0)
    else await expect(action).toHaveAttribute('aria-pressed', 'true')
    expect(calls.splice(0)).toEqual([[`${api}/inbox/${item.ID}/reaction`, { expected, reaction: next }]])
    await expect(page).toHaveURL(path)
  }

  await expect(row).toContainText('Удалённая подписка')
  for (const [state, sort] of [['saved', 'source'], ['skipped', 'published'], ['new', 'seen']]) {
    item.ArticleID = state === 'saved' ? 'a'.repeat(64) : ''
    item.Decision = state === 'skipped' ? 'skipped' : 'new'
    const next = `/inbox?state=${state}&sort=${sort}&size=10&page=2`
    await page.goto(next)
    await expect(row).toContainText('Удалённая подписка')
    await expect(page.locator('.pager [rel=prev]')).toHaveAttribute('href', next.replace('page=2', 'page=1'))
    await expect(row.locator('.badge')).toHaveText({ saved: 'В библиотеке', skipped: 'Пропущено', new: 'Новая' }[state])
  }
  Object.assign(item, { Feeds: origins, OriginRemoved: false })
  await page.goto(path)
  await expect(row).toContainText('Из лент:')
  await expect(row).not.toContainText('Удалённая подписка')
  const query = page.getByRole('searchbox', { name: 'Название или автор' })
  await query.fill('Черновик')
  const filters = page.getByRole('button', { name: 'Фильтры' })
  await filters.press('Enter')
  const dialog = page.getByRole('dialog', { name: 'Фильтры' })
  const subscription = dialog.locator('select[name=subscription_id]')
  const reaction = dialog.getByLabel('Отметка')
  await reaction.selectOption('like')
  await subscription.selectOption('9')
  await page.route('**/api/ui/v1/inbox?*subscriptions=2', route => route.fulfill({ status: 503,
    json: { error: { message: 'Не удалось получить подписки.' } } }), { times: 1 })
  await dialog.locator('[rel=next]').press('Enter')
  await expect(dialog.getByRole('alert')).toHaveText('Не удалось получить подписки.')
  await expect(page).toHaveURL(path)
  await expect(subscription).toHaveValue('9')
  await expect(reaction).toHaveValue('like')
  await dialog.locator('[rel=next]').press('Enter')
  await expect(dialog.getByRole('alert')).toHaveCount(0)
  await expect(dialog.getByRole('option', { name: /№26$/ })).toBeAttached()
  await expect(subscription).toBeFocused()
  await expect(subscription).toHaveValue('9')
  await expect(reaction).toHaveValue('like')
  await expect(query).toHaveValue('Черновик')
  await expect(page).toHaveURL(path + '&subscriptions=2')
  await page.keyboard.press('Escape')
  await expect(filters).toBeFocused()
  await filters.press('Enter')
  await expect(reaction).toHaveValue('')
  await expect(subscription).toHaveValue('')
  await subscription.selectOption('26')
  await dialog.getByLabel('Номер страницы').fill('1')
  await dialog.getByLabel('Номер страницы').press('Enter')
  await expect(dialog.getByRole('option', { name: /№25$/ })).toBeAttached()
  await expect(subscription).toHaveValue('26')
  await dialog.getByRole('button', { name: 'Применить' }).click()
  await expect(dialog).toHaveCount(0)
  await expect(page.locator('.applied')).toContainText('Подписка №26')
  await expect(query).toHaveValue('Черновик')
  await filters.press('Enter')
  await dialog.locator('[rel=next]').press('Enter')
  await expect(subscription).toBeFocused()
  await expect(subscription).toHaveValue('26')
  await dialog.getByRole('button', { name: 'Применить' }).click()
  await expect(dialog).toHaveCount(0)
  await filters.press('Enter')
  await dialog.getByRole('button', { name: 'Применить' }).click()
  await expect(dialog).toHaveCount(0)
  expect(calls).toHaveLength(0)

  await page.goto(path + '&subscription_id=999')
  await expect(page.locator('.empty')).toContainText('Публикаций не найдено')
  await filters.press('Enter')
  await expect(subscription).toHaveValue('999')
  await expect(subscription.getByRole('option', { name: /№999$/ })).toHaveCount(0)
  await dialog.getByRole('button', { name: 'Применить' }).click()
  await expect(dialog).toHaveCount(0)
  await expect(page.locator('.empty')).toContainText('Публикаций не найдено')
  expect(new URL(page.url()).searchParams.get('subscription_id')).toBe('999')
}
