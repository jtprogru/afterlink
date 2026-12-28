import { test as base, expect, type Locator, type Page } from '@playwright/test';
import { execFileSync, spawn } from 'node:child_process';
import { once } from 'node:events';
import { mkdtempSync, realpathSync, rmSync } from 'node:fs';
import { createServer, type AddressInfo } from 'node:net';
import { tmpdir } from 'node:os';
import { isAbsolute, join } from 'node:path';

type App = {
  origin: string;
  run: (...args: string[]) => string;
  restart: (worker?: boolean) => Promise<void>;
};

export const test = base.extend<{ library: 'empty' | 'corpus' | 'large' | 'subscriptions'; app: App }>({
  library: ['empty', { option: true }],
  app: async ({ library }, use) => {
    const bin = process.env.AFTERLINK_BIN;
    if (!bin || !isAbsolute(bin)) throw Error('Укажите абсолютный путь AFTERLINK_BIN');
    const socket = createServer().listen(0, '127.0.0.1');
    await once(socket, 'listening');
    const { port } = socket.address() as AddressInfo;
    socket.close();
    await once(socket, 'close');
    const origin = `http://127.0.0.1:${port}`;
    const cwd = mkdtempSync(join(realpathSync(tmpdir()), 'afterlink-e2e-'));
    const dir = join(cwd, 'new library');
    const opts = { cwd, env: { TMPDIR: cwd } };
    const run = (...args: string[]) => execFileSync(bin, [...args, '--data-dir', dir], { ...opts, encoding: 'utf8' });
    let server: ReturnType<typeof spawn>;
    async function stop() {
      if (server?.exitCode === null && server.signalCode === null) {
        if (library === 'subscriptions') server.stdin!.end();
        else server.kill('SIGTERM');
        const [code] = await once(server, 'exit');
        expect(code).toBe(0);
      }
    }
    async function restart(worker = false) {
      await stop();
      const args = ['serve', '--port', String(port), '--data-dir', dir];
      if (worker) args.push('--worker');
      server = library === 'subscriptions'
        ? spawn(join(__dirname, '../../dist/embedded-demo'), ['-test.run=^TestUIStandalone$'], {
          cwd, stdio: ['pipe', 'inherit', 'inherit'],
          env: { ...opts.env, AFTERLINK_UI_PORT: String(port), AFTERLINK_E2E_LIBRARY: library },
        })
        : spawn(bin!, args, { ...opts, stdio: 'ignore' });
      await once(server, 'spawn');
      await expect.poll(async () => {
        const health = await fetch(origin + '/healthz', { redirect: 'error' }).catch(() => null);
        return health?.ok && server.exitCode === null;
      }).toBe(true);
    }
    try {
      if (library === 'empty') run('init');
      else if (library !== 'subscriptions') execFileSync('go', ['test', '-tags=e2e', '-count=1', '-run=^TestSyntheticLibrary$', '.'], {
        cwd: __dirname, stdio: 'inherit',
        env: { ...process.env, GOPROXY: 'off', AFTERLINK_E2E_PARENT: cwd, AFTERLINK_E2E_LIBRARY: library },
      });
      await restart();
      await use({ origin, run, restart });
    } finally {
      try { await stop(); } finally { rmSync(cwd, { recursive: true, force: true }); }
    }
  },
  baseURL: async ({ app }, use) => use(app.origin),
  context: async ({ context, app }, use) => {
    const errors: string[] = [];
    context.on('request', request => {
      if (new URL(request.url()).origin !== app.origin) errors.push(request.url());
    });
    context.on('weberror', error => errors.push(error.error().message));
    context.on('console', message => {
      if (message.type() === 'error' && message.text().includes('Content Security Policy')) errors.push(message.text());
    });
    await context.route('**/*', route => new URL(route.request().url()).origin === app.origin
      ? route.continue() : route.abort());
    await context.routeWebSocket('**/*', socket => {
      errors.push(socket.url());
      socket.close();
    });
    await use(context);
    expect(errors).toEqual([]);
  },
});

export { expect };

export async function open(page: Page, path: string, status = 200) {
  const response = await page.goto(path);
  expect(response?.status(), path).toBe(status);
  return response!;
}

export async function submit(button: Locator, status = 303) {
  const page = button.page();
  const post = page.waitForResponse(r => r.request().method() === 'POST');
  await button.press('Enter');
  const response = await post;
  expect(response.status(), response.url()).toBe(status);
  await page.waitForLoadState();
  return response;
}

export async function fits(page: Page) {
  expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), page.url()).toBeLessThanOrEqual(0);
}

export async function upload(page: Page, html: string) {
  await page.locator('summary').filter({ hasText: 'Загрузить HTML из браузера' }).click();
  await page.locator('#html-file').setInputFiles({ name: 'article.html', mimeType: 'text/html', buffer: Buffer.from(html) });
  await submit(page.getByRole('button', { name: 'Обновить из файла' }));
  await expect(page.locator('#article')).toContainText('В очереди');
}
