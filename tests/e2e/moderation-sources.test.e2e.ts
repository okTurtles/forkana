import {env} from 'node:process';
import {test, expect, request} from '@playwright/test';
import {login_user, load_logged_in_context} from './utils_e2e.ts';
import type {Browser, BrowserContext, Page, WorkerInfo} from '@playwright/test';

// A request for sources, from both sides (#545): the owner's banner, note and Needs a source
// marker on the article page (custom/templates/shared/repo/source_requests.tmpl, Figma 1.8
// 8159:4099), then the case page's flagged claims and Keep waiting (case.tmpl). tests/e2e/
// e2e_test.go runs this spec (moderationSpecs) with moderation on and set up. user1 (a site
// admin) moderates; user4 reports a passage of user2's article (repo1, subject
// "example-subject"). The tests share one server, so they run in order, in Chromium only.
test.describe.configure({mode: 'serial', retries: 0});
// eslint-disable-next-line playwright/no-skipped-test
test.skip(({browserName, isMobile}) => browserName !== 'chromium' || isMobile, 'shared moderation state: Chromium desktop only');

const articleURL = '/subject/example-subject/user2';
const note = 'Please add a <b>primary</b> source.';
let passageLink = '';

const contexts: BrowserContext[] = [];
test.afterEach(async () => {
  for (const context of contexts.splice(0)) await context.close();
});

test.beforeAll(async ({browser}, workerInfo) => {
  await login_user(browser, workerInfo, 'user1');
  await login_user(browser, workerInfo, 'user2');
  await login_user(browser, workerInfo, 'user4');
});

async function pageAs(browser: Browser, workerInfo: WorkerInfo, user: string, url: string): Promise<Page> {
  const context = await load_logged_in_context(browser, workerInfo, user);
  contexts.push(context);
  const page = await context.newPage();
  await page.setViewportSize({width: 1440, height: 1000});
  await page.goto(url);
  return page;
}

async function report(reader: Page, data: Record<string, unknown>) {
  const csrf = await reader.evaluate(() => window.config.csrfToken);
  const resp = await reader.request.post(`${articleURL}/-/report`, {
    headers: {'X-Csrf-Token': csrf},
    data: {client_token: crypto.randomUUID(), reasons: [{reason: 'no-source', explanation: 'Which source?'}], ...data},
  });
  expect(resp.status()).toBe(200);
}

async function caseLinkOf(mod: Page, rowText: string): Promise<string> {
  await mod.goto('/-/moderation');
  const row = mod.locator('.moderation-row', {hasText: rowText}).filter({hasText: 'No source'});
  return row.locator('.moderation-row-link').first().getAttribute('href');
}

async function takeCase(page: Page, link: string) {
  const csrf = await page.evaluate(() => window.config.csrfToken);
  expect((await page.request.post(`${link}/assign`, {headers: {'X-Csrf-Token': csrf}})).status()).toBe(200);
  await page.goto(link);
}

test('a reader reports a passage; a moderator requests sources on it', async ({browser}, workerInfo) => {
  const reader = await pageAs(browser, workerInfo, 'user4', '/user2/repo1');
  // a whole-article report first: its case's article gives the passage's range
  await report(reader, {anchor: 'whole'});
  const mod = await pageAs(browser, workerInfo, 'user1', '/-/moderation');
  const wholeLink = await caseLinkOf(mod, 'The whole article · user2');
  const article = await (await mod.request.get(`${wholeLink}/article`)).json();
  const match = /data-source-range="(\d+-\d+)"[^>]*>\s*Description for repo1/.exec(article.html);
  expect(match).not.toBeNull();
  const form = await (await reader.request.get(`${articleURL}/-/report/form`)).json();
  await report(reader, {anchor: 'exact', commit_sha: form.commit_sha, range: match[1], quote: 'Description for repo1'});

  passageLink = await caseLinkOf(mod, 'repo1 · user2');
  await takeCase(mod, passageLink);
  await mod.locator('input[name="decision"][value="sources-requested"]').check();
  await mod.locator('#moderation-owner-note').fill(note);
  await mod.locator('.moderation-apply').click();
  await expect(mod.locator('.moderation-case-banner-info')).toContainText('Waiting for sources until');
  // the flagged claim, to mark sourced; the case waits for the owner, so no Keep waiting
  const claims = mod.locator('.moderation-case-sources .moderation-source');
  await expect(claims).toHaveCount(1);
  await expect(claims).toContainText('“Description for repo1”');
  await expect(mod.locator('.moderation-case-sources .moderation-box-subtitle')).toHaveText('0 of 1 sourced');
  await expect(mod.locator('.moderation-keep-waiting')).toHaveCount(0);
});

test('the owner sees the banner, the moderators’ note and the marker; a reader sees none', async ({browser}, workerInfo) => {
  const owner = await pageAs(browser, workerInfo, 'user2', articleURL);
  // Banner / Candidate for removal (owner) 8159:4227
  const banner = owner.locator('#article-source-banner');
  await expect(banner).toBeVisible();
  await expect(banner).toContainText('A section may be removed: 1 claim needs a source by');
  await expect(banner).toHaveCSS('background-color', 'rgb(255, 235, 233)');
  await expect(banner.locator('.article-source-banner-title')).toHaveCSS('color', 'rgb(209, 36, 47)');
  await expect(banner.locator('.article-source-banner-add')).toHaveAttribute('href', `${articleURL}?view=article&mode=edit`);
  await expect(banner).not.toContainText('Reply');
  // Moderator note 8159:4146: signed as the team, the note as plain text
  const card = owner.locator('.article-source-note');
  await expect(card.locator('.article-source-note-title')).toHaveText('Note from the moderation team');
  await expect(card.locator('.article-source-note-text')).toHaveText(note);
  await expect(card.locator('b')).toHaveCount(0);
  await expect(card.locator('.article-source-note-count')).toHaveText('0 of 1 flagged claims sourced');
  await expect(card).toHaveCSS('border-radius', '6px');
  // Flagged passage (owner) 8159:4172: on its block, with Cite this
  const flagged = owner.locator('.article-content .article-source-flagged');
  await expect(flagged).toHaveCount(1);
  await expect(flagged).toContainText('Description for repo1');
  await expect(flagged.locator('.article-source-flag-label')).toHaveText('Needs a source');
  await expect(flagged).toHaveCSS('border-left-width', '3px');
  await expect(flagged.locator('.article-source-flag-cite')).toHaveAttribute('href', `${articleURL}?view=article&mode=edit`);
  // the edit mode: the claim listed under the note, the banner still there
  await owner.locator('#article-tabs a.item', {hasText: 'Edit'}).click();
  await expect(owner.locator('.article-source-note .article-source-claim')).toContainText('Description for repo1');
  await expect(owner.locator('#article-source-banner')).toBeVisible();

  const reader = await pageAs(browser, workerInfo, 'user4', articleURL);
  await expect(reader.locator('.article-content')).toContainText('Description for repo1');
  await expect(reader.locator('#article-source-banner')).toHaveCount(0);
  await expect(reader.locator('.article-source-note')).toHaveCount(0);
  await expect(reader.locator('.article-source-flagged')).toHaveCount(0);
});

test('a moderator marks the claim sourced, then takes the mark back', async ({browser}, workerInfo) => {
  const mod = await pageAs(browser, workerInfo, 'user1', passageLink);
  const claim = mod.locator('.moderation-case-sources .moderation-source');
  await claim.locator('[data-mark-sourced="true"]').click();
  await expect(mod.locator('[data-assign-banner-slot]')).toContainText('You marked a claim as sourced.');
  await expect(claim.locator('.moderation-status-label')).toHaveText('Sourced');
  await expect(mod.locator('.moderation-case-sources .moderation-box-subtitle')).toHaveText('1 of 1 sourced');

  // the owner's marker is gone, and the count follows
  const owner = await pageAs(browser, workerInfo, 'user2', articleURL);
  await expect(owner.locator('.article-source-note-count')).toHaveText('1 of 1 flagged claims sourced');
  await expect(owner.locator('.article-source-flagged')).toHaveCount(0);

  await claim.locator('[data-mark-sourced="false"]').click();
  await expect(mod.locator('[data-assign-banner-slot]')).toContainText('You took back the mark on a claim.');
  await expect(claim.locator('.moderation-status-label')).toHaveText('Needs a source');
});

test('the owner edits the passage; the moderator keeps waiting', async ({browser}, workerInfo) => {
  // the owner changes the flagged paragraph through the API: the case comes back
  const baseURL = `${(env.GITEA_URL || 'http://localhost:3000').replace(/\/+$/, '')}/`;
  const api = await request.newContext({baseURL, extraHTTPHeaders: {Authorization: `Basic ${Buffer.from('user2:password').toString('base64')}`}});
  try {
    const file = await (await api.get('api/v1/repos/user2/repo1/contents/README.md')).json();
    const text = Buffer.from(file.content, 'base64').toString('utf8').replace('Description for repo1', 'Description for repo1, from its own README.');
    const resp = await api.put('api/v1/repos/user2/repo1/contents/README.md', {data: {sha: file.sha, content: Buffer.from(text).toString('base64'), message: 'Add a source'}});
    expect(resp.status(), await resp.text()).toBe(200);
  } finally {
    await api.dispose();
  }

  const mod = await pageAs(browser, workerInfo, 'user1', passageLink);
  await expect(mod.locator('.moderation-case-banner-warning')).toContainText('A source was added.');
  const keepWaiting = mod.locator('.moderation-sticky-bar .moderation-keep-waiting');
  await expect(keepWaiting).toBeVisible();
  await keepWaiting.click();
  await expect(mod.locator('[data-assign-banner-slot]')).toContainText('The case waits for the owner’s sources again');
  await expect(mod.locator('.moderation-case-banner-info')).toContainText('Waiting for sources until');
  await expect(mod.locator('.moderation-keep-waiting')).toHaveCount(0);
});
