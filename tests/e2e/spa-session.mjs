import { expect } from '@playwright/test'

export async function check(page) {
  const api='/api/ui/v1'
  const nav=page.getByRole('navigation',{name:'Разделы'})
  const dialog=page.getByRole('dialog')
  const input=dialog.getByLabel('Ссылка на статью')
  const add=page.getByRole('button',{name:'Добавить статью',exact:true})
  await page.route(api+'/bootstrap',route=>route.fulfill({json:{version:2}}),{times:1})
  await page.goto('/catalog')
  await expect(page.getByRole('alert')).toContainText('несовместима')
  await page.getByRole('button',{name:'Обновить'}).click()
  await expect(page.locator('main h1')).toBeVisible()
  // Истёкшая сессия: обновить только bootstrap, не отправлять POST без решения человека.
  await add.press('Enter')
  const url='https://habr.com/ru/articles/800111/'
  await input.fill(url)
  await page.context().clearCookies({name:'afterlink_session'})
  let posts=0
  page.on('request',req=>{if(req.method()==='POST' && req.url().endsWith(api+'/articles')) posts++})
  await input.press('Enter')
  await expect(dialog.getByRole('alert')).toBeVisible()
  await expect(input).toHaveValue(url)
  expect(posts).toBe(1)
  // Запись состоялась, ответ потерян. Повтор возможен только вручную и не создаёт дубликат.
  await page.route(api+'/articles',async route=>{
    const response=await route.fetch({headers:{...route.request().headers(),origin:new URL(page.url()).origin,'sec-fetch-site':'same-origin'}})
    expect(response.status()).toBe(200)
    await route.abort('connectionreset')
  },{times:1})
  await input.press('Enter')
  await expect(dialog.getByRole('alert')).toContainText('Результат действия неизвестен')
  expect(posts).toBe(2)
  await input.press('Enter')
  await expect(page.getByRole('status')).toContainText('Уже в библиотеке')
  expect(posts).toBe(3)
  const path=new URL(page.url()).pathname
  for(const [back,target] of [['//example.invalid','/catalog'],['/catalog?unknown=1','/catalog'],['/inbox?state=all','/inbox?state=all']]){
    await page.goto(path+'?return='+encodeURIComponent(back))
    await page.locator('#article .back').click()
    await expect.poll(()=>new URL(page.url()).pathname+new URL(page.url()).search).toBe(target)
    await expect(page.locator('main h1')).toBeVisible()
    await expect(page.getByRole('alert')).toHaveCount(0)
  }
  await page.goto('/inbox?size=10&page=999')
  const skip=page.getByRole('button',{name:'Пропустить',exact:true}).first()
  await expect(skip).toBeVisible()
  expect(new URL(page.url()).searchParams.get('page')).not.toBe('999')
  await skip.press('Enter')
  await expect(page.getByRole('status')).toContainText('пропущена')
  expect(await page.evaluate(()=>document.activeElement.closest('main')!==null)).toBe(true)
  // Предыдущая выдача не должна замещать страницу, выбранную во время ожидания.
  let release
  const deferred=new Promise(resolve=>{release=resolve})
  await page.route(api+'/catalog',async r=>{await deferred;await r.continue()},{times:1})
  const request=page.waitForRequest('**'+api+'/catalog')
  await nav.locator('[href="/catalog"]').click();await request
  await nav.locator('[href="/sources"]').click()
  await expect(page.locator('main h1')).toContainText('Источники')
  release()
  await expect(page.locator('main h1')).toContainText('Источники')
  await page.route(api+'/bootstrap',r=>r.fulfill({json:{version:1,csrf:'test',theme:'auto',capabilities:{readOnly:true,inbox:true}}}))
  await page.goto('/inbox')
  await expect(page.locator('main h1')).toBeVisible()
  await expect(page.locator('form[method=post]')).toHaveCount(0)
  await expect(add).toHaveCount(0)
}
