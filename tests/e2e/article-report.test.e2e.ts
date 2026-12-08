import {test, expect, type Page} from '@playwright/test';
import {login_user, load_logged_in_context} from './utils_e2e.ts';

// #539: the report form of an article, opened by the "…" menu's Report (Figma 8703:27688,
// on a phone 8703:28003). Moderation is on for this spec (tests/e2e/e2e_test.go). user2
// owns repo1, the article of "example-subject"; its README has one heading, "repo1".
const article = '/subject/example-subject/user2';

// Every browser project files the same report in one database: each signs in as another
// reader, or the second would find its reasons already reported.
const readers: Record<string, string> = {'chromium': 'user4', 'webkit': 'user5', 'Mobile Chrome': 'user8', 'Mobile Safari': 'user12'};
const reader = (projectName: string) => readers[projectName] ?? 'user4';

// What the confirmation says for an answer of POST {article}/-/report (as article-report.ts
// writes it), so a CI retry, which runs against the same database and gets the earlier
// reports back as repeats, checks the same thing.
type ReportAnswer = {filed: string[] | null, repeated: string[] | null, counts?: {filed: number, upheld: number}};
const reasonNames: Record<string, string> = {'no-source': 'No source', 'plagiarism-or-copyright': 'Plagiarism or copyright', 'doxxing': 'Doxxing'};

function repeatNoteFor(answer: ReportAnswer): string {
  const repeated = answer.repeated ?? [];
  const one = repeated.length === 1;
  if (!repeated.length) return '';
  if (!answer.filed?.length) {
    return one ?
      'You had already reported this on this part, and it is still waiting for a decision, so nothing new was filed.' :
      'You had already reported these on this part, and they are still waiting for a decision, so nothing new was filed.';
  }
  const names = new Intl.ListFormat('en', {type: 'conjunction'}).format(repeated.map((key) => `“${reasonNames[key]}”`));
  return one ?
    `You had already reported ${names} on this part, and it is still waiting for a decision, so it was not filed again.` :
    `You had already reported ${names} on this part, and they are still waiting for a decision, so they were not filed again.`;
}

function closingLineFor(answer: ReportAnswer): string {
  const counts = answer.counts ? `Your reports: ${answer.counts.filed} filed · ${answer.counts.upheld} upheld. ` : '';
  return `${counts}Thanks for keeping Forkana built on primary sources.`;
}

async function openReport(page: Page) {
  await page.goto(`${article}?mode=read`);
  await page.locator('#article-tabs .article-more-button').click();
  await page.locator('#article-tabs .article-more-report').click();
  const dialog = page.locator('dialog[data-role="article-report"]');
  await expect(dialog).toBeVisible();
  // the reasons come from GET {article}/-/report/form
  await expect(dialog.locator('.article-report-reason')).toHaveCount(10);
  return dialog;
}

test.describe('Report an article (#539)', () => {
  test.beforeAll(async ({browser}, workerInfo) => {
    await login_user(browser, workerInfo, reader(workerInfo.project.name));
  });

  test('a signed-out reader is sent to sign in', async ({page}) => {
    await page.goto(`${article}?mode=read`);
    await page.locator('#article-tabs .article-more-button').click();
    await expect(page.locator('#article-tabs .article-more-report')).toHaveAttribute('href', /\/user\/login\?redirect_to=/);
  });

  test('on a desktop: the parts, the reasons, the checks, then the report is sent', async ({browser}, workerInfo) => {
    const context = await load_logged_in_context(browser, workerInfo, reader(workerInfo.project.name));
    const page = await context.newPage();
    await page.setViewportSize({width: 1440, height: 1000});
    // (a reader who watches the article in the fixtures stops first, for "Watch this article")
    await page.goto(`${article}?mode=read`);
    const watchButton = page.locator('#article-tabs [data-role="article-watch"]');
    await watchButton.evaluate((button: HTMLElement) => {
      if (button.getAttribute('data-watching') === 'true') button.click();
    });
    await expect(watchButton).toHaveAttribute('data-watching', 'false');
    const dialog = await openReport(page);

    // 620px wide (Dialog / Report 8703:27732), the article named under the title
    expect((await dialog.boundingBox()).width).toBe(620);
    await expect(dialog.locator('.article-report-subtitle')).toHaveText('user2 / example-subject');
    await expect(dialog.locator('.article-report-help')).toHaveAttribute('href', /\/help\/what-can-be-reported$/);

    // the groups and the form's own captions; "No reliable source" is "No source"
    await expect(dialog.locator('.article-report-group')).toHaveText(['Harmful or unsafe', 'Accuracy and quality']);
    const noSource = dialog.locator('.article-report-reason[data-reason="no-source"]');
    await expect(noSource.locator('.article-report-reason-name')).toHaveText('No source');
    await expect(noSource.locator('.article-report-reason-caption')).toHaveText('A factual claim with no source, or with a source nobody can check.');

    // the form starts on its first field
    await expect(dialog.locator('[data-role="article-report-select"]')).toBeFocused();

    // nothing ticked: Report article is unavailable (1.1a 8159:630)
    const submit = dialog.locator('[data-role="article-report-submit"]');
    await expect(submit).toBeDisabled();
    await expect(dialog.locator('[data-role="article-report-select-text"]')).toHaveText('Choose a section');

    // "Which part?": the heading, then the whole article after a divider (1.1e 8705:28991)
    await dialog.locator('[data-role="article-report-select"]').click();
    const parts = dialog.locator('[data-role="article-report-part-list"]');
    await expect(parts).toBeVisible();
    await expect(parts.getByRole('option')).toHaveText(['repo1', 'The whole article']);
    await expect(parts.locator('.article-report-part-list-divider')).toHaveCount(1);
    await page.keyboard.press('Escape');
    await expect(parts).toBeHidden();
    await expect(dialog).toBeVisible();

    // ticking a reason shows its explanation and makes the report available
    await noSource.locator('.article-report-checkbox').check();
    await expect(noSource.locator('.article-report-textarea')).toBeVisible();
    await expect(submit).toBeEnabled();
    const plagiarism = dialog.locator('.article-report-reason[data-reason="plagiarism-or-copyright"]');
    await plagiarism.locator('.article-report-checkbox').check();
    await expect(plagiarism.locator('.article-report-textarea')).toHaveAttribute('placeholder', 'What was copied, and from where?');
    await noSource.locator('.article-report-textarea').fill('The only reference is a fan video.');

    // a missing part and a missing explanation are said (1.1b 8159:771); nothing is sent
    await submit.click();
    await expect(dialog.locator('[data-role="article-report-part-error"]')).toBeVisible();
    await expect(plagiarism.locator('.article-report-validation')).toHaveText('Tell us why you ticked “Plagiarism or copyright”.');
    await expect(plagiarism.locator('.article-report-textarea')).toHaveCSS('border-top-color', 'rgb(207, 34, 46)');
    await expect(noSource.locator('.article-report-validation')).toBeHidden();

    await dialog.locator('[data-role="article-report-select"]').click();
    await parts.getByRole('option', {name: 'repo1'}).click();
    await expect(dialog.locator('[data-role="article-report-select-text"]')).toHaveText('repo1');
    await expect(dialog.locator('[data-role="article-report-part-error"]')).toBeHidden();
    await plagiarism.locator('.article-report-textarea').fill('Copied from history.com without credit.');
    await expect(plagiarism.locator('.article-report-validation')).toBeHidden();

    // While the report is being sent (held back here), the form can't be closed, so it
    // can't be reopened and sent a second time with a new client token.
    let posts = 0;
    let release: () => void;
    const held = new Promise<void>((resolve) => { release = resolve });
    await page.route('**/-/report', async (route) => {
      if (route.request().method() === 'POST') {
        posts++;
        await held;
      }
      await route.continue();
    });
    const answered = page.waitForResponse((r) => r.url().endsWith('/-/report') && r.request().method() === 'POST');
    await submit.click();
    await expect.poll(() => posts).toBe(1);
    await expect(submit).toBeDisabled();
    await expect(dialog.locator('[data-role="article-report-cancel"]')).toBeDisabled();
    await expect(dialog.locator('[data-role="article-report-close"]')).toBeDisabled();
    await page.keyboard.press('Escape');
    await expect(dialog).toBeVisible();
    release();
    const response = await answered;
    expect(response.status()).toBe(200);
    expect(posts).toBe(1);
    const body = await response.json();
    // (a CI retry runs against the same database: then the reasons come back as repeats)
    expect(['filed', 'already_reported']).toContain(body.status);
    expect(body.part).toEqual({id: 'user-content-repo1', kind: 'section', title: 'repo1'});
    expect([...body.filed ?? [], ...body.repeated ?? []].sort()).toEqual(['no-source', 'plagiarism-or-copyright']);

    // #540: the confirmation in place of the form (Dialog / Report submitted 8159:1272)
    const done = dialog.locator('[data-role="article-report-done"]');
    await expect(done).toBeVisible();
    await expect(dialog.locator('[data-role="article-report-form"]')).toBeHidden();
    expect((await dialog.boundingBox()).width).toBe(480);
    await expect(done.locator('#article-report-done-title')).toHaveText('Thanks, we’ve got your report');
    // its header is the form's: #f6f8fa over a 1px #d1d9e0 70% rule (8703:27733)
    const header = done.locator('.article-report-done-title');
    await expect(header).toHaveCSS('background-color', 'rgb(246, 248, 250)');
    await expect(header).toHaveCSS('border-bottom-width', '1px');
    await expect(header).toHaveCSS('border-bottom-color', 'color(srgb 0.819608 0.85098 0.878431 / 0.7)');
    await expect(done.locator('.article-report-done-text')).toHaveText('A moderator will review example-subject, usually within 2 days. We’ll notify you of the outcome. The author won’t see who reported it.');
    await expect(done.locator('.article-report-chip')).toHaveText(['No source', 'Plagiarism or copyright']);
    await expect(done.locator('[data-role="article-report-done-part"]')).toHaveText('“repo1”');
    // (on a first run: no repeat note, and "Your reports: 2 filed · 0 upheld.")
    const note = done.locator('[data-role="article-report-done-repeated"]');
    await expect(note).toBeVisible({visible: repeatNoteFor(body) !== ''});
    await expect(note).toHaveText(repeatNoteFor(body));
    expect(body.counts.filed).toBeGreaterThanOrEqual(2);
    await expect(done.locator('.article-report-done-thanks')).toHaveText(closingLineFor(body));

    // Watch this article watches it through the article's own Watch control
    const watch = done.locator('[data-role="article-report-watch"]');
    await expect(watch).toHaveText('Watch this article');
    await watch.click();
    await expect(page.locator('#article-tabs [data-role="article-watch"]')).toHaveAttribute('data-watching', 'true');
    await expect(watch).toHaveText('Watching this article');
    await expect(watch).toBeDisabled();

    // Back to article closes it
    await done.locator('[data-role="article-report-back"]').click();
    await expect(dialog).toBeHidden();

    // the same reason on the same part again, with another: only the other is filed
    await page.locator('#article-tabs .article-more-button').click();
    await page.locator('#article-tabs .article-more-report').click();
    await expect(dialog.locator('[data-role="article-report-form"]')).toBeVisible();
    await expect(done).toBeHidden();
    await dialog.locator('[data-role="article-report-select"]').click();
    await parts.getByRole('option', {name: 'repo1'}).click();
    await noSource.locator('.article-report-checkbox').check();
    await noSource.locator('.article-report-textarea').fill('Still no source.');
    const doxxing = dialog.locator('.article-report-reason[data-reason="doxxing"]');
    await doxxing.locator('.article-report-checkbox').check();
    await doxxing.locator('.article-report-textarea').fill('A home address in the second paragraph.');
    const [again] = await Promise.all([
      page.waitForResponse((r) => r.url().endsWith('/-/report') && r.request().method() === 'POST'),
      submit.click(),
    ]);
    const second: ReportAnswer = await again.json();
    expect(second.repeated).toContain('no-source');
    await expect(done).toBeVisible();
    await expect(done.locator('.article-report-chip')).toHaveText(['Doxxing', 'No source']);
    // (on a first run: 'You had already reported “No source” on this part, and it is still
    // waiting for a decision, so it was not filed again.')
    await expect(note).toHaveText(repeatNoteFor(second));
    await expect(done.locator('.article-report-done-thanks')).toHaveText(closingLineFor(second));
    await expect(watch).toBeDisabled();
    await done.locator('[data-role="article-report-done-close"]').click();
    await expect(dialog).toBeHidden();
    await context.close();
  });

  test('on a phone: the confirmation is a sheet as tall as its content', async ({browser}, workerInfo) => {
    const context = await load_logged_in_context(browser, workerInfo, reader(workerInfo.project.name));
    const page = await context.newPage();
    await page.setViewportSize({width: 375, height: 812});
    const dialog = await openReport(page);
    await dialog.locator('[data-role="article-report-select"]').click();
    await dialog.getByRole('option', {name: 'The whole article'}).click();
    const offTopic = dialog.locator('.article-report-reason[data-reason="off-topic-or-spam"]');
    await offTopic.locator('.article-report-checkbox').check();
    await offTopic.locator('.article-report-textarea').fill('An advert for a shop.');
    await dialog.locator('[data-role="article-report-submit"]').click();

    const done = dialog.locator('[data-role="article-report-done"]');
    await expect(done).toBeVisible();
    await expect(done.locator('[data-role="article-report-done-part"]')).toHaveText('The whole article');
    // (Bottom sheet 8159:1308: at the bottom, full width, shorter than the form's sheet)
    const box = await dialog.boundingBox();
    expect(box.width).toBe(375);
    expect(box.y + box.height).toBe(812);
    expect(box.y).toBeGreaterThan(72);
    const watch = await done.locator('[data-role="article-report-watch"]').boundingBox();
    const back = await done.locator('[data-role="article-report-back"]').boundingBox();
    expect(watch.width).toBeCloseTo(back.width, 0);
    // the page stays locked behind the confirmation; Back to article unlocks it
    await expect(page.locator('body')).toHaveCSS('overflow', 'hidden');
    await done.locator('[data-role="article-report-back"]').click();
    await expect(dialog).toBeHidden();
    await expect(page.locator('body')).not.toHaveCSS('overflow', 'hidden');
    await expect(page.locator('html')).not.toHaveCSS('overflow', 'hidden');
    await context.close();
  });

  test('on a phone: a bottom sheet, its "Which part?" list in the sheet', async ({browser}, workerInfo) => {
    const context = await load_logged_in_context(browser, workerInfo, reader(workerInfo.project.name));
    const page = await context.newPage();
    await page.setViewportSize({width: 375, height: 812});
    const dialog = await openReport(page);

    // the screen's width, 72px from its top (Bottom sheet / Report 8703:28006)
    const box = await dialog.boundingBox();
    expect(box.width).toBe(375);
    expect(box.y).toBe(72);
    expect(box.y + box.height).toBe(812);
    // the short captions, and the hint until a reason is ticked (8159:766)
    await expect(dialog.locator('.article-report-reason[data-reason="child-safety"] .article-report-reason-caption-short')).toHaveText('Endangers minors. Reviewed first.');
    await expect(dialog.locator('.article-report-note-tick')).toBeVisible();
    await expect(dialog.locator('.article-report-note-limit')).toBeHidden();
    await dialog.locator('.article-report-reason[data-reason="doxxing"] .article-report-checkbox').check();
    await expect(dialog.locator('.article-report-note-tick')).toBeHidden();
    await expect(dialog.locator('.article-report-note-limit')).toBeVisible();

    // the list replaces the form, with Back (8705:29325)
    await dialog.locator('[data-role="article-report-select"]').click();
    await expect(dialog.locator('.article-report-part-header')).toBeVisible();
    await expect(dialog.locator('.article-report-header')).toBeHidden();
    await expect(dialog.locator('.article-report-part-list-item').first()).toHaveCSS('min-height', '48px');
    await dialog.locator('[data-role="article-report-part-back"]').click();
    await expect(dialog.locator('.article-report-header')).toBeVisible();
    await dialog.locator('[data-role="article-report-select"]').click();
    await dialog.getByRole('option', {name: 'The whole article'}).click();
    await expect(dialog.locator('[data-role="article-report-select-text"]')).toHaveText('The whole article');

    // a failed send is said in the dialog (a toast would be under it), and the form stays
    await dialog.locator('.article-report-reason[data-reason="doxxing"] .article-report-textarea').fill('A home address.');
    await page.route('**/-/report', (route) => route.fulfill({status: 422, json: {errorMessage: 'a test failure', renderFormat: 'text'}}));
    await dialog.locator('[data-role="article-report-submit"]').click();
    await expect(dialog.getByRole('alert')).toHaveText('Your report couldn’t be sent: a test failure');
    await expect(dialog.locator('[data-role="article-report-submit"]')).toBeEnabled();
    await page.unroute('**/-/report');

    await dialog.locator('[data-role="article-report-cancel"]').click();
    await expect(dialog).toBeHidden();
    await context.close();
  });

  test('on a phone: the page behind the sheet does not scroll, the sheet does', async ({browser}, workerInfo) => {
    const context = await load_logged_in_context(browser, workerInfo, reader(workerInfo.project.name));
    const page = await context.newPage();
    await page.setViewportSize({width: 390, height: 844});
    await page.goto(`${article}?mode=read`);
    // (a page long enough to scroll)
    await page.evaluate(() => {
      const filler = document.createElement('div');
      filler.style.height = '3000px';
      document.body.append(filler);
      window.scrollTo(0, 0);
    });
    await page.locator('#article-tabs .article-more-button').click();
    await page.locator('#article-tabs .article-more-report').click();
    const dialog = page.locator('dialog[data-role="article-report"]');
    await expect(dialog.locator('.article-report-reason')).toHaveCount(10);

    // 72px from the top, down to the bottom of the screen (Bottom sheet / Report 8703:28006)
    const box = await dialog.boundingBox();
    expect(box.y).toBe(72);
    expect(box.y + box.height).toBe(844);

    // the page is locked (as under Fomantic's modals), and the sheet's scroll stays in it
    await expect(page.locator('html')).toHaveCSS('overflow', 'hidden');
    await expect(page.locator('body')).toHaveCSS('overflow', 'hidden');
    await expect(dialog.locator('.article-report-body')).toHaveCSS('overscroll-behavior-y', 'contain');

    // the sheet's body scrolls to its last reason, and Report article is on screen
    const last = dialog.locator('.article-report-reason[data-reason="something-else"]');
    await last.locator('.article-report-checkbox').check();
    await last.locator('.article-report-textarea').scrollIntoViewIfNeeded();
    await expect(last.locator('.article-report-textarea')).toBeInViewport();
    const submit = dialog.locator('[data-role="article-report-submit"]');
    await submit.scrollIntoViewIfNeeded();
    await expect(submit).toBeInViewport();
    expect(await page.evaluate(() => window.scrollY)).toBe(0);

    // closing unlocks the page (Escape here; Cancel, Back to article and a sent report too)
    await page.keyboard.press('Escape');
    await expect(dialog).toBeHidden();
    await expect(page.locator('html')).not.toHaveCSS('overflow', 'hidden');
    await expect(page.locator('body')).not.toHaveCSS('overflow', 'hidden');
    await context.close();
  });
});
