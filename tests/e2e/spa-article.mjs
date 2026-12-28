import { expect } from '@playwright/test'
import { createHash } from 'node:crypto'

export async function check(page) {
  const api = '/api/ui/v1'
  const path = '/articles/' + createHash('sha256').update('habr.com:1').digest('hex')
  const dialog = page.locator('dialog[open]')
  const fits = async () => expect(await page.evaluate(() =>
    [document.documentElement, ...document.querySelectorAll('dialog[open]')]
      .every(el => el.scrollWidth <= el.clientWidth + 1 && el.getBoundingClientRect().right <= innerWidth + 1)
  )).toBe(true)
  const card = page.locator('#article')
  const openUpload = () => card.getByRole('button', { name: 'Загрузить HTML из браузера' }).press('Enter')
  await page.goto(`${path}?size=10#snapshot-1`)
  await expect(card.locator('h1')).toContainText('Проверка API 01')
  await expect(card.locator('#snapshot-1')).toContainText('Только HTML')
  await expect(card.locator('#snapshot-2')).toContainText('Текущая')
  await expect(card.locator('form[action$="/delete"]')).toHaveCount(0)
  for (const view of ['grid', 'compact', 'list']) {
    await card.locator(`.views [value=${view}]`).check()
    await fits()
  }
  await card.getByRole('link', { name: 'Читать версию №1', exact: true }).press('Enter')
  const reader = page.locator('.reading')
  await expect(reader).toContainText('Версия №1')
  await expect(reader.locator('.prose')).toContainText('CI/CD error_budget')
  await expect(reader.locator('.prose script, .prose iframe, .prose [onclick], .prose [srcset]')).toHaveCount(0)
  const image = reader.getByRole('img', { name: 'Схема' })
  await expect(image).toHaveAttribute('src', new RegExp(`^${api}${path}/snapshots/1/assets/`))
  await expect.poll(() => image.evaluate(img => img.naturalWidth)).toBe(1)
  await reader.getByRole('radio', { name: 'Крупный шрифт' }).check()
  await expect(reader.locator('.prose')).toHaveCSS('font-size', '22px')
  for (const selector of ['pre', 'table']) {
    const area = reader.locator(`.prose ${selector}`)
    await area.focus()
    await expect(area).toBeFocused()
    expect(await area.evaluate(el => el.scrollWidth > el.clientWidth)).toBe(true)
  }
  await expect(reader.getByRole('link', { name: 'Скачать Markdown' })).toHaveCount(0)
  await expect(reader.getByRole('link', { name: 'Скачать HTML' })).toHaveAttribute('href', `${api}${path}/snapshots/1/files/html`)
  await fits()
  await reader.getByRole('link', { name: 'К истории версий' }).click()
  await expect(page).toHaveURL(new RegExp(`${path}.*#snapshot-1$`))
  await expect(card.locator('#snapshot-1')).toBeVisible()
  const download = page.waitForEvent('download')
  await card.locator('#snapshot-2 a[download][href$="/md"]').click()
  expect((await download).url()).toContain(`${api}${path}/snapshots/2/files/md`)
  await page.goto(path + '?snapshot_id=1')
  await expect(card).toContainText('Редакция изменилась')
  await expect(card.locator('form[method="post"]')).toHaveCount(0)
  await card.getByRole('link', { name: 'Открыть текущую карточку' }).click()
  await openUpload()
  await fits()
  const upload = async (buffer, code) => {
    const input = dialog.locator('input[type=file]')
    await input.setInputFiles({ name: 'PRIVATE.html', mimeType: 'text/html', buffer: Buffer.from(buffer) })
    const response = page.waitForResponse(r => r.url().endsWith('/html') && r.request().method() === 'POST')
    await dialog.getByRole('button', { name: 'Обновить из файла' }).press('Enter')
    const res = await response
    if (!code) {
      expect(res.status()).toBe(200)
      await expect(dialog).toHaveCount(0)
      return
    }
    expect(res.status()).toBe(code === 'too_large' ? 413 : 422)
    // Chromium вытесняет тело ответа из кэша инспектора при отправке 20 МиБ.
    if (code === 'too_large') await expect(dialog.getByRole('alert')).toContainText('20 МиБ')
    else {
      const { error } = await res.json()
      expect(error.code).toBe(code)
      expect(error.message).not.toContain('PRIVATE')
      await expect(dialog.getByRole('alert')).toContainText(error.message)
    }
    await expect(input).toHaveValue('')
    await fits()
  }
  for (const [raw, code] of [
    [[255], 'html_utf8'], ['PK\x03\x04PRIVATE', 'html_format'], ['<p>PRIVATE</p>', 'html_unverified'],
    ['<article data-article-id="2">', 'html_mismatch'], ['<article data-article-id="1"><h1>PRIVATE</h1>', 'html_empty'],
    ['<div>'.repeat(150), 'html_limit'], [Buffer.alloc(20 * 1024 * 1024 + 1), 'too_large'],
  ]) await upload(raw, code)
  await page.keyboard.press('Escape')
  await expect(card.locator('#snapshot-2')).toContainText('Текущая')

  const bootstrap = await page.request.get(`${api}/bootstrap`)
  const { csrf } = await bootstrap.json()
  const add = async url => {
    const res = await page.request.post(`${api}/articles`, {
      headers: { Origin: new URL(bootstrap.url()).origin, 'Sec-Fetch-Site': 'same-origin', 'X-CSRF-Token': csrf }, form: { url },
    })
    expect(res.ok()).toBe(true)
    await page.goto((await res.json()).target)
    await openUpload()
  }
  const medium = 'https://medium.com/abc123456789'
  await add(medium)
  await upload(`<link rel="canonical" href="${medium}"><article class="paywall">PRIVATE</article>`, 'html_restricted')
  await page.keyboard.press('Escape')
  const number = Date.now()
  await add(`https://habr.com/ru/articles/${number}/`)
  await upload(`<article data-article-id="${number}"><h1>Текст</h1><div id="post-content-body">Первая публикация</div></article>`)
  await expect(card).toContainText('Сохранена · Из браузера')
  await expect(card).not.toContainText('В очереди')
  await expect(card.getByRole('button', { name: 'Пересобрать Markdown' })).toBeVisible()
  await expect(card.getByRole('link', { name: 'Читать', exact: true })).toHaveAttribute('href', /snapshot_id=1$/)
  await checkDeleteDialog(page, api, path, fits)
}

// В одноразовой библиотеке нет удаления. Проверяем диалог отдельно от серверного TestUIArticleDelete.
async function checkDeleteDialog(page, api, path, fits) {
  const patch = async (route, update) => {
    const response = await route.fetch()
    const json = await response.json()
    update(json)
    await route.fulfill({ response, json })
  }
  let canDelete = true, readOnly = false
  await page.route(`${api}/bootstrap`, route => patch(route, b => {
    b.capabilities.deleteArticle = canDelete
    if (readOnly) Object.assign(b.capabilities, { readOnly: true, add: false, processing: false, sources: false })
  }))
  await page.route(api + path, route => patch(route, p => {
    Object.assign(p.data, { CanDelete: canDelete, RequiresSeq: true, Seq: '9007199254740993' })
  }))
  const requests = []
  let failure = [409, 'conflict', 'Состояние изменилось.']
  await page.route(`${api}${path}/delete`, async route => {
    requests.push(Object.fromEntries(new URLSearchParams(route.request().postData())))
    const [status, code, message] = failure
    await route.fulfill({ status, json: { error: { code, message } } })
  })
  await page.goto(path)
  const trigger = page.getByRole('button', { name: 'Удалить статью из библиотеки' })
  const dialog = page.getByRole('dialog', { name: 'Удалить статью из библиотеки' })
  const remove = dialog.getByRole('button', { name: 'Удалить статью навсегда' })
  const confirm = dialog.getByRole('checkbox')
  await trigger.press('Enter')
  await fits()
  await remove.click()
  await expect(confirm).toBeFocused()
  await confirm.check()
  await page.keyboard.press('Escape')
  await expect(trigger).toBeFocused()
  await trigger.press('Enter')
  await expect(confirm).not.toBeChecked()
  expect(requests).toEqual([])
  await confirm.check()
  await remove.press('Enter')
  await expect(dialog).toContainText('Состояние изменилось.')
  await expect(confirm).not.toBeChecked()
  expect(requests).toEqual([{ confirm: '1', seq: '9007199254740993', snapshot_id: '2', last_job_id: '1' }])
  for (failure of [[429, 'rate_limit', 'Повторите позже.'], [503, 'unavailable', 'Служба недоступна.']]) {
    await confirm.check()
    await remove.press('Enter')
    await expect(dialog.getByRole('alert')).toHaveText(failure[2])
    await expect(confirm).not.toBeChecked()
    await fits()
  }
  // При отключении удаления Go больше не регистрирует маршрут POST.
  canDelete = false
  failure = [404, 'not_found', 'Операция недоступна.']
  await confirm.check()
  await remove.press('Enter')
  await expect(page.getByRole('alert')).toContainText(failure[2])
  await expect(dialog).toHaveCount(0)
  await expect(trigger).toHaveCount(0)
  await expect(page.locator('#article h1')).toBeVisible()
  expect(requests).toHaveLength(4)

  // Смена прав между открытием формы и подтверждением. В старом DTO ещё разрешена загрузка.
  canDelete = true
  await page.reload()
  await trigger.press('Enter')
  canDelete = false
  readOnly = true
  failure = [403, 'forbidden', 'Разрешено только чтение.']
  await confirm.check()
  await remove.press('Enter')
  await expect(page.getByText('Только чтение', { exact: true })).toBeVisible()
  await expect(page.locator('form[method=post]')).toHaveCount(0)
  await page.locator('#article .leadActions').getByRole('button', { name: 'Ещё' }).press('Enter')
  await expect(page.locator('#article [href="#upload-html"], #article [href="#delete-article"]')).toHaveCount(0)
  expect(requests).toHaveLength(5)

  // В отличие от обычного 503, ссылка уже удалена. Второго подтверждения быть не должно.
  canDelete = true
  readOnly = false
  await page.reload()
  failure = [503, 'cleanup_pending', 'Ссылка удалена, но удаление файлов не подтверждено.']
  await trigger.press('Enter')
  await confirm.check()
  await remove.press('Enter')
  await expect(page).toHaveURL(/\/catalog$/)
  await expect(page.getByRole('status').filter({ hasText: failure[2] })).toBeVisible()
  await expect(page.locator('#article, #delete-article')).toHaveCount(0)
  await fits()
  expect(requests).toHaveLength(6)
}
