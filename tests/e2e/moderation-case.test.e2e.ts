import {test, expect} from '@playwright/test';
import {login_user, load_logged_in_context} from './utils_e2e.ts';
import type {Browser, WorkerInfo} from '@playwright/test';

// The case page (#543, custom/templates/moderation/case.tmpl), after Figma 1.6 8703:31685
// (mobile 8703:32175), 1.6 Actions 8705:29393, Assign to 8958:112807, Remove · details
// 8625:2143 and the whole-article Dialog 8627:3107. tests/e2e/e2e_test.go runs this spec
// (moderationSpecs) with moderation on and set up. user1 (a site admin) moderates; user4
// reports user2's article (repo1, subject "example-subject"). The tests share one server, so
// they run in order, in Chromium only (the phone test sets a phone viewport itself).
test.describe.configure({mode: 'serial', retries: 0});
// eslint-disable-next-line playwright/no-skipped-test
test.skip(({browserName, isMobile}) => browserName !== 'chromium' || isMobile, 'shared moderation state: Chromium desktop only');

let caseLink = '';

test.beforeAll(async ({browser}, workerInfo) => {
  await login_user(browser, workerInfo, 'user1');
  await login_user(browser, workerInfo, 'user4');
});

async function moderatorPage(browser: Browser, workerInfo: WorkerInfo, url: string, viewport = {width: 1440, height: 1000}) {
  const context = await load_logged_in_context(browser, workerInfo, 'user1');
  const page = await context.newPage();
  await page.setViewportSize(viewport);
  await page.goto(url);
  return page;
}

test('a reader reports the article; the queue links to its case', async ({browser}, workerInfo) => {
  const context = await load_logged_in_context(browser, workerInfo, 'user4');
  const reader = await context.newPage();
  await reader.goto('/user2/repo1');
  const csrf = await reader.evaluate(() => window.config.csrfToken);
  const resp = await reader.request.post('/subject/example-subject/user2/-/report', {
    headers: {'X-Csrf-Token': csrf},
    data: {client_token: crypto.randomUUID(), anchor: 'whole', reasons: [{reason: 'no-source', explanation: 'No <b>source</b> at all.'}]},
  });
  expect(resp.status()).toBe(200);

  const page = await moderatorPage(browser, workerInfo, '/-/moderation');
  // this spec's case: user2's whole article, reported for No source (not the first row by chance)
  const row = page.locator('.moderation-row', {hasText: 'The whole article · user2'}).filter({hasText: 'No source'});
  caseLink = await row.locator('.moderation-row-link').first().getAttribute('href');
  expect(caseLink).toMatch(/\/-\/moderation\/cases\/\d+$/);
});

test('the header, the reported part and who reported it', async ({browser}, workerInfo) => {
  const page = await moderatorPage(browser, workerInfo, caseLink);
  await expect(page.locator('.moderation-case-kicker')).toContainText('Whole article ·');
  await expect(page.locator('.moderation-case-reason .moderation-reason-label')).toHaveText('No source');
  await expect(page.locator('.moderation-case-status .moderation-status-label')).toHaveText('Open');
  await expect(page.locator('.moderation-case-meta')).toContainText('1 user reported');
  await expect(page.locator('.moderation-case-switcher summary')).toHaveText('Case 1 of 1 on this article');
  // Hero 8703:31733: the 48px badge; Box 8703:31764: 12px corners
  await expect(page.locator('.moderation-case-badge')).toHaveCSS('width', '48px');
  await expect(page.locator('.moderation-case-reports')).toHaveCSS('border-radius', '12px');
  await expect(page.locator('.moderation-case-reports .moderation-box-header h2')).toHaveText('Reported part');

  // the owner's ⋯ (8778:132104): two items, unavailable for now
  await page.locator('.moderation-owner-menu > summary').click();
  const ownerItems = page.locator('.moderation-owner-menu .moderation-menu-option');
  await expect(ownerItems).toHaveCount(2);
  await expect(ownerItems.first()).toHaveAttribute('aria-disabled', 'true');
  await page.keyboard.press('Escape');

  // Reported by: closed by default; the explanation is plain text
  const list = page.locator('#moderation-case-reporter-list');
  await expect(list).toBeHidden();
  await page.locator('.moderation-disclosure').click();
  await expect(list).toBeVisible();
  await expect(list.locator('.moderation-case-reporter-explanation')).toHaveText('No <b>source</b> at all.');
  await expect(page.locator('.moderation-disclosure-toggle')).toHaveText('Hide');
});

test('the dialogs: current article, and compare', async ({browser}, workerInfo) => {
  const page = await moderatorPage(browser, workerInfo, caseLink);
  await page.locator('[data-case-dialog="article"]').click();
  const article = page.locator('#moderation-article-dialog');
  await expect(article).toBeVisible();
  await expect(article.locator('.moderation-article-reader')).not.toBeEmpty();
  await expect(article.locator('.moderation-case-note')).toHaveCount(0);
  await expect(article).toHaveCSS('border-radius', '12px');
  await article.locator('[data-dialog-close]').click();
  await expect(article).toBeHidden();

  await page.locator('[data-case-dialog="compare"]').click();
  const compare = page.locator('#moderation-compare-dialog');
  await expect(compare).toBeVisible();
  // nothing changed since the report
  await expect(compare.locator('.moderation-case-note')).toHaveText('Nothing changed in the article since the report.');
  await page.keyboard.press('Escape');
  await expect(compare).toBeHidden();
});

test('the decision: nothing chosen, the checks, and the whole-article confirmation', async ({browser}, workerInfo) => {
  const page = await moderatorPage(browser, workerInfo, caseLink);
  const apply = page.locator('.moderation-apply');
  await expect(apply).toBeDisabled();
  await expect(page.locator('#moderation-decision input[name="decision"]:checked')).toHaveCount(0);

  // No violation needs an explanation for the reporters
  await page.locator('input[name="decision"][value="dismiss"]').check();
  await expect(apply).toBeEnabled();
  await expect(page.locator('[data-option="dismiss"]')).toHaveCSS('border-top-width', '2px');
  await apply.click();
  await expect(page.locator('.moderation-form-error')).toHaveText('Explain the decision to the reporters.');

  // Request sources: a deadline 14 days ahead by default
  await page.locator('input[name="decision"][value="sources"]').check();
  const deadline = page.locator('input[name="deadline"]');
  await expect(deadline).toBeVisible();
  const expected = await page.evaluate(() => {
    const d = new Date();
    const t = new Date(d.getFullYear(), d.getMonth(), d.getDate() + 14);
    return `${t.getFullYear()}-${String(t.getMonth() + 1).padStart(2, '0')}-${String(t.getDate()).padStart(2, '0')}`;
  });
  await expect(deadline).toHaveValue(expected);

  // Remove (a whole-article case): the action on the owner is None or Warn only, chosen by
  // the moderator, then the note, then the confirmation
  await page.locator('input[name="decision"][value="remove"]').check();
  await expect(page.locator('input[name="action"]')).toHaveCount(2);
  await expect(page.locator('input[name="action"]:checked')).toHaveCount(0);
  await apply.click();
  await expect(page.locator('.moderation-form-error')).toHaveText('Choose the action on user2.');
  await page.locator('input[name="action"][value="warn"]').check();
  await apply.click();
  await expect(page.locator('.moderation-form-error')).toHaveText('Write a note to user2.');
  await page.locator('#moderation-note-owner').fill('Spam links.');
  await apply.click();
  const confirm = page.locator('#moderation-confirm-dialog');
  await expect(confirm).toBeVisible();
  await expect(confirm.locator('h2')).toHaveText('Remove the whole article?');
  await expect(confirm.locator('[data-confirm-action="warn"]')).toBeVisible();
  await expect(confirm.locator('[data-confirm-remove]')).toHaveCSS('background-color', 'rgb(164, 14, 38)');
  await confirm.locator('[data-dialog-close]').click();
  await expect(confirm).toBeHidden();
});

test('Assign to…, the green message, and Undo', async ({browser}, workerInfo) => {
  const page = await moderatorPage(browser, workerInfo, caseLink);
  await page.locator('.moderation-actions-menu > summary').click();
  // Actions ▾ (8705:29675): 240px; Copy link and Assign to… (nobody holds the case)
  await expect(page.locator('.moderation-actions-menu .moderation-menu-options')).toHaveCSS('width', '240px');
  await expect(page.locator('.moderation-actions-menu [data-assign-to]')).toHaveCount(0);
  await page.locator('.moderation-actions-menu [data-assign-picker]').click();

  const picker = page.locator('#moderation-assign-picker');
  await expect(picker).toBeVisible();
  await expect(picker).toHaveCSS('width', '360px');
  const you = picker.locator('.moderation-assign-list .moderation-assign-option').first();
  await expect(you).toContainText('You');
  // a check marks who holds the case: nobody
  await expect(picker.locator('[data-assignee="0"]')).toHaveAttribute('aria-selected', 'true');
  await picker.locator('.moderation-assign-filter').fill('zzz');
  await expect(picker.locator('.moderation-assign-empty')).toHaveText('No moderator matches.');
  await picker.locator('.moderation-assign-filter').fill('');
  await you.click();

  const banner = page.locator('.moderation-assign-banner');
  await expect(banner).toContainText('is now assigned to you.');
  await expect(page.locator('.moderation-case-status')).toContainText('Assigned to you');
  // its holder gets Unassign me, last
  await page.locator('.moderation-actions-menu > summary').click();
  await expect(page.locator('.moderation-actions-menu .moderation-menu-option').last()).toContainText('Unassign me');
  await page.keyboard.press('Escape');

  await banner.locator('[data-banner-undo]').click();
  await expect(page.locator('.moderation-case-status')).toContainText('Unassigned');
  await expect(page.locator('.moderation-assign-banner')).toHaveCount(0);
});

test('on a phone: one column, the − / + list and no horizontal scroll', async ({browser}, workerInfo) => {
  const page = await moderatorPage(browser, workerInfo, caseLink, {width: 375, height: 812});
  await expect(page.locator('.moderation-case-badge')).toHaveCSS('width', '40px');
  const switcher = await page.locator('.moderation-case-switcher').boundingBox();
  const hero = await page.locator('.moderation-case-hero').boundingBox();
  expect(switcher.y).toBeGreaterThan(hero.y + hero.height);
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(375);

  // a menu is a bottom sheet; a tap on its scrim closes it
  const owner = page.locator('.moderation-owner-menu');
  await owner.locator('summary').click();
  await expect(owner).toHaveAttribute('open', '');
  await page.mouse.click(20, 20);
  await expect(owner).not.toHaveAttribute('open', '');
});
