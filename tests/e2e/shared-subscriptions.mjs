import { expect } from '@playwright/test';

// Одни и те же переходы через встроенный UI и через Vue → Go API.
export async function checkSubscriptions(page, embedded) {
  const kinds = page.getByRole('navigation', { name: 'Виды подписок' });
  const lists = page.getByRole('navigation', { name: 'Списки подписок' });
  const history = async id => {
    await expect(page.locator('main a[href^="/inbox?"]')).toHaveAttribute('href', `/inbox?subscription_id=${id}&state=all`);
    expect(await page.content()).not.toContain('private-marker');
    expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
  };
  await page.goto('/sources');
  await expect(kinds.locator('[aria-current]')).toHaveText('Прямые подписки');
  await history(27);
  await kinds.getByText('Источники').press('Enter');
  await expect(kinds.locator('[aria-current]')).toHaveText('Источники');
  if (embedded) await expect(page.locator('form[action="/sources/feeds/7/poll"]')).toHaveCount(1);
  await history(31);
  await lists.getByText('Архив').press('Enter');
  await history(32);
  expect(new URL(page.url()).searchParams.get('kind')).toBe('section');
}
