import {test, expect} from '@playwright/test';
import {login_user, load_logged_in_context} from './utils_e2e.ts';

// The phone's account drawer (#538, Figma 1.4 mobile "Drawer / Account" 8159:1427): ☰ opens
// it from the right over the backdrop; it lists the account entries and the navbar's
// Change requests, Explore and "Create…". Moderation is off in the e2e server, so the
// Moderation entry and the role are covered by tests/integration/moderation_workspace_test.go.

test.beforeAll(async ({browser}, workerInfo) => {
  await login_user(browser, workerInfo, 'user2');
});

test('on a phone, ☰ opens the account drawer', async ({browser}, workerInfo) => {
  const context = await load_logged_in_context(browser, workerInfo, 'user2');
  const page = await context.newPage();
  await page.setViewportSize({width: 375, height: 812});
  await page.goto('/explore/subjects');
  const toggle = page.locator('#navbar-expand-toggle');
  const drawer = page.locator('#navbar-drawer');
  const panel = drawer.locator('.navbar-drawer-panel');

  await expect(drawer).toBeHidden();
  await expect(toggle).toHaveAttribute('aria-expanded', 'false');
  await toggle.click();
  await expect(panel).toBeVisible();
  await expect(toggle).toHaveAttribute('aria-expanded', 'true');
  await expect(drawer.locator('.navbar-drawer-close')).toBeFocused();

  // 304px against the right edge, full height
  const box = await panel.boundingBox();
  expect(box).toMatchObject({x: 375 - 304, y: 0, width: 304, height: 812});
  await expect(drawer.locator('.navbar-drawer-name')).toHaveText('user2');
  await expect(drawer.locator('.moderation-role-label')).toHaveCount(0);
  await expect(drawer.locator('.navbar-drawer-label')).toHaveText([
    'Change requests', 'Explore', 'Create…', 'Profile', 'Watched', 'Settings', 'Sign Out',
  ]);
  // the current page: the grey of "currentSelection" and the primary indicator
  const explore = drawer.locator('a[href="/explore/subjects"]');
  await expect(explore).toHaveAttribute('aria-current', 'page');
  await expect(explore).toHaveCSS('background-color', 'rgba(129, 139, 152, 0.1)');
  await expect(drawer.locator('a[aria-current]')).toHaveCount(1);

  // Escape closes it and gives the focus back to ☰
  await page.keyboard.press('Escape');
  await expect(drawer).toBeHidden();
  await expect(toggle).toBeFocused();
  await expect(toggle).toHaveAttribute('aria-expanded', 'false');

  // so do the backdrop and ×
  await toggle.click();
  await page.mouse.click(20, 400);
  await expect(drawer).toBeHidden();
  await toggle.click();
  await drawer.locator('.navbar-drawer-close').click();
  await expect(drawer).toBeHidden();
  await context.close();
});

test('Tab stays inside the open drawer', async ({browser}, workerInfo) => {
  const context = await load_logged_in_context(browser, workerInfo, 'user2');
  const page = await context.newPage();
  await page.setViewportSize({width: 375, height: 812});
  await page.goto('/');
  await page.locator('#navbar-expand-toggle').click();
  const drawer = page.locator('#navbar-drawer');
  await page.keyboard.press('Shift+Tab');
  await expect(drawer.locator('.navbar-drawer-item').last()).toBeFocused();
  await page.keyboard.press('Tab');
  await expect(drawer.locator('.navbar-drawer-close')).toBeFocused();

  // a tap on the panel's padding leaves the focus nowhere: Tab comes back into the drawer,
  // and Escape still closes it
  const panel = drawer.locator('.navbar-drawer-panel');
  const box = await panel.boundingBox();
  await page.mouse.click(box.x + box.width / 2, box.y + box.height - 4);
  await expect(drawer.locator('.navbar-drawer-close')).not.toBeFocused();
  await page.keyboard.press('Tab');
  await expect(drawer.locator('.navbar-drawer-close')).toBeFocused();
  await page.mouse.click(box.x + box.width / 2, box.y + box.height - 4);
  await page.keyboard.press('Escape');
  await expect(drawer).toBeHidden();
  await context.close();
});
