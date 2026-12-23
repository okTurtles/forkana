import {expect, test, type Page} from '@playwright/test';
import {create_first_article, delete_repo, disableGeneratedHooks, load_logged_in_context, login_user, normalizeSubjectTitle, fill_article_requirements} from './utils_e2e.ts';

// Internal links and external references (issue #399).
// Fixtures: user2 owns repo1, the only article of the subject "example-subject".

type ToastEditorContainer = HTMLElement & {_giteaToastEditor?: {getMarkdown: () => string, setMarkdown: (m: string) => void, changeMode: (m: string) => void}};

async function openArticleEditor(page: Page): Promise<void> {
  await page.goto('/article/user2/example-subject?mode=edit');
  await fill_article_requirements(page);
  await expect(page.locator('.toastui-editor-ww-container .ProseMirror')).toBeVisible({timeout: 20000});
}

function markdownOf(page: Page): Promise<string> {
  return page.locator('#toast-editor-container').evaluate((el) => (el as ToastEditorContainer)._giteaToastEditor.getMarkdown());
}

// What Toast UI's Visual serializer rewrites: list items holding indented code, escaped
// brackets and parentheses, two-space list indents, runs of blank lines (the Wikipedia import
// of "Outline of natural science").
const IMPORTED = [
  'The following [outline](./Outline_\\(list\\) "Outline \\(list\\)") is an overview:',
  '',
  '**[Natural science](./Natural_science "Natural science")** – a branch of science. Each of these are natural sciences.',
  '',
  '  * Branch of [science](./Outline_of_science "Outline of science").[\\[1\\]](./Outline#cite_note-1)',
  '  * Physical science \\(organic chemistry, for example\\).',
  '',
  '',
  '',
  '#### Astronomy',
  '',
  '  *     * [Astronomy](./Outline_of_astronomy "Outline of astronomy") – the universe \\(such as galaxies\\). ',
  '      * [Astrobiology](./Astrobiology "Astrobiology") – life in the universe',
  '',
  '',
  '',
  'Last paragraph.',
  '',
].join('\n');

// Commits markdown as the article of a new subject, through the first-article editor, and
// returns the repository's name.
async function commitImportedArticle(page: Page, subject: string, markdown: string): Promise<string> {
  const repoName = await create_first_article(page, 'user2', subject);
  await disableGeneratedHooks('user2', repoName);
  await setMarkdown(page, markdown);
  await expect(page.locator('#commit-button')).toBeEnabled({timeout: 10000});
  await fill_article_requirements(page);
  await page.locator('#commit-button').click();
  await page.waitForURL(`**/subject/${normalizeSubjectTitle(subject)}/user2**`, {timeout: 30000});
  return repoName;
}

// Puts the Visual editor's caret right after text.
async function caretAfter(page: Page, text: string): Promise<void> {
  await page.locator('.toastui-editor-ww-container .ProseMirror').click();
  await page.locator('#toast-editor-container').evaluate((el, t) => {
    const view = (el as any)._giteaToastEditor.wwEditor.view;
    let at = -1;
    view.state.doc.descendants((node: any, pos: number) => {
      const i = node.isText ? node.text.indexOf(t) : -1;
      if (at < 0 && i >= 0) at = pos + i + t.length;
      return at < 0;
    });
    if (at < 0) throw new Error(`text not found: ${t}`);
    view.dispatch(view.state.tr.setSelection(view.state.selection.constructor.create(view.state.doc, at)));
  }, text);
}

async function setMarkdown(page: Page, markdown: string): Promise<void> {
  await page.locator('#toast-editor-container').evaluate((el, m) => (el as ToastEditorContainer)._giteaToastEditor.setMarkdown(m), markdown);
}

// clicks inside the first "[^n]" marker of the Source editor, on the left edge of its first
// digit, so the caret lands between "^" and the number: a click right before or after a marker
// only places the caret (review #9). It waits for the marker, and says which one it missed.
async function clickInsideMarker(page: Page, marker: string): Promise<void> {
  const find = () => page.locator('.toastui-editor-md-container .ProseMirror').evaluate((root, m) => {
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node; node = walker.nextNode()) {
      const i = node.textContent.indexOf(m);
      if (i < 0) continue;
      const range = document.createRange();
      range.setStart(node, i + 2);
      range.setEnd(node, i + 3);
      const r = range.getBoundingClientRect();
      return {x: r.left + 1, y: r.top + r.height / 2};
    }
    return null;
  }, marker);
  await expect.poll(find, {message: `the marker ${marker} is not in the Source editor`}).not.toBeNull();
  const point = await find();
  await page.mouse.click(point.x, point.y);
}

// puts the caret at the end of the Visual editor's document
async function caretAtEnd(page: Page): Promise<void> {
  await page.locator('.toastui-editor-ww-container .ProseMirror').click();
  await page.keyboard.press('ControlOrMeta+End');
}

test.describe('Citations and internal links', () => {
  test.setTimeout(60000);
  // desktop flows: on a phone the tools open as full-screen sheets and the markers as a
  // bottom sheet instead of hover cards
  // eslint-disable-next-line playwright/no-skipped-test
  test.skip(({isMobile}) => isMobile, 'desktop layout');

  test.beforeAll(async ({browser}, workerInfo) => {
    await login_user(browser, workerInfo, 'user2');
  });

  test('"[[" links to a subject, and to an author\'s article from the list beside it', async ({browser}, workerInfo) => {
    const context = await load_logged_in_context(browser, workerInfo, 'user2');
    const page = await context.newPage();
    await openArticleEditor(page);
    await setMarkdown(page, 'Landings.\n');
    await caretAtEnd(page);

    await page.keyboard.type(' See [[example');
    const search = page.locator('.citation-subject-search');
    await expect(search.locator('.citation-subject-row').first()).toContainText('example-subject', {timeout: 10000});
    await expect(search.locator('.citation-subject-row').first()).toContainText('Subject · 1 article');
    // #158: the keyboard hints (7017:81034)
    await expect(search.locator('.citation-subject-hints')).toHaveText('↑↓ move↵ link subject→ articles');
    await page.keyboard.press('Enter');
    await expect(search).toHaveCount(0);
    await expect.poll(() => markdownOf(page)).toContain('See [example-subject](subject/example-subject)');

    // → opens the subject's articles beside the list (7017:81035): the whole subject first,
    // then each author's article with its sources and update; link to user2's
    await page.keyboard.type(' and [[example');
    await expect(search.first().locator('.citation-subject-row').first()).toContainText('example-subject', {timeout: 10000});
    await page.keyboard.press('ArrowRight');
    const side = page.locator('.citation-subject-side');
    await expect(side.locator('.citation-subject-row')).toHaveCount(2, {timeout: 10000});
    await expect(side.locator('.citation-subject-row').first()).toContainText('The whole subject. Readers pick an article');
    await expect(side.locator('.citation-subject-group')).toHaveText('Or a specific article');
    await expect(side.locator('.citation-subject-row').nth(1)).toContainText('by user2');
    // its sources; the fixture's article has no update time, so no "updated" (review #38)
    await expect(side.locator('.citation-subject-row').nth(1)).toContainText('0 sources');
    await expect(side.locator('.citation-subject-row').nth(1)).not.toContainText('updated');
    await page.keyboard.press('ArrowDown');
    await page.keyboard.press('Enter');
    await expect.poll(() => markdownOf(page)).toContain('and [example-subject](subject/example-subject/user2)');
    await expect(side).toHaveCount(0);

    // "[[Subject/Owner#" lists the article's sections (7017:81405): the link reads
    // "Subject › Section" and goes to that heading
    await page.keyboard.type(' and [[example-subject/user2#');
    await expect(search.locator('.citation-subject-heading')).toHaveText('Sections in example-subject · by user2', {timeout: 10000});
    await expect(search.locator('.citation-subject-row .citation-subject-name')).toHaveText(['Top of the article', 'repo1']);
    await page.keyboard.press('ArrowDown');
    await page.keyboard.press('Enter');
    await expect.poll(() => markdownOf(page)).toContain('and [example-subject › repo1](subject/example-subject/user2#repo1)');

    // a subject nobody created yet
    await page.keyboard.type(' or [[Nobody wrote this');
    await expect(search.locator('.citation-subject-new')).toContainText('Nobody wrote this', {timeout: 10000});
    await search.locator('.citation-subject-new').click();
    await expect.poll(() => markdownOf(page)).toContain('or [Nobody wrote this](subject/Nobody wrote this)');

    // Esc leaves the words
    await page.keyboard.type(' [[just words');
    await expect(search).toBeVisible();
    await page.keyboard.press('Escape');
    await expect(search).toHaveCount(0);
    await expect.poll(() => markdownOf(page)).toContain(' just words');
    expect(await markdownOf(page)).not.toContain('[[just words');

    // the links stay links after a round trip through the Source editor
    await page.locator('.toastui-editor-mode-switch .tab-item', {hasText: 'Source editor'}).click();
    await page.locator('.toastui-editor-mode-switch .tab-item', {hasText: 'Visual editor'}).click();
    await expect(page.locator('.toastui-editor-ww-container .ProseMirror a', {hasText: 'Nobody wrote this'})).toHaveAttribute('href', 'subject/Nobody wrote this');
    expect(await markdownOf(page)).toContain('[Nobody wrote this](subject/Nobody wrote this)');
    await context.close();
  });

  test('a web address in the link search becomes a citation or a plain link', async ({browser}, workerInfo) => {
    const context = await load_logged_in_context(browser, workerInfo, 'user2');
    const page = await context.newPage();
    await openArticleEditor(page);
    await setMarkdown(page, 'Text.\n');
    await caretAtEnd(page);

    await page.locator('.forkana-subject-link').click();
    await page.keyboard.type('https://www.nasa.gov/');
    // a typed address is offered as a citation on Enter (or when pasted), not while typing
    await page.keyboard.press('Enter');
    const popover = page.locator('.citation-link-url');
    await expect(popover).toBeVisible({timeout: 10000});
    await expect(popover.locator('.citation-banner')).toContainText('reference [1]');
    await popover.locator('[data-action="plain"]').click();
    await expect.poll(() => markdownOf(page)).toContain('Text.[https://www.nasa.gov/](https://www.nasa.gov/)');
    await context.close();
  });

  test('the toolbar: Link then the Cite quote icon, with their tooltips (#158)', async ({browser}, workerInfo) => {
    const context = await load_logged_in_context(browser, workerInfo, 'user2');
    const page = await context.newPage();
    await openArticleEditor(page);
    // Frame 758532240 7017:80844: quote, code, link, then the 28×24 quote-mark icon
    const link = page.locator('.toastui-editor-defaultUI-toolbar .forkana-subject-link');
    const cite = page.locator('.toastui-editor-defaultUI-toolbar .forkana-cite');
    await expect(link).toHaveAttribute('aria-label', 'Insert internal link ([[)');
    await expect(cite).toHaveAttribute('aria-label', /^Insert external citation \((Ctrl\+Shift\+K|⌘⇧K)\)$/);
    const linkBox = await link.boundingBox();
    const citeBox = await cite.boundingBox();
    expect(Math.round(citeBox.width)).toBe(28);
    expect(Math.round(citeBox.height)).toBe(24);
    expect(citeBox.x).toBeGreaterThan(linkBox.x);
    expect(Math.abs(citeBox.y - linkBox.y)).toBeLessThan(2);
    await context.close();
  });

  test('Insert citation: a pasted link fills the details, Already cited reuses a source (#158)', async ({browser}, workerInfo) => {
    const context = await load_logged_in_context(browser, workerInfo, 'user2');
    const page = await context.newPage();
    // the lookup reaches the internet: answer it here
    await page.route('**/-/citation/lookup', (route) => route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({type: 'website', url: 'https://nssdc.gsfc.nasa.gov/luna2', title: 'Luna 2', site: 'NASA–NSSDC'}),
    }));
    await openArticleEditor(page);
    await setMarkdown(page, 'Luna 2 came first.\n');
    await caretAtEnd(page);

    // the quote button opens the dialog at once (7036:62858)
    await page.locator('.forkana-cite').click();
    const dialog = page.locator('.citation-dialog');
    await expect(dialog).toBeVisible();
    await expect(dialog.locator('#citation-dialog-title')).toHaveText('Insert citation');
    await expect(dialog.locator('.citation-type-tab')).toHaveText(['Website', 'Journal', 'Book', 'Other']);
    await expect(dialog.locator('.citation-type-tab[aria-checked="true"]')).toHaveText('Website');
    await expect(dialog.locator('.citation-field[data-key="url"] .citation-field-label')).toHaveText('Link *');
    await expect(dialog.locator('.citation-field[data-key="url"] .citation-field-caption')).toHaveText('Paste a link and we\'ll fill in the rest');
    // nothing to insert before the link (disabled, #dad5ff)
    const insert = dialog.locator('[data-action="insert"]');
    await expect(insert).toHaveText('Insert [1]');
    await expect(insert).toBeDisabled();
    expect(await insert.evaluate((el) => getComputedStyle(el).backgroundColor)).toBe('rgb(218, 213, 255)');
    // the dialog's frame: 600 wide, 12px corners
    const box = await dialog.boundingBox();
    expect(Math.round(box.width)).toBe(600);
    expect(await dialog.evaluate((el) => getComputedStyle(el).borderTopLeftRadius)).toBe('12px');

    await dialog.locator('.citation-field[data-key="url"] input').fill('https://nssdc.gsfc.nasa.gov/luna2');
    await dialog.locator('.citation-field[data-key="url"] input').press('Tab');
    await expect(dialog.locator('.citation-field[data-key="title"] input')).toHaveValue('Luna 2');
    await expect(dialog.locator('.citation-field[data-key="title"] .citation-field-label')).toHaveText('Title ✓');
    await expect(dialog.locator('.citation-dialog-preview-text')).toContainText('"Luna 2". NASA–NSSDC. Retrieved');
    await dialog.locator('.citation-field-location input').fill('p. 4');
    await expect(insert).toBeEnabled();
    await insert.click();
    await expect(dialog).toHaveCount(0);

    await expect.poll(() => markdownOf(page)).toContain('Luna 2 came first.[^1]');
    let markdown = await markdownOf(page);
    expect(markdown).toMatch(/\n\[\^1\]: \["Luna 2"\]\(https:\/\/nssdc\.gsfc\.nasa\.gov\/luna2\)\. \*NASA–NSSDC\*\. Retrieved \d+ \w+ \d{4}\. p\. 4\.\n/);

    // Ctrl+Shift+K, then "Already cited in this article? Choose it here": no second definition
    await page.keyboard.type(' Again.');
    await page.keyboard.press('ControlOrMeta+Shift+K');
    await expect(dialog).toBeVisible();
    await dialog.locator('.citation-reuse-toggle').click();
    await expect(dialog.locator('.citation-reuse-toggle')).toContainText('Already cited in this article? Choose it here (1 source)');
    await dialog.locator('.citation-reuse-row', {hasText: '[1]'}).click();
    await expect.poll(() => markdownOf(page)).toContain('Again.[^1]');
    markdown = await markdownOf(page);
    expect(markdown.match(/\[\^1\]:/g)).toHaveLength(1);

    // a book by hand: title and authors are required, the publisher is under More fields
    await page.keyboard.type(' A book.');
    await page.locator('.forkana-cite').click();
    await dialog.locator('.citation-type-tab', {hasText: 'Book'}).click();
    await expect(insert).toBeDisabled();
    await dialog.locator('.citation-field[data-key="title"] input').fill('A Man on the Moon');
    await dialog.locator('.citation-field[data-key="authors"] input').fill('Chaikin, Andrew');
    await dialog.locator('.citation-field[data-key="published"] input').fill('1994');
    await dialog.locator('.citation-more-fields').click();
    await dialog.locator('.citation-field[data-key="publisher"] input').fill('Viking');
    await expect(insert).toHaveText('Insert [2]');
    await insert.click();
    await expect.poll(() => markdownOf(page)).toContain('A book.[^2]');
    markdown = await markdownOf(page);
    expect(markdown).toContain('[^2]: Chaikin, Andrew (1994). *A Man on the Moon*. Viking.');
    await context.close();
  });

  test('a DOI pasted as a link switches to Journal, with Undo (#158)', async ({browser}, workerInfo) => {
    const context = await load_logged_in_context(browser, workerInfo, 'user2');
    const page = await context.newPage();
    await page.route('**/-/citation/lookup', (route) => route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({type: 'journal', doi: '10.1126/science.167.3918.449', title: 'Preliminary examination of lunar samples from Apollo 11', journal: 'Science', published: '1970', volume: '167', issue: '3918', pages: '449–458'}),
    }));
    await openArticleEditor(page);
    await setMarkdown(page, 'Samples.\n');
    await caretAtEnd(page);
    await page.locator('.forkana-cite').click();
    const dialog = page.locator('.citation-dialog');
    await dialog.locator('.citation-field[data-key="url"] input').fill('10.1126/science.167.3918.449');
    await dialog.locator('.citation-field[data-key="url"] input').press('Tab');
    await expect(dialog.locator('.citation-type-tab[aria-checked="true"]')).toHaveText('Journal');
    await expect(dialog.locator('.citation-dialog-notice')).toContainText('You pasted a DOI, so we switched to Journal and filled in the details.');
    await expect(dialog.locator('.citation-field[data-key="journal"] input')).toHaveValue('Science');
    await expect(dialog.locator('.citation-field[data-key="volumeIssue"] input')).toHaveValue('167 / 3918');
    await dialog.locator('.citation-dialog-notice-undo').click();
    await expect(dialog.locator('.citation-type-tab[aria-checked="true"]')).toHaveText('Website');
    await expect(dialog.locator('.citation-dialog-notice')).toBeHidden();
    await context.close();
  });

  test('clicking [^n] opens Edit citation [n]: Save keeps the source, Remove drops it (#158)', async ({browser}, workerInfo) => {
    const context = await load_logged_in_context(browser, workerInfo, 'user2');
    const page = await context.newPage();
    await openArticleEditor(page);
    await setMarkdown(page, 'Luna 2 came first.[^1]\n\n[^1]: ["Luna 2"](https://nssdc.gsfc.nasa.gov/luna2). *NASA–NSSDC*. Retrieved 6 February 2008.\n');
    // the Source editor shows "[^1]" as written
    await page.locator('.toastui-editor-mode-switch .tab-item', {hasText: 'Source editor'}).click();
    await clickInsideMarker(page, '[^1]');
    const dialog = page.locator('.citation-dialog');
    await expect(dialog.locator('#citation-dialog-title')).toHaveText('Edit citation [1]');
    await expect(dialog.locator('.citation-type-tab[aria-checked="true"]')).toHaveText('Website');
    await expect(dialog.locator('.citation-field[data-key="url"] input')).toHaveValue('https://nssdc.gsfc.nasa.gov/luna2');
    await expect(dialog.locator('.citation-field[data-key="site"] input')).toHaveValue('NASA–NSSDC');
    await expect(dialog.locator('[data-action]')).toHaveText(['Remove', 'Cancel', 'Save']);
    await dialog.locator('.citation-field[data-key="title"] input').fill('Luna 2 (E-1A No. 1)');
    await dialog.locator('[data-action="insert"]').click();
    await expect.poll(() => markdownOf(page)).toContain('[^1]: ["Luna 2 (E-1A No. 1)"](https://nssdc.gsfc.nasa.gov/luna2). *NASA–NSSDC*. Retrieved 6 February 2008.');

    // A second click on the same spot within 500 ms is a double click to ProseMirror, which selects
    // the word instead of placing the caret: click elsewhere in between.
    await page.locator('.toastui-editor-md-container .ProseMirror').getByText('Luna 2 came first.').click({position: {x: 2, y: 8}});
    await clickInsideMarker(page, '[^1]');
    await dialog.locator('[data-action="remove"]').click();
    await expect.poll(() => markdownOf(page)).toBe('Luna 2 came first.\n');
    await context.close();
  });

  test('the caret in an internal link shows its card; a missing subject offers to create it (#158)', async ({browser}, workerInfo) => {
    const context = await load_logged_in_context(browser, workerInfo, 'user2');
    const page = await context.newPage();
    await openArticleEditor(page);
    await setMarkdown(page, 'See [example-subject](subject/example-subject/user2) and [Chang\'e 4](subject/Chang\'e 4).\n');
    const editor = page.locator('.toastui-editor-ww-container .ProseMirror');
    await editor.locator('a', {hasText: 'example-subject'}).click();
    const card = page.locator('[data-role="link-card"]');
    await expect(card).toBeVisible({timeout: 10000});
    await expect(card.locator('.citation-link-card-url')).toContainText('/subject/example-subject/user2');
    await expect(card.locator('button')).toHaveText(['Change', 'Remove link', 'Copy']);

    await editor.locator('a', {hasText: 'Chang\'e 4'}).click();
    const missing = page.locator('[data-role="missing-subject-card"]');
    await expect(missing).toBeVisible({timeout: 10000});
    await expect(missing.locator('.citation-link-card-title')).toHaveText('Chang\'e 4 isn\'t a subject yet');
    await expect(missing.locator('.citation-link-card-text')).toHaveText('The link will start working as soon as someone creates it.');
    await expect(missing.locator('button')).toHaveText(['Change', 'Create subject']);

    // Remove link leaves the words
    await editor.locator('a', {hasText: 'example-subject'}).click();
    await card.locator('[data-action="remove"]').click();
    await expect.poll(() => markdownOf(page)).toContain('See example-subject and');
    await context.close();
  });

  test('citing in the Visual editor saves only the reference and its definition (#158)', async ({browser}, workerInfo) => {
    const imported = IMPORTED;
    const subject = `e2e-lossless-cite-${workerInfo.workerIndex}-${Date.now()}`;
    const context = await load_logged_in_context(browser, workerInfo, 'user2');
    const page = await context.newPage();
    let repoName = subject;
    try {
      repoName = await commitImportedArticle(page, subject, imported);
      const readme = async () => (await page.request.get(`/api/v1/repos/user2/${repoName}/raw/README.md`)).text();
      expect(await readme()).toBe(imported);

      // the Edit tab opens in the Visual editor: cite after "natural sciences."
      await page.goto(`/subject/${normalizeSubjectTitle(subject)}/user2?mode=edit`);
      await expect(page.locator('.toastui-editor-ww-container .ProseMirror')).toBeVisible({timeout: 20000});
      await caretAfter(page, 'natural sciences.');
      await page.locator('.forkana-cite').click();
      const dialog = page.locator('.citation-dialog');
      await dialog.locator('.citation-type-tab', {hasText: 'Other'}).click();
      await dialog.locator('.citation-field[data-key="citation"] input').fill('Wilson, E. O. Consilience, 1998');
      await dialog.locator('[data-action="insert"]').click();

      await fill_article_requirements(page);
      await page.locator('#submit-changes-button').click();
      // byte for byte: the reference after the claim, the definition at the end, nothing else
      await expect.poll(readme, {timeout: 30000})
        .toBe(`${imported.replace('natural sciences.', 'natural sciences.[^1]')}\n[^1]: Wilson, E. O. Consilience, 1998.\n`);
    } finally {
      try {
        await delete_repo(page, workerInfo, 'user2', repoName);
      } catch {
        // best effort
      }
      await context.close();
    }
  });

  test('a word typed in the Visual editor changes only its line (#562)', async ({browser}, workerInfo) => {
    const subject = `e2e-lossless-word-${workerInfo.workerIndex}-${Date.now()}`;
    const context = await load_logged_in_context(browser, workerInfo, 'user2');
    const page = await context.newPage();
    let repoName = subject;
    try {
      repoName = await commitImportedArticle(page, subject, IMPORTED);
      const readme = async () => (await page.request.get(`/api/v1/repos/user2/${repoName}/raw/README.md`)).text();
      expect(await readme()).toBe(IMPORTED);

      await page.goto(`/subject/${normalizeSubjectTitle(subject)}/user2?mode=edit`);
      await expect(page.locator('.toastui-editor-ww-container .ProseMirror')).toBeVisible({timeout: 20000});
      await caretAfter(page, 'Physical science');
      await page.keyboard.type(' at large');
      const expected = IMPORTED.replace('  * Physical science \\(', '  * Physical science at large \\(');
      expect(expected).not.toBe(IMPORTED);
      // what the Visual editor saves, as it is
      await expect.poll(() => markdownOf(page)).toBe(expected);
      // through the Source editor and back: still only that line
      await page.locator('.toastui-editor-mode-switch .tab-item', {hasText: 'Source editor'}).click();
      await page.locator('.toastui-editor-mode-switch .tab-item', {hasText: 'Visual editor'}).click();

      await fill_article_requirements(page);
      await page.locator('#submit-changes-button').click();
      await expect.poll(readme, {timeout: 30000}).toBe(expected);
    } finally {
      try {
        await delete_repo(page, workerInfo, 'user2', repoName);
      } catch {
        // best effort
      }
      await context.close();
    }
  });

  test('articles render internal links and references', async ({browser}, workerInfo) => {
    const subject = `e2e-citations-${workerInfo.workerIndex}-${Date.now()}`;
    const context = await load_logged_in_context(browser, workerInfo, 'user2');
    const page = await context.newPage();
    let repoName = subject;
    try {
      repoName = await create_first_article(page, 'user2', subject);
      await disableGeneratedHooks('user2', repoName);
      await setMarkdown(page, [
        'See [example-subject](subject/example-subject), [a missing one](subject/Nobody wrote this) and [NASA](https://www.nasa.gov/).',
        '',
        'Luna 2 came first.[^luna] Apollo 11 landed in 1969.[^apollo] Luna again.[^luna]',
        '',
        '[^luna]: ["Luna 2"](https://nssdc.gsfc.nasa.gov/luna2). *NASA–NSSDC*.',
        '[^apollo]: Dhillon, Amrit (23 August 2023). ["India lands"](https://www.theguardian.com/x). *The Guardian*.',
        '',
      ].join('\n'));
      await expect(page.locator('#commit-button')).toBeEnabled({timeout: 10000});
      await fill_article_requirements(page);
      await page.locator('#commit-button').click();
      await page.waitForURL(`**/subject/${normalizeSubjectTitle(subject)}/user2**`, {timeout: 30000});

      const markup = page.locator('.file-view.markup');
      await expect(markup.locator('a.internal-link', {hasText: 'example-subject'})).toHaveAttribute('href', '/subject/example-subject');
      await expect(markup.locator('a.internal-link-missing', {hasText: 'a missing one'})).toHaveAttribute('href', '/repo/create?subject=Nobody+wrote+this');
      await expect(markup.locator('a.external-link', {hasText: 'NASA'}).first()).toBeVisible();

      const markers = markup.locator('sup.footnote-ref');
      await expect(markers).toHaveText(['[1]', '[2]', '[1]']);
      await expect(markup.locator('.footnotes-heading')).toHaveText('References');
      await expect(markup.locator('.footnotes-count')).toHaveText('2 sources from 2 publishers');
      await expect(markup.locator('.footnotes li').first().locator('.footnote-backrefs')).toHaveText('^ a b');
      await expect(markup.locator('.citation-summary')).toContainText('Website 1');
      await expect(markup.locator('.citation-summary')).toContainText('News 1');

      // the hover card
      await markers.nth(1).locator('a').hover();
      const card = page.locator('.citation-hover-card');
      await expect(card).toBeVisible();
      await expect(card).toContainText('News · Reference 2');
      await expect(card).toContainText('Used 1 time');

      // jump to the reference
      await markers.nth(0).locator('a').click();
      await expect(page).toHaveURL(/#fn:user-content-luna$/);

      // the filter chips
      await markup.locator('.citation-filter', {hasText: 'News'}).click();
      await expect(markup.locator('.footnotes li:visible')).toHaveCount(1);
      // it keeps its number (review #16)
      await expect(markup.locator('.footnotes li:visible')).toHaveAttribute('data-number', '2');
    } finally {
      try {
        await delete_repo(page, workerInfo, 'user2', repoName);
      } catch {
        // best effort: the assertion above is what matters
      }
      await context.close();
    }
  });
});
