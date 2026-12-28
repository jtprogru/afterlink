// Проверяем результат сборки Vite с настоящим процессом API, без выхода в интернет.
import { chromium, webkit, expect } from '@playwright/test';
import { demo } from '../../frontend/demo.mjs';
import { layout } from './spa-layout.mjs';
import { checkIntake } from './spa-intake.mjs';
import { checkSubscriptions } from './shared-subscriptions.mjs';
import { checkLargeBatch } from './spa-processing.mjs';

let app;
const browser = process.env.UI_BROWSER === 'webkit'
  ? await webkit.launch({ proxy: { server: 'http://127.0.0.1:1', bypass: '127.0.0.1' } })
  : await chromium.launch({ args: ['--proxy-server=http://127.0.0.1:1','--proxy-bypass-list=127.0.0.1','--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1'] });
try {
  for (const width of [320,1440]) for (const colorScheme of ['light','dark']) {
    await checkIntake(browser, width, colorScheme);
    app = await demo({library: 'subscriptions'});
    const shared = await browser.newPage({baseURL: app.origin, colorScheme, viewport: {width, height: 800}});
    shared.setDefaultTimeout(7500);
    await checkSubscriptions(shared, false);
    await shared.close();
    await app.close();
    const errors = [];
    async function scenario() {
      app = await demo();
      const baseURL = app.origin;
      const context = await browser.newContext({ baseURL, colorScheme, viewport:{ width,height:800 },serviceWorkers:'block' });
      // route.continue() в WebKit иногда теряет содержимое multipart-файла. Сеть ограничена прокси.
      context.on('request', request => {
        if(new URL(request.url()).origin!==baseURL) errors.push('Внешняя сеть');
      });
      context.on('weberror',e=>errors.push(e.error().message));
      context.on('console',m=>{ if(m.type()==='error' && m.text().includes('Content Security Policy')) errors.push(m.text()) });
      context.setDefaultTimeout(7500);
      return context.newPage();
    }
    const page = await scenario();
    await page.goto('/');
    await expect(page.getByRole('navigation',{name:'Разделы'})).toBeVisible();
    await page.keyboard.press('Control+k');
    await expect(page.locator('.global input')).toBeFocused();
    const trigger=page.getByRole('button',{name:'Добавить статью',exact:true});
    await trigger.press('Enter');
    const dialog=page.getByRole('dialog',{name:'Добавить статью'});
    const input=dialog.getByLabel('Ссылка на статью');
    await expect(input).toHaveAccessibleDescription(/извлечь текст.*расписании.*следующая партия/);
    await expect(input).toBeFocused();
    await page.keyboard.press('Control+k'); await expect(input).toBeFocused();
    await page.keyboard.press('Escape');await expect(trigger).toBeFocused();
    await trigger.press('Enter');
    await input.fill('https://unsupported.invalid/'+'Текст'.repeat(60));
    const rejected = page.waitForResponse(r => r.request().method()==='POST' && r.url()===app.origin+'/api/ui/v1/articles');
    await input.press('Enter');
    const response = await rejected;
    expect(response.status()).toBe(422);
    expect(await response.request().headerValue('referer')).toBeNull();
    await expect(dialog.getByRole('alert')).toBeVisible();
    const url=`https://habr.com/ru/articles/${width}${colorScheme==='light'?1:2}/`;
    for (let i=0;i<2;i++) {
      if(i) await trigger.press('Enter');
      await input.fill(url); await input.press('Enter');
      await expect(dialog).toBeHidden();
      await expect(page).toHaveURL(/\/articles\/[0-9a-f]{64}$/);
      if(i) await expect(page.getByRole('status')).toContainText('Уже в библиотеке');
    }
    await page.reload();await expect(page.locator('h1')).toBeVisible();
    for(const path of ['/','/catalog','/collection','/search?q=CI%2FCD','/inbox','/sources','/sources?kind=section','/processing']){
      await page.goto(path);
      await expect(page.locator('main h1')).toHaveCount(1);
      await expect(page.locator('main [role=alert]')).toHaveCount(0);
      expect(await page.evaluate(()=>document.documentElement.scrollWidth-innerWidth),path).toBeLessThanOrEqual(1);
    }
    await page.context().close();await app.close();app=null;
    for(const name of ['catalog','article','search','feeds','feed-deletion','processing','session','site-filter']) {
      const {check}=await import(`./spa-${name}.mjs`);
      const tab=await scenario();
      await check(tab);
      await tab.context().close();await app.close();app=null;
      console.log(`OK: ${name}`);
    }
    expect(errors).toEqual([]);
    console.log(`OK: Vue ${width} ${colorScheme}`);
  }
  app = await demo({ library: 'large' });
  const large = await browser.newPage({ baseURL: app.origin, viewport: { width: 320, height: 800 } });
  await checkLargeBatch(large);
  await large.close(); await app.close(); app=null;
  console.log('OK: партия из 500 статей');
  app = await demo();
  await layout(browser,app.origin);
  for(const width of [320,1440]) for(const colorScheme of ['light','dark']) {
    const nojs=await browser.newPage({javaScriptEnabled:false,baseURL:app.origin,colorScheme,viewport:{width,height:600}});
    for(const path of ['/catalog','/search','/sources?state=retired','/inbox']) {
      await nojs.goto(path); await expect(nojs.locator('noscript')).toBeVisible();
      expect(await nojs.locator('body').innerText()).toContain('JavaScript');
    }
    await nojs.close();
  }
} finally { await browser.close(); await app?.close(); }
