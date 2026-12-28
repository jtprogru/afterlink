import { test } from './fixtures';
import { checkSubscriptions } from './shared-subscriptions.mjs';

test.use({ library: 'subscriptions' });

test('Подписки: два вида, общий адрес и отдельный архив', async ({ page }) => {
  for (const width of [320, 1440]) for (const colorScheme of ['light', 'dark'] as const) {
    await page.setViewportSize({ width, height: 800 });
    await page.emulateMedia({ colorScheme });
    await checkSubscriptions(page, true);
  }
});
