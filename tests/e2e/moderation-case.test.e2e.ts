import {test, expect} from '@playwright/test';
import {login_user, load_logged_in_context} from './utils_e2e.ts';
import type {Browser, BrowserContext, Page, WorkerInfo} from '@playwright/test';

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

// the contexts a test opens, closed after it
const contexts: BrowserContext[] = [];
test.afterEach(async () => {
  for (const context of contexts.splice(0)) await context.close();
});

test.beforeAll(async ({browser}, workerInfo) => {
  await login_user(browser, workerInfo, 'user1');
  await login_user(browser, workerInfo, 'user4');
});

async function moderatorPage(browser: Browser, workerInfo: WorkerInfo, url: string, viewport = {width: 1440, height: 1000}) {
  const context = await load_logged_in_context(browser, workerInfo, 'user1');
  contexts.push(context);
  const page = await context.newPage();
  await page.setViewportSize(viewport);
  await page.goto(url);
  return page;
}

test('a reader reports the article; the queue links to its case', async ({browser}, workerInfo) => {
  const context = await load_logged_in_context(browser, workerInfo, 'user4');
  contexts.push(context);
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

test('Assign to…, the green message, and Undo', async ({browser}, workerInfo) => {
  const page = await moderatorPage(browser, workerInfo, caseLink);
  await page.locator('.moderation-actions-menu > summary').click();
  // Actions ▾ (8705:29675): 240px; Copy link and Assign to… (nobody holds the case)
  await expect(page.locator('.moderation-actions-menu .moderation-menu-options')).toHaveCSS('width', '240px');
  await expect(page.locator('.moderation-actions-menu [data-unassign-me]')).toHaveCount(0);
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

// The decision (the #522 contract). The box is its holder's: the moderator takes the case first.
async function takeCase(page: Page, link: string) {
  const csrf = await page.evaluate(() => window.config.csrfToken);
  expect((await page.request.post(`${link}/assign`, {headers: {'X-Csrf-Token': csrf}})).status()).toBe(200);
  await page.reload();
}

test('the decision: only for its holder, the checks, the confirmation, then No violation', async ({browser}, workerInfo) => {
  const page = await moderatorPage(browser, workerInfo, caseLink);
  await expect(page.locator('#moderation-decision')).toHaveCount(0);
  await expect(page.locator('.moderation-case-cannot-decide')).toContainText('assign it to yourself');
  await takeCase(page, caseLink);

  const apply = page.locator('.moderation-apply');
  await expect(apply).toBeDisabled();
  // a site admin can't escalate: the four others, nothing chosen
  const values = await page.locator('#moderation-decision input[name="decision"]').evaluateAll((inputs: HTMLInputElement[]) => inputs.map((i) => i.value));
  expect(values).toEqual(['dismissed', 'resolved', 'sources-requested', 'removed']);
  await expect(page.locator('#moderation-decision input[name="decision"]:checked')).toHaveCount(0);

  // Request sources: the server's default deadline, 90 days at most; no passage on a whole-article report
  await page.locator('input[name="decision"][value="sources-requested"]').check();
  const deadline = page.locator('input[name="deadline"]');
  await expect(deadline).toHaveValue(/^\d{4}-\d{2}-\d{2}$/);
  await expect(deadline).toHaveAttribute('max', /^\d{4}-\d{2}-\d{2}$/);
  await expect(page.locator('input[name="passages"]')).toHaveCount(0);

  // Remove (a whole-article case): the whole article only; None or Warn, chosen by the moderator
  await page.locator('input[name="decision"][value="removed"]').check();
  await expect(page.locator('input[name="remove_scope"][value="section"]')).toHaveCount(0);
  await expect(page.locator('input[name="owner_action"]')).toHaveCount(2);
  await expect(page.locator('input[name="owner_action"]:checked')).toHaveCount(0);
  await apply.click();
  await expect(page.locator('.moderation-form-error')).toHaveText('Choose the action on user2.');
  await page.locator('input[name="owner_action"][value="warn"]').check();
  await apply.click();
  await expect(page.locator('.moderation-form-error')).toHaveText('Write a note to user2.');
  await page.locator('#moderation-owner-note').fill('Spam links.');
  await apply.click();
  const confirm = page.locator('#moderation-confirm-dialog');
  await expect(confirm).toBeVisible();
  await expect(confirm.locator('h2')).toHaveText('Remove the whole article?');
  await expect(confirm.locator('[data-confirm-action="warn"]')).toBeVisible();
  await expect(confirm.locator('[data-confirm-remove]')).toHaveCSS('background-color', 'rgb(164, 14, 38)');
  await confirm.locator('[data-dialog-close]').click();
  await expect(confirm).toBeHidden();

  // No violation needs the explanation for the reporters; then the case closes
  await page.locator('input[name="decision"][value="dismissed"]').check();
  await expect(page.locator('[data-option="dismissed"]')).toHaveCSS('border-top-width', '2px');
  await page.locator('#moderation-owner-note').fill('Nothing to change.');
  await apply.click();
  await expect(page.locator('.moderation-form-error')).toHaveText('Explain the decision to the reporters.');
  await page.locator('#moderation-reporter-note').fill('The <b>source</b> is fine.');
  await apply.click();
  await expect(page.locator('.moderation-case-status .moderation-status-label')).toHaveText('Closed');
  await expect(page.locator('#moderation-decision')).toHaveCount(0);
  const latest = page.locator('.moderation-case-latest');
  await expect(latest.locator('.moderation-latest-line strong')).toHaveText('Dismissed');
  await expect(latest.locator('[data-note="reporter"]')).toHaveText('The <b>source</b> is fine.');
  await expect(page.locator('.moderation-case-report .moderation-verdict')).toHaveText('Dismissed');
});

test('Reopen: the reason, then the case is back, its decision the earlier one', async ({browser}, workerInfo) => {
  const page = await moderatorPage(browser, workerInfo, caseLink);
  // a reopen in the decision's very second isn't seen as one by the backend
  // (Case.IsReexamining compares whole seconds): nothing on the page to wait for
  // eslint-disable-next-line playwright/no-wait-for-timeout
  await page.waitForTimeout(1100);
  await page.locator('.moderation-actions-menu > summary').click();
  await page.locator('[data-case-dialog="reopen"]').click();
  const dialog = page.locator('#moderation-reopen-dialog');
  await expect(dialog).toBeVisible();
  await dialog.locator('button[type="submit"]').click();
  await expect(dialog.locator('.moderation-form-error')).toHaveText('Write why the case is reopened.');
  await dialog.locator('textarea').fill('Dismissed by mistake.');
  await dialog.locator('button[type="submit"]').click();
  await expect(page.locator('.moderation-case-banner-info')).toContainText('Reopened: Dismissed by mistake.');
  await expect(page.locator('.moderation-case-latest h2')).toHaveText('Earlier decision');
  await expect(page.locator('.moderation-case-status .moderation-status-label')).toHaveText('Reopened');
});

let passageLink = '';

test('a passage report; Request sources with its passages', async ({browser}, workerInfo) => {
  // the passage's range, as the case's article renders it for a moderator
  const mod = await moderatorPage(browser, workerInfo, caseLink);
  const article = await (await mod.request.get(`${caseLink}/article`)).json();
  const match = /data-source-range="(\d+-\d+)"[^>]*>\s*Description for repo1/.exec(article.html);
  expect(match).not.toBeNull();

  const context = await load_logged_in_context(browser, workerInfo, 'user4');
  contexts.push(context);
  const reader = await context.newPage();
  await reader.goto('/user2/repo1');
  const csrf = await reader.evaluate(() => window.config.csrfToken);
  const form = await (await reader.request.get('/subject/example-subject/user2/-/report/form')).json();
  const resp = await reader.request.post('/subject/example-subject/user2/-/report', {
    headers: {'X-Csrf-Token': csrf},
    data: {client_token: crypto.randomUUID(), anchor: 'exact', commit_sha: form.commit_sha, range: match[1], quote: 'Description for repo1',
      reasons: [{reason: 'no-source', explanation: 'Which source?'}]},
  });
  expect(resp.status()).toBe(200);

  await mod.goto('/-/moderation');
  const row = mod.locator('.moderation-row', {hasText: 'repo1 · user2'}).filter({hasText: 'No source'});
  passageLink = await row.locator('.moderation-row-link').first().getAttribute('href');
  await mod.goto(passageLink);
  await takeCase(mod, passageLink);

  await mod.locator('input[name="decision"][value="sources-requested"]').check();
  const passages = mod.locator('input[name="passages"]');
  await expect(passages).toHaveCount(1);
  await expect(passages).toBeChecked();
  await expect(mod.locator('.moderation-passages')).toContainText('Description for repo1');
  await passages.uncheck();
  await mod.locator('#moderation-owner-note').fill('Please add a primary source.');
  await mod.locator('.moderation-apply').click();
  await expect(mod.locator('.moderation-form-error')).toHaveText('Tick at least one passage that needs a source.');
  await passages.check();
  await mod.locator('.moderation-apply').click();
  // waiting for the owner; sources are requested once
  await expect(mod.locator('.moderation-case-banner-info')).toContainText('Waiting for sources until');
  await expect(mod.locator('input[name="decision"][value="sources-requested"]')).toHaveCount(0);
});

test('Remove this section with Warn', async ({browser}, workerInfo) => {
  const page = await moderatorPage(browser, workerInfo, passageLink);
  await page.locator('input[name="decision"][value="removed"]').check();
  await expect(page.locator('input[name="remove_scope"][value="section"]')).toBeChecked();
  await page.locator('input[name="owner_action"][value="warn"]').check();
  await page.locator('#moderation-owner-note').fill('No source was added.');
  await page.locator('.moderation-apply').click();
  // removing the section commits to the article, which takes a few seconds
  await expect(page.locator('.moderation-case-status .moderation-status-label')).toHaveText('Closed', {timeout: 20000});
  await expect(page.locator('.moderation-case-latest .moderation-latest-line strong')).toHaveText('Removed');
  await expect(page.locator('.moderation-case-report .moderation-verdict')).toHaveText('Upheld');
});
