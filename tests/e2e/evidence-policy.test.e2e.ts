import {expect, test} from '@playwright/test';
import {create_first_article, delete_repo, load_logged_in_context, login_user} from './utils_e2e.ts';

// Evidence-based policy (#158): the contributing guidelines, the policy on "What can be
// reported", and the agreement under the article editor (Figma 7017:80851).
// Fixtures: user2 owns repo1, the only article of the subject "example-subject".

// rgbaOf reads a computed colour, "rgb(r, g, b)", "rgba(r, g, b, a)" or "color(srgb r g b / a)",
// as [r, g, b] in whole 0–255 and a in 0–1 to two decimals.
function rgbaOf(css: string): number[] {
  const srgb = /^color\(srgb ([\d.]+) ([\d.]+) ([\d.]+)(?: \/ ([\d.]+))?\)$/.exec(css);
  const rgb = /^rgba?\(([\d.]+),\s*([\d.]+),\s*([\d.]+)(?:,\s*([\d.]+))?\)$/.exec(css);
  const m = srgb ?? rgb;
  if (!m) throw new Error(`not a colour this test reads: ${css}`);
  const scale = srgb ? 255 : 1;
  return [Math.round(Number(m[1]) * scale), Math.round(Number(m[2]) * scale), Math.round(Number(m[3]) * scale), Math.round(Number(m[4] ?? 1) * 100) / 100];
}

test.describe('Evidence-based policy (#158)', () => {
  test('the contributing guidelines put evidence first and say what counts as evidence', async ({page}) => {
    await page.setViewportSize({width: 1440, height: 900});
    await page.goto('/help/contributing-guidelines');
    await expect(page.locator('.help-nav-item.active')).toHaveAttribute('href', '/help/contributing-guidelines');
    const policy = page.locator('[data-role="evidence-policy"]');
    await expect(policy).toContainText('Evidence-based content is Forkana’s #1 policy, above all others.');
    await expect(policy).toContainText('Articles that make big claims without supporting evidence can be deleted. Repeat violations lead to a ban.');
    await expect(policy).not.toContainText('banned'); // a first offence is not a ban (Pierre's decision)
    await expect(policy).toContainText('Every factual claim');
    await expect(page.locator('#evidence a', {hasText: 'primary-source material'})).toHaveAttribute('href', 'https://en.wikipedia.org/wiki/Primary_source');
    await expect(page.locator('#evidence .help-examples-box')).toHaveCount(2);
    await expect(page.locator('#consequences a.help-reason-link')).toHaveAttribute('href', '/help/what-can-be-reported#no-source');

    // "What can be reported" shows the same policy above the reasons, linking here
    await page.goto('/help/what-can-be-reported');
    await expect(page.locator('[data-role="evidence-policy"]')).toContainText('#1 policy');
    await expect(page.locator('[data-role="evidence-policy"] a.help-reason-link')).toHaveAttribute('href', '/help/contributing-guidelines');
  });

  test.describe('the article editor', () => {
    test.beforeAll(async ({browser}, workerInfo) => {
      await login_user(browser, workerInfo, 'user2');
    });

    test('Submit without the agreement scrolls to it and turns it red until ticked; ticked, it submits', async ({browser}, workerInfo) => {
      const context = await load_logged_in_context(browser, workerInfo, 'user2');
      const page = await context.newPage();
      await page.goto('/article/user2/example-subject?mode=edit');
      await page.locator('#article-summary-input').fill('A summary written by an E2E test');
      await expect(page.locator('.toastui-editor').first()).toBeAttached({timeout: 20000});

      const box = page.locator('[data-role="evidence-agreement"]');
      await expect(box).toContainText('I agree to abide by the Contributing Guidelines and to provide evidence-based sources for all claims in this article.');
      await expect(box.locator('a')).toHaveAttribute('href', '/help/contributing-guidelines');
      // Frame 758532253: 12px padding, here 11px + the 1px border; 8px corners; Inter 400 12/20
      expect(await box.evaluate((el) => {
        const s = getComputedStyle(el);
        return [s.paddingTop, s.borderTopWidth, s.borderTopLeftRadius];
      })).toEqual(['11px', '1px', '8px']);
      expect(await box.locator('label').evaluate((el) => [getComputedStyle(el).fontSize, getComputedStyle(el).lineHeight])).toEqual(['12px', '20px']);

      let editRequests = 0;
      await page.route('**/_edit/**', async (route) => {
        editRequests++;
        await route.fulfill({status: 200, contentType: 'application/json', body: '{}'});
      });
      await page.locator('#submit-changes-button').click();
      await expect(box).toHaveClass(/is-missing/);
      await expect(box).toBeInViewport();
      expect(editRequests).toBe(0);
      // the unticked state (Frame 758532253 7017:67157): #b3261e @8% inside a 1px #cf222e
      // border; the label keeps its #1f2328 Inter 400 12/20 and its #4e40fa link. It stays.
      // the colours as rounded numbers: each browser writes a computed colour its own way
      // ("rgb(…)", "color(srgb …)"; review of 2026-12-14, #24)
      const colors = async () => {
        const s = await box.evaluate((el) => {
          const own = getComputedStyle(el);
          const label = getComputedStyle(el.querySelector('label'));
          const link = getComputedStyle(el.querySelector('a'));
          return {bg: own.backgroundColor, border: own.borderTopColor, borderWidth: own.borderTopWidth, text: label.color, size: label.fontSize, weight: label.fontWeight, link: link.color};
        });
        return {...s, bg: rgbaOf(s.bg), border: rgbaOf(s.border), text: rgbaOf(s.text), link: rgbaOf(s.link)};
      };
      const missing = {bg: [179, 38, 30, 0.08], border: [207, 34, 46, 1], borderWidth: '1px', text: [31, 35, 40, 1], size: '12px', weight: '400', link: [78, 64, 250, 1]};
      expect(await colors()).toEqual(missing);
      await page.waitForTimeout(1500); // eslint-disable-line playwright/no-wait-for-timeout -- a state, not a flash: still there later
      expect(await colors()).toEqual(missing);

      // ticked, it is back to its 1px #d1d9e0 @70% border on no fill
      await box.locator('input[type="checkbox"]').check();
      await expect(box).not.toHaveClass(/is-missing/);
      expect(await colors()).toMatchObject({bg: [0, 0, 0, 0], border: [209, 217, 224, 0.7]});
      await page.locator('#submit-changes-button').click();
      await expect.poll(() => editRequests).toBe(1);
      await context.close();
    });

    test('the first version of an article needs the agreement too', async ({browser}, workerInfo) => {
      const subject = `e2e-evidence-${workerInfo.workerIndex}-${Date.now()}`;
      const context = await load_logged_in_context(browser, workerInfo, 'user2');
      const page = await context.newPage();
      let repoName = subject;
      try {
        repoName = await create_first_article(page, 'user2', subject);
        await page.locator('#article-summary-input').fill('A summary written by an E2E test');
        await expect(page.locator('#commit-button')).toBeEnabled({timeout: 10000});
        const box = page.locator('[data-role="evidence-agreement"]');
        await expect(box).toBeVisible();
        // a wrongful submit would post to _new: count the posts (review #38)
        let posts = 0;
        await page.route('**/_new/**', async (route) => {
          if (route.request().method() === 'POST') posts++;
          await route.continue();
        });
        await page.locator('#commit-button').click();
        await expect(box).toHaveClass(/is-missing/);
        await page.waitForTimeout(500); // eslint-disable-line playwright/no-wait-for-timeout -- a post would have started by now
        expect(posts).toBe(0);
      } finally {
        try {
          await delete_repo(page, workerInfo, 'user2', repoName);
        } catch {
          // best effort
        }
        await context.close();
      }
    });
  });
});
