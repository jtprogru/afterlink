import { expect } from '@playwright/test';

// Сначала реальное окно 320 × 400, затем границы независимо от системной полосы прокрутки.
export async function checkTopbar(page, screenshotPath) {
  const bar = page.locator('.topbar');
  const original = await bar.evaluate(el => el.style.width);
  try {
    for (const width of [null, 305, 300, 296, 280]) {
      const layout = await bar.evaluate((el, width) => {
        if (width !== null) el.style.width = `${width}px`;
        const box = node => node.getBoundingClientRect().toJSON();
        const controls = el.querySelectorAll('.brand, [data-action="nav"], .global, button#theme, #theme button, .wrap > .btn.primary, #add summary');
        return {
          viewport: innerWidth, client: document.documentElement.clientWidth, coarse: matchMedia('(pointer: coarse)').matches,
          bar: box(el), wrap: box(el.querySelector('.wrap')),
          items: [...controls].filter(node => node.checkVisibility({ visibilityProperty: true })).map(box),
        };
      }, width);
      const info = JSON.stringify(layout);
      if (width === null) console.log(`Шапка при ${layout.viewport} px: ${layout.bar.width} × ${layout.bar.height} px`);
      else expect(layout.bar.width, info).toBe(width);
      expect(layout.items, info).toHaveLength(5);
      for (const [index, item] of layout.items.entries()) {
        const prev = layout.items[index - 1];
        const left = prev && item.top < prev.bottom ? prev.right : layout.bar.left;
        expect(item.left, info).toBeGreaterThanOrEqual(left);
        expect(item.right, info).toBeLessThanOrEqual(layout.bar.right);
        expect(Math.min(item.width, item.height), info).toBeGreaterThanOrEqual(layout.coarse ? 44 : 1);
      }
      expect(layout.items[2].width, info).toBeGreaterThanOrEqual(100);
      if (layout.bar.width < 296) continue;
      const centers = layout.items.map(item => item.y + item.height / 2);
      expect(Math.max(...centers) - Math.min(...centers), info).toBeLessThanOrEqual(1);
      expect(layout.bar.height, info).toBeLessThan(80);
    }
  } catch (error) {
    if (screenshotPath) await page.screenshot({ path: screenshotPath }).catch(console.error);
    throw error;
  } finally {
    await bar.evaluate((el, width) => el.style.width = width, original);
  }
}
