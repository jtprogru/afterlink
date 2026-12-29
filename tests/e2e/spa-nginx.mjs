// Только из docker-pg-smoke: временные порты, проверенная сессия из контейнера.
import { chromium, expect } from '@playwright/test'
import { execFileSync } from 'node:child_process'
import assert from 'node:assert/strict'

const origin = `http://127.0.0.1:${process.env.AFTERLINK_PORT}`
assert.match(process.env.COMPOSE_PROJECT_NAME, /^afterlink-run-[0-9a-f]{16}$/)
assert.equal(process.env.AL_STAND, process.env.COMPOSE_PROJECT_NAME)
assert.equal(process.env.PGDATABASE, 'afterlink_slice')
const api = '/api/ui/v1'
const session = await fetch(origin+api+'/bootstrap', { headers:{cookie:process.env.SMOKE_COOKIE} })
const {csrf,capabilities} = await session.json()
assert.ok(csrf && csrf===process.env.SMOKE_TOKEN)
const browser = await chromium.launch({args:['--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1']})
try {
  const errors = []
  const page = await browser.newPage({baseURL:origin,viewport:{width:320,height:680},colorScheme:'dark'})
  page.setDefaultTimeout(10000)
  await page.route('**/*', route=>{
    if(new URL(route.request().url()).origin===origin) return route.continue()
    errors.push('внешний запрос');return route.abort()
  })
  page.on('pageerror',err=>errors.push(err.message))
  page.on('console',m=>{if(m.text().includes('Content Security Policy')) errors.push(m.text())})
  for(const path of ['/','/catalog','/catalog?missing=1','/collection','/inbox','/sources','/search','/processing',process.env.SMOKE_ARTICLE+'/snapshots/1/read']) {
    await page.goto(path)
    await expect(page.locator('main h1')).toHaveCount(1)
    await expect(page.locator('main [role=alert]')).toHaveCount(0)
    expect(await page.evaluate(()=>document.documentElement.scrollWidth-innerWidth),path).toBeLessThanOrEqual(1)
  }
  await page.reload()
  await expect(page.locator('.prose')).toContainText('свежесть данных')
  await page.goto('/sources')
  const button = (where,name)=>where.getByRole('button',{name,exact:true})
  const dialog = page.getByRole('dialog')
  if(!capabilities.deleteArticle){
    await button(page,'Добавить статью').press('Enter')
    const input=dialog.getByLabel('Ссылка на статью')
    await input.fill('https://habr.com/ru/articles/42/')
    // Настоящий перезапуск, пока страница со старой сессией остаётся открытой.
    execFileSync('make',['docker-api-up'],{stdio:'inherit'})
    let posts=0
    page.on('request',r=>{if(r.method()==='POST') posts++})
    await input.press('Enter')
    await expect(dialog.getByRole('alert')).toContainText('сессию')
    await expect(input).toHaveValue('https://habr.com/ru/articles/42/')
    expect(posts).toBe(1)
    await input.press('Enter')
    await expect(page.getByRole('status')).toContainText('Уже в библиотеке')
    expect(posts).toBe(2)
    await expect(page.locator('#delete-article')).toHaveCount(0)
  }
  // С той же лентой до и после выдачи прав на удаление статей. Работник не опрашивает подписку на паузе.
  expect(capabilities.deleteFeed).toBe(true)
  await page.goto('/sources')
  await button(page,'Новая подписка').press('Enter')
  await dialog.locator('[name=feed_url]').fill('https://synthetic.example/private-marker')
  await dialog.locator('[name=name]').fill('Тест Nginx')
  await button(dialog,'Добавить на паузе').click()
  const row=page.locator('main article').filter({hasText:'Тест Nginx'})
  await expect(row).toContainText('На паузе')
  await button(row,'Изменить').click()
  await dialog.locator('[name=name]').fill('Переименовано')
  await button(dialog,'Сохранить').click()
  await expect(page.locator('main')).toContainText('Переименовано')
  expect(await page.content()).not.toContain('private-marker')
  const renamed=page.locator('main article').filter({hasText:'Переименовано'})
  await expect(button(renamed,'Удалить навсегда')).toHaveCount(0)
  await button(renamed,'Отписаться').press('Enter')
  await button(dialog,'Отписаться').press('Enter')
  await expect(renamed).toHaveCount(0)
  const archive='/sources?state=retired&q=Переименовано'
  await page.goto(archive)
  await button(renamed,'Удалить навсегда').press('Enter')
  await expect(dialog).toContainText('Удалится 0 находок')
  await expect(dialog).toContainText('synthetic.example')
  expect(await page.content()).not.toContain('private-marker')
  const {data:{Feeds:[feed]}}=await (await page.request.get(api+archive)).json()
  const path=api+`/feeds/${feed.ID}/delete`
  const {csrf:sessionToken}=await (await page.request.get(api+'/bootstrap')).json()
  const headers={origin,'sec-fetch-site':'same-origin','x-csrf-token':sessionToken}
  // Другая вкладка изменила имя, но не числа в расчёте.
  const edit=await page.request.post(api+`/feeds/${feed.ID}/edit`,{headers,form:{revision:feed.Revision,name:'Переименовано снова',interval_minutes:30}})
  expect(edit.status()).toBe(200)
  await dialog.getByRole('checkbox').check()
  await button(dialog,'Удалить навсегда').press('Enter')
  await expect(dialog).toContainText('Переименовано снова')
  await expect(dialog.getByRole('checkbox')).not.toBeChecked()
  const methods=[]
  page.on('request',r=>{if(r.url()===origin+path) methods.push(r.method())})
  if(!capabilities.deleteArticle) {
    // Запись дошла до PostgreSQL, но клиент не получил ответ от Nginx.
    await page.route(path,async route=>{
      const response=await route.fetch({headers:{...route.request().headers(),origin,'sec-fetch-site':'same-origin'}})
      expect(response.status()).toBe(200)
      await route.abort('connectionreset')
    },{times:1})
  }
  await dialog.getByRole('checkbox').check()
  await button(dialog,'Удалить навсегда').press('Enter')
  await expect(page.locator('.empty')).toContainText('В архиве ничего не найдено')
  await expect(page.getByRole('status')).toContainText(capabilities.deleteArticle?'удалена':'не найдена')
  expect(methods).toEqual(capabilities.deleteArticle?['POST']:['POST','GET'])
  expect(decodeURI(page.url())).toBe(origin+archive)
  expect((await page.request.get(path)).status()).toBe(404)
  if(capabilities.deleteArticle){
    await button(page,'Добавить статью').press('Enter')
    const input=dialog.getByLabel('Ссылка на статью')
    await input.fill('https://habr.com/ru/articles/43/');await input.press('Enter')
    await button(page,'Удалить статью из библиотеки').press('Enter')
    await dialog.getByRole('checkbox').check()
    const path=new URL(page.url()).pathname
    expect(path).not.toEqual(process.env.SMOKE_ARTICLE)
    await button(dialog,'Удалить статью навсегда').press('Enter')
    await expect(page).toHaveURL(origin+'/catalog')
    expect((await page.request.get(api+path)).status()).toBe(404)
  }
  expect(errors).toEqual([])
  console.log('OK: Nginx + Vue + API,',capabilities.deleteArticle?'удаление подписки и статьи':'перезапуск API и удаление подписки с потерей ответа')
} finally { await browser.close() }
