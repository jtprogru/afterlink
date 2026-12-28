import { expect } from '@playwright/test'

// В демобиблиотеке нет прямых подписок. Реальная запись через Nginx — в spa-nginx.mjs.
export async function check(page) {
  const api = '/api/ui/v1'
  const archive = '/sources?state=retired&q=rss&size=10&page=2'
  const ID = '9007199254740993'
  const path = `/feeds/${ID}/delete`
  const feed = { ID, SubscriptionID: '42', Name: 'rss' + 'Название'.repeat(60), Host: 'rss.example', State: 'retired', URLMask: false, IntervalMinutes: 30 }
  const preview = { ID, Name: feed.Name, Host: feed.Host, Observations: 27, Total: 5, Removed: 1, Shared: 1,
    KeptArticle: 1, KeptSkipped: 1, KeptReaction: 1 }
  const capabilities = { directFeeds: true, deleteArticle: true, deleteFeed: false }
  const posts = []
  let get = 200, post = 200, reads = 0, gone = false, sessions = 0
  await page.route(api + '/**', async route => {
    const request = route.request()
    const url = new URL(request.url())
    if (url.pathname === api + '/bootstrap') return route.fulfill({ json: { version: 1, csrf: `session-${++sessions}`, theme: 'auto', capabilities } })
    if (url.pathname === api + '/sources') {
      const Feeds = gone ? Array.from({ length: 10 }, (_, i) => ({ ...feed, ID: String(i + 1) })) : [feed]
      return route.fulfill({ json: { screen: 'direct_feeds', title: 'Архив подписок', data: {
        Feeds, Candidates: [], State: 'retired', Query: 'rss', Archived: gone ? 12 : 13,
        Paging: { Page: gone ? 1 : 2, Size: 10, Total: gone ? 10 : 11, HasNext: false },
      } } })
    }
    expect(url.pathname + url.search).toBe(api + path)
    if (request.method() === 'GET') {
      reads++
      if (get === 200) return route.fulfill({ json: { screen: 'feed_delete', data: { ...preview, Token: `secret-${reads}` } } })
      return route.fulfill({ status: get, json: { error: { message: 'Не удалось получить расчёт.' } } })
    }
    posts.push([request.headers()['x-csrf-token'], Object.fromEntries(new URLSearchParams(request.postData()))])
    if (post === 0) return route.abort('connectionreset')
    if (post !== 200) return route.fulfill({ status: post, json: { error: { code: post === 500 ? 'unknown' : 'error', message: 'Отказ.' } } })
    return route.fulfill({ json: { target: '/sources?state=retired', message: 'Подписка удалена.' } })
  })
  const row = page.locator(`#feed-${ID}`)
  const trigger = page.getByRole('button', { name: /^Удалить навсегда/ })
  const dialog = page.getByRole('dialog')
  const submit = dialog.getByRole('button', { name: 'Удалить навсегда', exact: true })
  const check = dialog.getByRole('checkbox')
  const retry = dialog.getByRole('button', { name: 'Проверить заново' })
  const alert = dialog.getByRole('alert')
  const open = async () => {
    await trigger.press('Enter')
    await expect(check).not.toBeChecked()
    await expect(dialog).toContainText(ID)
    await expect(dialog).toContainText(feed.Name)
    await expect(dialog).toContainText(feed.Host)
  }
  const confirm = async () => {
    const session = `session-${sessions}`
    const token = `secret-${reads}`
    await check.press('Space')
    await submit.press('Enter')
    await expect.poll(() => posts.length).toBe(1)
    expect(posts.shift()).toEqual([session, { confirm: '1', token }])
  }
  await page.goto(archive)
  await expect(row).toBeVisible()
  await expect(trigger).toHaveCount(0)
  Object.assign(capabilities, { deleteFeed: true, deleteArticle: false, readOnly: true })
  await page.reload()
  await expect(row).toBeVisible()
  await expect(trigger).toHaveCount(0)
  capabilities.readOnly = false
  await page.reload()
  get = 503
  await trigger.press('Enter')
  await expect(alert).toContainText('временно')
  await expect(submit).toHaveCount(0)
  get = 200
  await retry.click()
  await expect(check).not.toBeChecked()
  await expect(dialog.getByRole('button', { name: 'Закрыть' })).toBeFocused()
  for (const text of ['Всего находок: 5', 'Удалится 1 находка', 'Останутся с другими подписками: 1', 'Останутся без подписок: 3',
    'Со статьёй: 1', 'Пропущенные: 1', 'С отметкой: 1', 'Наблюдений: 27', 'Статьи не удалятся']) await expect(dialog).toContainText(text)
  expect(await dialog.evaluate(el => [el, document.documentElement].every(e => e.scrollWidth <= e.clientWidth + 1))).toBe(true)
  await submit.press('Enter')
  await expect(check).not.toBeChecked()
  await page.keyboard.press('Escape')
  await expect(trigger).toBeFocused()
  expect(posts).toHaveLength(0)
  await open()
  await check.check()
  await dialog.getByRole('button', { name: 'Отмена' }).click()
  await expect(trigger).toBeFocused()
  await open()
  post = 403
  const old = sessions
  await confirm()
  await expect(alert).toContainText('Подтверждение')
  expect(sessions).toBe(old + 1)
  await expect(check).toHaveCount(0)
  await retry.click()
  await expect(check).not.toBeChecked()
  post = 409
  Object.assign(preview, { Total: 0, Removed: 0, Shared: 0, KeptArticle: 0, KeptSkipped: 0, KeptReaction: 0 })
  await confirm()
  await expect(alert).toContainText('изменил')
  await expect(dialog).toContainText('Удалится 0 находок')
  await expect(dialog).toContainText('Наблюдений: 27')
  await expect(check).not.toBeChecked()
  await expect(alert).toBeInViewport()
  post = 503
  const before = reads
  await confirm()
  await expect(alert).toContainText('временно')
  await expect(check).toHaveCount(0)
  expect(reads).toBe(before)
  await retry.click()
  await expect(check).not.toBeChecked()
  post = 0
  await confirm()
  await expect(alert).toContainText('в архиве')
  await expect(check).not.toBeChecked()
  post = 500
  get = 503
  await confirm()
  await expect(alert).toContainText('Результат удаления неизвестен')
  await expect(check).toHaveCount(0)
  get = 200
  await retry.click()
  await expect(check).not.toBeChecked()
  for (const [status, probe, text] of [[409, 409, 'уже не в архиве'], [0, 409, 'уже не в архиве'], [0, 404, 'не найдена'], [404, 200, 'не найдена']]) {
    post = status
    get = probe
    const count = reads
    await confirm()
    await expect(dialog).toHaveCount(0)
    await expect(page.getByRole('status')).toContainText(text)
    await expect(page).toHaveURL(archive)
    expect(reads).toBe(count + (status === 404 ? 0 : 1))
    get = 200
    await open()
  }
  post = 200
  gone = true
  await confirm()
  await expect(page).toHaveURL(archive.replace('page=2', 'page=1'))
  await expect(page.getByRole('status')).toContainText('Подписка удалена')
  await expect(page.getByRole('link', { name: /Архив 12/ })).toHaveAttribute('aria-current', 'page')
  await expect(page.getByRole('searchbox', { name: 'Название подписки' })).toHaveValue('rss')
  await expect(row).toHaveCount(0)
  await expect(page.locator('main')).toBeFocused()
  expect(posts).toHaveLength(0)
  expect(await page.evaluate(() => JSON.stringify([location.href, localStorage, sessionStorage, history.state]))).not.toContain('secret-')
}
