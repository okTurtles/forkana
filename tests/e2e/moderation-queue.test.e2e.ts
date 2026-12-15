import {test, expect} from '@playwright/test';
import {login_user, load_logged_in_context} from './utils_e2e.ts';
import type {Browser, WorkerInfo} from '@playwright/test';

// The moderation queue (#542, custom/templates/moderation/queue.tmpl), after Figma 1.5
// 8703:28199 (mobile 8703:28875), 1.5a 8703:29345, 1.5b 8703:30511, 1.5b-a 8798:41692 and
// 1.5c 8159:3267. tests/e2e/e2e_test.go runs this spec (moderationSpecs) with moderation on
// and set up, and a personal limit of 3. user1 (a site admin) moderates; user4 reports user2's
// article (repo1, subject "example-subject"). The tests share one server, so they run in
// order: All clear first, then the reports, then the actions.

// The browsers run in parallel against the same server: the cases are shared state, so the
// spec runs in Chromium only (the phone test sets a phone viewport itself).
// No retries: a retried run would start from the cases the failed one left behind.
test.describe.configure({mode: 'serial', retries: 0});
// eslint-disable-next-line playwright/no-skipped-test
test.skip(({browserName, isMobile}) => browserName !== 'chromium' || isMobile, 'shared moderation state: Chromium desktop only');

const reasons = ['child-safety', 'doxxing', 'no-source', 'hate-or-harassment', 'off-topic-or-spam'];

test.beforeAll(async ({browser}, workerInfo) => {
  await login_user(browser, workerInfo, 'user1');
  await login_user(browser, workerInfo, 'user4');
});

async function queuePage(browser: Browser, workerInfo: WorkerInfo, url = '/-/moderation', viewport = {width: 1440, height: 1100}) {
  const context = await load_logged_in_context(browser, workerInfo, 'user1');
  const page = await context.newPage();
  await page.setViewportSize(viewport);
  await page.goto(url);
  return page;
}

test('All clear when no case is open', async ({browser}, workerInfo) => {
  const page = await queuePage(browser, workerInfo);
  await expect(page.locator('.moderation-queue-hello')).toHaveText(/^Good (morning|afternoon|evening), /);
  await expect(page.locator('.moderation-queue-overview')).toHaveText('No open cases right now.');
  // Wave 8798:41733: the exported image, 58.58px, loaded
  const wave = page.locator('img.moderation-queue-wave');
  expect((await wave.boundingBox()).width).toBeCloseTo(58.58, 1);
  expect(await wave.evaluate((img: HTMLImageElement) => img.naturalWidth)).toBe(176);
  const empty = page.locator('.moderation-all-clear');
  await expect(empty.locator('h2')).toHaveText('All clear');
  await expect(empty.locator('a')).toHaveAttribute('href', /\/-\/moderation\?state=closed$/);
  // 1.5c 8159:3354: a 1px border, 6px corners, a 56px #dafbe1 circle
  await expect(empty).toHaveCSS('border-radius', '6px');
  await expect(empty.locator('.moderation-empty-icon')).toHaveCSS('background-color', 'rgb(218, 251, 225)');
  await expect(page.locator('.moderation-card-mine .moderation-card-detail')).toHaveText('nothing assigned');
  await expect(page.locator('.moderation-card-due .moderation-card-detail')).toHaveText('no deadlines');
  await expect(page.locator('.moderation-table')).toHaveCount(0);
});

test('reports open cases', async ({browser}, workerInfo) => {
  const context = await load_logged_in_context(browser, workerInfo, 'user4');
  const page = await context.newPage();
  await page.goto('/user2/repo1');
  const csrf = await page.evaluate(() => window.config.csrfToken);
  for (const reason of reasons) {
    const resp = await page.request.post('/subject/example-subject/user2/-/report', {
      headers: {'X-Csrf-Token': csrf},
      data: {client_token: crypto.randomUUID(), anchor: 'whole', reasons: [{reason, explanation: 'e2e'}]},
    });
    expect(resp.status(), reason).toBe(200);
  }
});

test('the cards, the tabs and the table', async ({browser}, workerInfo) => {
  const page = await queuePage(browser, workerInfo);
  await expect(page.locator('.moderation-queue-overview')).toContainText('5 open cases');
  await expect(page.locator('.moderation-queue-overview')).toContainText('0 assigned to you (limit 3)');

  // Summary cards 8703:28245: 8px corners, the 44px count
  const mine = page.locator('.moderation-card-mine');
  await expect(mine.locator('.moderation-card-count')).toHaveText('0');
  await expect(mine).toHaveCSS('border-radius', '8px');
  await expect(mine.locator('.moderation-card-count')).toHaveCSS('font-size', '44px');
  await expect(page.locator('.moderation-card-unassigned .moderation-card-count')).toHaveText('5');
  await expect(page.locator('.moderation-card-due .moderation-card-label')).toHaveText('Due this week');

  // UnderlineNav 8703:28261
  const tabs = page.locator('.moderation-tab');
  await expect(tabs).toHaveCount(4);
  await expect(tabs.nth(0)).toHaveClass(/active/);
  await expect(tabs.nth(0).locator('.moderation-counter')).toHaveText('5');
  await expect(tabs.nth(1).locator('.moderation-counter')).toHaveText('5');
  await expect(tabs.nth(2).locator('.moderation-counter')).toHaveText('0');

  // the default Status token, and the table by priority: child safety first
  await expect(page.locator('.moderation-token').first()).toContainText('Open');
  const rows = page.locator('.moderation-row');
  await expect(rows).toHaveCount(5);
  const first = rows.first();
  await expect(first.locator('.moderation-reason-label')).toHaveText('Child safety');
  await expect(first.locator('.moderation-reason-label')).toHaveCSS('background-color', 'rgb(255, 235, 233)');
  await expect(first.locator('.moderation-cell-priority .moderation-high-label')).toHaveText('High');
  await expect(first.locator('.moderation-row-part')).toHaveText('The whole article · user2');
  await expect(first.locator('.moderation-cell-source')).toHaveText('1 person');
  await expect(first.locator('.moderation-waiting-text')).toHaveText(/^\d+m$/);
  await expect(first.locator('.moderation-row-link')).toHaveAttribute('href', /\/-\/moderation\/cases\/\d+$/);
  await expect(first.locator('.moderation-assign-button')).toBeEnabled();
  await expect(page.locator('.moderation-queue-count')).toHaveText('Showing 5 of 5 open cases');
});

test('No cases match, with Clear filters', async ({browser}, workerInfo) => {
  const page = await queuePage(browser, workerInfo);
  await page.locator('.moderation-search-input').fill('zzzunmatchedword');
  await page.locator('.moderation-search-input').press('Enter');
  await expect(page).toHaveURL(/q=zzzunmatchedword/);
  const empty = page.locator('.moderation-no-match');
  await expect(empty.locator('h2')).toHaveText('No cases match');
  await expect(page.locator('.moderation-all-clear')).toHaveCount(0);
  // the search is kept as a recent search
  await page.locator('.moderation-recent-menu > summary').click();
  const recent = page.locator('.moderation-recent-options a').first();
  await expect(recent).toHaveText('zzzunmatchedword');
  await expect(recent).toHaveAttribute('href', /\/-\/moderation\?q=zzzunmatchedword$/);
  await page.keyboard.press('Escape');
  await empty.locator('a', {hasText: 'Clear filters'}).click();
  await expect(page).toHaveURL(/\/-\/moderation$/);
  await expect(page.locator('.moderation-row')).toHaveCount(5);
});

test('Assign to me, then Unassign me', async ({browser}, workerInfo) => {
  const page = await queuePage(browser, workerInfo);
  const row = page.locator('.moderation-row').first();
  const index = await row.getAttribute('data-index');
  await row.locator('.moderation-assign-button').click();
  await expect(page.locator('.moderation-card-mine .moderation-card-count')).toHaveText('1');

  const mine = page.locator(`.moderation-row[data-index="${index}"]`);
  await expect(mine.locator('.moderation-assignee-menu > summary')).toContainText('You');
  await expect(mine.locator('[data-taken]')).toHaveText(/^assigned \d+m ago$/);
  await expect(mine.locator('[data-returns]')).toHaveText(/^Back to queue in \d+[hd]$/);

  await mine.locator('.moderation-assignee-menu > summary').click();
  await mine.locator('.moderation-assignee-menu button', {hasText: 'Unassign me'}).click();
  await expect(page.locator('.moderation-card-mine .moderation-card-count')).toHaveText('0');
  await expect(page.locator(`.moderation-row[data-index="${index}"] .moderation-assign-button`)).toBeVisible();
});

test('a stale Assign to me: the 409 message after the reload', async ({browser}, workerInfo) => {
  const page = await queuePage(browser, workerInfo);
  const row = page.locator('.moderation-row').first();
  const index = await row.getAttribute('data-index');
  // someone takes the case after the page was drawn
  const csrf = await page.evaluate(() => window.config.csrfToken);
  const taken = await page.request.post(`/-/moderation/cases/${index}/assign`, {headers: {'X-Csrf-Token': csrf}});
  expect(taken.status()).toBe(200);

  await row.locator('.moderation-assign-button').click();
  // the page reloads, then shows errorMessage, kept across the reload
  await expect(page.locator('.toastify').first()).toContainText('This case is already assigned.');
  await expect(page.locator(`.moderation-row[data-index="${index}"] .moderation-assignee-menu`)).toBeVisible();

  const freed = await page.request.post(`/-/moderation/cases/${index}/unassign`, {headers: {'X-Csrf-Token': csrf}});
  expect(freed.status()).toBe(200);
});

test('Take next N, then the limit banner and View my cases', async ({browser}, workerInfo) => {
  const page = await queuePage(browser, workerInfo);
  await page.locator('[data-take-menu-toggle]').click();
  const menu = page.locator('#moderation-take-menu');
  await expect(menu).toBeVisible();
  // 1.5a 8703:29721: 300px, 12px corners; N is the room left under the limit of 3
  await expect(menu).toHaveCSS('width', '300px');
  await expect(menu).toHaveCSS('border-radius', '12px');
  const options = menu.locator('.moderation-take-option');
  await expect(options).toHaveCount(2);
  await expect(options.nth(0)).toContainText('Take next case');
  await expect(options.nth(1)).toContainText('Take next 3');
  await expect(menu.locator('.moderation-take-menu-note')).toHaveText(/^You have 0 of 3 open cases\. Cases you don’t touch for 48 hours/);
  await options.nth(1).click();

  // at the limit (1.5b 8703:30511)
  // the info toast lasts 2.5s: checked first
  await expect(page.locator('.toastify').first()).toContainText('Took 3 cases');
  await expect(page.locator('.moderation-card-mine .moderation-card-count')).toHaveText('3');
  const banner = page.locator('.moderation-limit-banner.moderation-wide-only');
  await expect(banner.locator('.moderation-limit-banner-title')).toHaveText('You’ve reached your limit of 3 open cases');
  await expect(banner).toHaveCSS('background-color', 'rgb(255, 248, 197)');
  await expect(page.locator('.moderation-take-button')).toBeDisabled();
  await expect(page.locator('.moderation-queue-overview')).toContainText('3 assigned to you (your limit)');
  for (const btn of await page.locator('.moderation-assign-button').all()) await expect(btn).toBeDisabled();

  // View my cases (1.5b-a 8798:41692): the card selected and the Moderator token
  await banner.locator('a', {hasText: 'View my cases'}).click();
  await expect(page).toHaveURL(/\?assignee=me$/);
  await expect(page.locator('.moderation-card-mine')).toHaveClass(/selected/);
  // each card's ring is a dark shade of its own colour: #1a7f37 on green, #9a6700 on yellow
  await expect(page.locator('.moderation-card-mine')).toHaveCSS('box-shadow', 'rgb(26, 127, 55) 0px 0px 0px 2px inset');
  await page.goto('/-/moderation?assignee=none');
  await expect(page.locator('.moderation-card-unassigned')).toHaveCSS('box-shadow', 'rgb(154, 103, 0) 0px 0px 0px 2px inset');
  await page.goto('/-/moderation?assignee=me');
  await expect(page.locator('.moderation-token').nth(1)).toContainText('Moderator');
  await expect(page.locator('.moderation-token').nth(1)).toContainText('(you)');
  await expect(page.locator('.moderation-row')).toHaveCount(3);
  await expect(page.locator('.moderation-limit-banner a')).toHaveCount(0); // neither copy
  await expect(page.locator('.moderation-queue-count')).toHaveText('Showing your 3 open cases');
});

test('on a phone: stacked cards, the Show menu and Unassign me', async ({browser}, workerInfo) => {
  const page = await queuePage(browser, workerInfo, '/-/moderation?assignee=me', {width: 375, height: 812});
  await expect(page.locator('.moderation-tabs')).toBeHidden();
  await expect(page.locator('.moderation-show-menu > summary')).toContainText('Show: All cases');
  await expect(page.locator('.moderation-card').first()).toHaveCSS('flex-direction', 'column');
  await expect(page.locator('.moderation-card-unassigned .moderation-card-label .moderation-phone-only')).toBeVisible();
  await expect(page.locator('.moderation-card-unassigned .moderation-card-label .moderation-wide-only')).toBeHidden();
  await expect(page.locator('.moderation-table-header')).toBeHidden();
  // the banner comes before the take button on a phone (8703:31197)
  await expect(page.locator('.moderation-limit-banner.moderation-wide-only')).toBeHidden();
  const bannerBox = await page.locator('.moderation-limit-banner.moderation-phone-only').boundingBox();
  const takeBox = await page.locator('.moderation-take-button').boundingBox();
  expect(bannerBox.y).toBeLessThan(takeBox.y);
  expect(takeBox.width).toBeGreaterThan(300);
  // no horizontal scrolling
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(375);

  const row = page.locator('.moderation-row').first();
  await expect(row.locator('.moderation-assignee-menu')).toBeHidden();
  const unassign = row.locator('.moderation-unassign-button');
  await expect(unassign).toBeVisible();
  await expect(unassign).toHaveCSS('height', '26px');
  await unassign.click();
  await expect(page.locator('.moderation-row')).toHaveCount(2);

  // with room for one: the button takes it directly (no menu)
  await page.goto('/-/moderation');
  await expect(page.locator('[data-take-menu-toggle]')).toHaveCount(0);
  await expect(page.locator('.moderation-take-button')).toHaveAttribute('data-count', '1');
});

test('the Take next sheet on a phone', async ({browser}, workerInfo) => {
  // free a second case, so the menu (room for two) shows
  let page = await queuePage(browser, workerInfo, '/-/moderation?assignee=me', {width: 375, height: 812});
  await page.locator('.moderation-row').first().locator('.moderation-unassign-button').click();
  await expect(page.locator('.moderation-row')).toHaveCount(1);
  page = await queuePage(browser, workerInfo, '/-/moderation', {width: 375, height: 812});
  await page.locator('[data-take-menu-toggle]').click();
  const sheet = page.locator('#moderation-take-menu');
  await expect(sheet).toBeVisible();
  await expect(sheet.locator('.moderation-take-menu-header')).toContainText('Take cases');
  await expect(sheet.locator('.moderation-take-option').nth(1)).toContainText('Take next 2');
  // Bottom sheet 8703:30024: the window's width, at its bottom, 16px top corners
  const box = await sheet.boundingBox();
  expect(Math.round(box.width)).toBe(375);
  expect(Math.round(box.y + box.height)).toBe(812);
  await expect(sheet).toHaveCSS('border-top-left-radius', '16px');
  await sheet.locator('[data-take-menu-close]').click();
  await expect(sheet).toBeHidden();
});
