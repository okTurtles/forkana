// The link and cite tools' dialogs (issue #399) against the real Toast UI Editor, with the
// server's answers mocked.

// @ts-expect-error - @toast-ui/editor has type definition issues with package.json exports
import Editor from '@toast-ui/editor';
import {installLosslessMarkdownTracker} from '../comp/losslessMarkdown.ts';
import {installInternalLinkView} from './internal-link-view.ts';
import {currentView, findText} from './editor-ops.ts';
import {installSubjectLinkTool, openSubjectLinkTool} from './subject-link-tool.ts';
import {citationUseAt, installCitationEditing, openCiteTool} from './cite-tool.ts';
import {installLinkCards} from './link-card.ts';

let lookupResult: Promise<Response>;
// the headings of "Apollo 11/slow" arrive when the test resolves this (CI review #18)
let releaseSlowHeadings: () => void = () => {};
vi.mock('../../modules/fetch.ts', () => ({
  // the subject search's endpoints (#158): "Apollo 11" with tom66's and slow's articles, "AC"
  // with dc-fan's, and the title "AC/DC". Names are looked up exactly, as the server does.
  GET: (url: string) => {
    const params = new URL(url, 'http://x').searchParams;
    const json = (data: any) => Promise.resolve(new Response(JSON.stringify(data)));
    if (url.includes('/explore/subjects/articles')) {
      const subject = params.get('subject');
      if (subject === 'Apollo 11') return json({subject, articles: [{owner: 'tom66', updated: 1, sources: 14}, {owner: 'slow', updated: 1, sources: 0}]});
      if (subject === 'AC') return json({subject, articles: [{owner: 'dc-fan', updated: 1, sources: 1}]});
      return json({subject: '', articles: []});
    }
    if (url.includes('/explore/subjects/headings')) {
      if (params.get('owner') === 'slow') {
        return new Promise((resolve) => {
          releaseSlowHeadings = () => resolve(new Response(JSON.stringify({subject: 'Apollo 11', owner: 'slow', headings: []})));
        });
      }
      return json({subject: 'Apollo 11', owner: 'tom66', headings: [
        {level: 2, text: 'Background', anchor: 'background'},
        {level: 2, text: 'Crew', anchor: 'crew'},
      ]});
    }
    const q = params.get('q') ?? '';
    if (q.startsWith('AC/D')) return json({subjects: ['AC/DC'], details: [{name: 'AC/DC', articles: 2}]});
    if (q === 'Apollo') return json({subjects: ['Apollo 11'], details: [{name: 'Apollo 11', articles: 2}]});
    return json({subjects: []});
  },
  POST: () => lookupResult,
}));

const wait = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms));

function createEditor(initialValue: string) {
  const el = document.createElement('div');
  document.body.append(el);
  const textarea = document.createElement('textarea');
  textarea.value = initialValue;
  document.body.append(textarea);
  const editor = new Editor({el, initialEditType: 'markdown', usageStatistics: false});
  installInternalLinkView(editor);
  installLosslessMarkdownTracker(editor, textarea);
  installSubjectLinkTool(editor, el);
  installCitationEditing(editor, el);
  installLinkCards(editor, el);
  return editor;
}

afterEach(() => {
  document.body.innerHTML = '';
});

test('citing an address pasted in the link tool keeps the selected text (review 2 #3)', async () => {
  lookupResult = Promise.resolve(new Response('', {status: 404}));
  const editor = createEditor('India landed on the Moon in 2023.');
  const view = currentView(editor);
  const from = findText(view, 'India');
  const to = from + 'India landed on the Moon'.length;
  view.dispatch(view.state.tr.setSelection(view.state.selection.constructor.create(view.state.doc, from, to)));
  openSubjectLinkTool(editor);

  const field = document.querySelector<HTMLInputElement>('.citation-subject-search input[type="search"]');
  field.dispatchEvent(new Event('paste'));
  field.value = 'https://www.example.org/chandrayaan';
  field.dispatchEvent(new Event('input'));
  await wait(600);

  const cite = document.querySelector<HTMLButtonElement>('.citation-link-url [data-action="cite"]');
  expect(cite).not.toBeNull();
  cite.click();
  await wait(0);
  document.querySelector<HTMLButtonElement>('.citation-dialog [data-action="insert"]').click();
  expect(editor.getMarkdown()).toMatch(/^India landed on the Moon\[\^1\] in 2023\./);
});

test('a URL being typed after "[[" does not take the focus (review 2 #16)', async () => {
  const editor = createEditor('Text ');
  const view = currentView(editor);
  const end = view.state.doc.content.size - 1;
  view.dispatch(view.state.tr.insertText('[[https://e', end));
  view.dom.dispatchEvent(new Event('input', {bubbles: true}));
  await wait(0);
  expect(document.querySelector('.citation-subject-search')).not.toBeNull(); // the "[[" list
  await wait(600);
  expect(document.querySelector('.citation-link-url')).toBeNull();
  // Enter offers to cite it
  view.dom.dispatchEvent(new KeyboardEvent('keydown', {key: 'Enter', bubbles: true}));
  await wait(0);
  expect(document.querySelector('.citation-link-url')).not.toBeNull();
});

test('a lookup keeps the field being typed in and the type the writer chose (review 2 #6, #15)', async () => {
  let answer: (r: Response) => void;
  lookupResult = new Promise((resolve) => {
    answer = resolve;
  });
  const editor = createEditor('Text.');
  await wait(0); // the editor's autofocus
  const view = currentView(editor);
  const at = view.state.doc.content.size - 1;
  openCiteTool(editor, {from: at, to: at, query: 'https://www.example.org/a'});

  const title = document.querySelector<HTMLInputElement>('.citation-field[data-key="title"] input');
  title.focus();
  title.value = 'My tit';
  title.dispatchEvent(new Event('input'));
  title.setSelectionRange(6, 6);
  answer(new Response(JSON.stringify({type: 'website', site: 'Example', published: '2024-01-02'})));
  await wait(0);
  await wait(0);
  const again = document.querySelector<HTMLInputElement>('.citation-field[data-key="title"] input');
  expect(again.value).toBe('My tit');
  expect(document.activeElement).toBe(again);
  expect(again.selectionStart).toBe(6);

  // the writer picks Book while a lookup answering "news" is pending
  lookupResult = new Promise((resolve) => {
    answer = resolve;
  });
  const url = document.querySelector<HTMLInputElement>('.citation-field[data-key="url"] input');
  url.value = 'https://www.example.org/b';
  url.dispatchEvent(new Event('change'));
  const book = Array.from(document.querySelectorAll<HTMLButtonElement>('.citation-type-tab')).find((b) => b.textContent.includes('type_book'));
  book.click();
  expect(document.activeElement?.textContent).toContain('type_book');
  answer(new Response(JSON.stringify({type: 'news', title: 'News title'})));
  await wait(0);
  await wait(0);
  expect(document.querySelector('.citation-type-tab[aria-checked="true"]').textContent).toContain('type_book');
});

test('the editor loses its combobox state when the list closes from outside (review 2 #17)', async () => {
  const editor = createEditor('Text ');
  await wait(0);
  const view = currentView(editor);
  view.dispatch(view.state.tr.insertText('[[Apo', view.state.doc.content.size - 1));
  view.dom.dispatchEvent(new Event('input', {bubbles: true}));
  await wait(300);
  expect(view.dom.getAttribute('aria-expanded')).toBe('true');
  document.body.dispatchEvent(new PointerEvent('pointerdown', {bubbles: true}));
  expect(document.querySelector('.citation-subject-search')).toBeNull();
  expect(view.dom.hasAttribute('aria-expanded')).toBe(false);
  expect(view.dom.hasAttribute('aria-controls')).toBe(false);
});

// putCaret puts the caret at pos (Toast UI bundles its own TextSelection: reached through the
// current selection's constructor)
function putCaret(view: any, pos: number) {
  view.dispatch(view.state.tr.setSelection(view.state.selection.constructor.create(view.state.doc, pos)));
}

// typeAtEnd types text at the end of the document, the caret after it, as the writer would
function typeAtEnd(editor: any, text: string) {
  const view = currentView(editor);
  const end = view.state.doc.content.size - 1;
  view.dispatch(view.state.tr.insertText(text, end));
  putCaret(view, end + text.length);
  view.dom.dispatchEvent(new Event('input', {bubbles: true}));
}

// the names of the subject search's rows, as shown
function rowNames(): string[] {
  return Array.from(document.querySelectorAll('.citation-subject-search .citation-subject-row .citation-subject-name'), (r) => r.textContent);
}

test('"[[Subject/Owner#" lists the sections and links to one (#158)', async () => {
  const editor = createEditor('The crew of ');
  await wait(0);
  typeAtEnd(editor, '[[Apollo 11/tom66#cr');
  await wait(300);
  const rows = rowNames();
  expect(rows).toEqual(['Crew']);
  expect(document.querySelector('.citation-subject-heading').textContent).toBe('sections_in Apollo 11 tom66');
  currentView(editor).dom.dispatchEvent(new KeyboardEvent('keydown', {key: 'Enter', bubbles: true}));
  expect(editor.getMarkdown()).toBe('The crew of [Apollo 11 › Crew](subject/Apollo 11/tom66#crew)');
});

test('"[[Subject/" lists the whole subject and its articles (#158)', async () => {
  const editor = createEditor('See ');
  await wait(0);
  typeAtEnd(editor, '[[Apollo 11/');
  await wait(300);
  const rows = rowNames();
  expect(rows).toEqual(['Apollo 11', 'by_author tom66', 'by_author slow']);
  currentView(editor).dom.dispatchEvent(new KeyboardEvent('keydown', {key: 'ArrowDown', bubbles: true}));
  currentView(editor).dom.dispatchEvent(new KeyboardEvent('keydown', {key: 'Enter', bubbles: true}));
  expect(editor.getMarkdown()).toBe('See [Apollo 11](subject/Apollo 11/tom66)');
});

test('Edit citation [n]: the fields come back, Save keeps the Retrieved date, Remove drops it (#158)', async () => {
  const source = '["Luna 2"](https://nssdc.example.org/x). *NASA–NSSDC*. Retrieved 6 February 2008.';
  const editor = createEditor(`Luna 2 came first.[^1]\n\n[^1]: ${source}\n`);
  await wait(0);
  const view = currentView(editor);
  const ref = findText(view, '[^1]');
  openCiteTool(editor, {from: ref, to: ref + 4, edit: {label: '1', index: 0}});
  expect(document.querySelector('#citation-dialog-title').textContent).toBe('edit_citation 1');
  const title = document.querySelector<HTMLInputElement>('.citation-field[data-key="title"] input');
  expect(title.value).toBe('Luna 2');
  expect(document.querySelector<HTMLInputElement>('.citation-field[data-key="site"] input').value).toBe('NASA–NSSDC');
  title.value = 'Luna 2 mission';
  title.dispatchEvent(new Event('input'));
  document.querySelector<HTMLButtonElement>('.citation-dialog [data-action="insert"]').click();
  expect(editor.getMarkdown()).toBe('Luna 2 came first.[^1]\n\n[^1]: ["Luna 2 mission"](https://nssdc.example.org/x). *NASA–NSSDC*. Retrieved 6 February 2008.\n');

  const again = findText(currentView(editor), '[^1]');
  openCiteTool(editor, {from: again, to: again + 4, edit: {label: '1', index: 0}});
  document.querySelector<HTMLButtonElement>('.citation-dialog [data-action="remove"]').click();
  expect(editor.getMarkdown()).toBe('Luna 2 came first.\n');
});

test('Insert [n] stays disabled until the link is there; a DOI pasted as a link switches to Journal, Undo goes back (#158)', async () => {
  lookupResult = Promise.resolve(new Response('', {status: 404}));
  const editor = createEditor('Text.');
  await wait(0);
  const view = currentView(editor);
  const at = view.state.doc.content.size - 1;
  openCiteTool(editor, {from: at, to: at});
  const insert = document.querySelector<HTMLButtonElement>('.citation-dialog [data-action="insert"]');
  expect(insert.disabled).toBe(true);
  const url = document.querySelector<HTMLInputElement>('.citation-field[data-key="url"] input');
  url.value = '10.1126/science.167.3918.449';
  url.dispatchEvent(new Event('input'));
  url.dispatchEvent(new Event('change'));
  expect(document.querySelector('.citation-type-tab[aria-checked="true"]').textContent).toContain('type_journal');
  expect(document.querySelector<HTMLElement>('.citation-dialog-notice').hidden).toBe(false);
  expect(document.querySelector<HTMLInputElement>('.citation-field[data-key="doi"] input').value).toBe('10.1126/science.167.3918.449');
  expect(insert.disabled).toBe(false);
  document.querySelector<HTMLButtonElement>('.citation-dialog-notice-undo').click();
  expect(document.querySelector('.citation-type-tab[aria-checked="true"]').textContent).toContain('type_website');
  expect(document.querySelector<HTMLInputElement>('.citation-field[data-key="url"] input').value).toBe('10.1126/science.167.3918.449');
});

test('a click strictly inside "[^n]" opens Edit citation; before or after it, it does not (review #9)', async () => {
  const editor = createEditor('Claim.[^1] more.\n\n[^1]: Text.\n');
  await wait(0);
  const view = currentView(editor);
  const ref = findText(view, '[^1]');
  for (const pos of [ref, ref + 4]) {
    putCaret(view, pos);
    view.dom.dispatchEvent(new MouseEvent('click', {bubbles: true}));
    await wait(10);
    expect(document.querySelector('.citation-dialog')).toBeNull();
  }
  putCaret(view, ref + 2);
  view.dom.dispatchEvent(new MouseEvent('click', {bubbles: true}));
  await wait(10);
  expect(document.querySelector('#citation-dialog-title').textContent).toBe('edit_citation 1');
});

test('a citation written by hand keeps its Markdown when edited (review #7)', async () => {
  const editor = createEditor('Claim.[^1]\n\n[^1]: See [the report](https://example.com).\n');
  await wait(0);
  const ref = findText(currentView(editor), '[^1]');
  openCiteTool(editor, {from: ref, to: ref + 4, edit: {label: '1', index: 0}});
  expect(document.querySelector('.citation-type-tab[aria-checked="true"]').textContent).toContain('type_other');
  const location = document.querySelector<HTMLInputElement>('.citation-field-location input');
  location.value = 'p. 42';
  location.dispatchEvent(new Event('input'));
  document.querySelector<HTMLButtonElement>('.citation-dialog [data-action="insert"]').click();
  expect(editor.getMarkdown()).toBe('Claim.[^1]\n\n[^1]: See [the report](https://example.com). p. 42.\n');
});

test('"[[TCP/IP": a title with "/" is searched and can be linked (review #10)', async () => {
  const editor = createEditor('Network: ');
  await wait(0);
  typeAtEnd(editor, '[[TCP/IP');
  await wait(300);
  const rows = rowNames();
  expect(rows).toEqual(['new_subject TCP/IP']);
  currentView(editor).dom.dispatchEvent(new KeyboardEvent('keydown', {key: 'Enter', bubbles: true}));
  expect(editor.getMarkdown()).toBe('Network: [TCP/IP](subject/TCP%2FIP)');
});

test('"[[AC/DC" with both "AC" (and its author dc-fan) and "AC/DC": both are offered (CI review #6)', async () => {
  const editor = createEditor('Band: ');
  await wait(0);
  typeAtEnd(editor, '[[AC/DC');
  await wait(300);
  const rows = rowNames();
  expect(rows).toEqual(['AC', 'by_author dc-fan', 'AC/DC']);
  const view = currentView(editor);
  view.dom.dispatchEvent(new KeyboardEvent('keydown', {key: 'ArrowDown', bubbles: true}));
  view.dom.dispatchEvent(new KeyboardEvent('keydown', {key: 'Enter', bubbles: true}));
  expect(editor.getMarkdown()).toBe('Band: [AC/DC](subject/AC%2FDC)');
});

test('a wrong-case subject is not remembered as missing (CI review #7)', async () => {
  const editor = createEditor('See ');
  await wait(0);
  typeAtEnd(editor, '[[apollo 11/');
  await wait(300);
  // not a subject under that case: searched as a title
  expect(document.querySelector('.citation-subject-whole')).toBeNull();
  const view = currentView(editor);
  view.dom.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true}));
  typeAtEnd(editor, '[[Apollo 11/');
  await wait(300);
  const rows = rowNames();
  expect(rows).toEqual(['Apollo 11', 'by_author tom66', 'by_author slow']);
});

test('a new search closes the articles beside the list; Enter acts on the main list (CI review #5)', async () => {
  const editor = createEditor('See ');
  await wait(0);
  typeAtEnd(editor, '[[Apollo');
  await wait(300);
  const view = currentView(editor);
  view.dom.dispatchEvent(new KeyboardEvent('keydown', {key: 'ArrowRight', bubbles: true}));
  await wait(10);
  expect(document.querySelector('.citation-subject-side')).not.toBeNull();
  // the query changes: the side list goes and the focus is back on the main list
  typeAtEnd(editor, ' 1');
  await wait(300);
  expect(document.querySelector('.citation-subject-side')).toBeNull();
  // the focus is the main list's: its row is the highlighted one
  expect(document.querySelector('.citation-subject-search .citation-subject-row.is-active .citation-subject-name').textContent).toBe('new_subject Apollo 1');
  view.dom.dispatchEvent(new KeyboardEvent('keydown', {key: 'Enter', bubbles: true}));
  expect(editor.getMarkdown()).toBe('See [Apollo 1](subject/Apollo 1)');
});

test('the sections beside the list say "Loading" while they load, then that there are none (CI review #18)', async () => {
  const editor = createEditor('See ');
  await wait(0);
  typeAtEnd(editor, '[[Apollo 11/');
  await wait(300);
  const view = currentView(editor);
  view.dom.dispatchEvent(new KeyboardEvent('keydown', {key: 'ArrowDown', bubbles: true}));
  view.dom.dispatchEvent(new KeyboardEvent('keydown', {key: 'ArrowDown', bubbles: true})); // slow
  view.dom.dispatchEvent(new KeyboardEvent('keydown', {key: 'ArrowRight', bubbles: true}));
  await wait(10);
  const side = document.querySelector('.citation-subject-side');
  expect(side.querySelector('.citation-subject-empty').textContent).toBe('loading');
  releaseSlowHeadings();
  await wait(10);
  expect(side.querySelector('.citation-subject-empty').textContent).toBe('no_sections');
});

test('moving the caret out of the "[[" query ends the list, the text untouched (review #11)', async () => {
  const editor = createEditor('Text ');
  await wait(0);
  typeAtEnd(editor, '[[Apollo');
  await wait(300);
  expect(document.querySelector('.citation-subject-search')).not.toBeNull();
  const view = currentView(editor);
  putCaret(view, findText(view, 'llo')); // ← into the query
  view.dom.dispatchEvent(new KeyboardEvent('keyup', {key: 'ArrowLeft', bubbles: true}));
  await wait(10);
  expect(document.querySelector('.citation-subject-search')).toBeNull();
  expect(editor.getMarkdown()).toBe('Text [[Apollo');
});

test('the link card acts on the link as it is now, after typing in it (review #5)', async () => {
  const editor = createEditor('See [abc](subject/Apollo 11) here.');
  await wait(0);
  const view = currentView(editor);
  view.focus();
  const at = findText(view, 'abc') + 2;
  putCaret(view, at);
  view.dom.dispatchEvent(new MouseEvent('mouseup', {bubbles: true}));
  await wait(50);
  const card = document.querySelector('[data-role="link-card"]');
  expect(card).not.toBeNull();
  // type in the label while the card is open
  view.dispatch(view.state.tr.insertText('X', at));
  card.querySelector<HTMLButtonElement>('[data-action="remove"]').click();
  expect(editor.getMarkdown()).toBe('See abXc here.');
});

test('Save without changes leaves the footnote byte for byte (CI review #1)', async () => {
  const md = 'Claim.[^1] More.[^2]\n\n[^1]: See `a  b`, the notes.\n[^2]: Smith (2001). *Title*.\n    - an archived copy\n    - a second one\n';
  const editor = createEditor(md);
  await wait(0);
  for (const label of ['1', '2']) {
    const ref = findText(currentView(editor), `[^${label}]`);
    openCiteTool(editor, {from: ref, to: ref + 4, edit: {label, index: 0}});
    document.querySelector<HTMLButtonElement>('.citation-dialog [data-action="insert"]').click();
    expect(editor.getMarkdown()).toBe(md);
  }
});

test('Remove in the Visual editor drops the clicked use, past a "[^1]" in inline code (CI review #2)', async () => {
  const editor = createEditor('`[^1]` A.[^1] B.[^1]\n\n[^1]: One.\n');
  await wait(0);
  editor.changeMode('wysiwyg');
  const view = currentView(editor);
  // the second "[^1]" text of the document: the use after "A."
  const at = findText(view, '[^1]', 1);
  const use = citationUseAt(editor, at + 2);
  expect(use).toMatchObject({label: '1', index: 0});
  openCiteTool(editor, {from: use.from, to: use.to, edit: {label: use.label, index: use.index}});
  document.querySelector<HTMLButtonElement>('.citation-dialog [data-action="remove"]').click();
  expect(editor.getMarkdown()).toMatch(/^`\[\^1\]` A\. B\.\[\^1\]/);
  // the source still has a use: its definition stays
  expect(editor.getMarkdown()).toMatch(/\n\[\^1\]: One\.\n?$/);
});

test('Change keeps a Source label\'s Markdown as it is, not escaped twice (CI review #4)', async () => {
  const editor = createEditor('See [A \\*B\\*](subject/Old) x.');
  await wait(0);
  const view = currentView(editor);
  view.focus();
  putCaret(view, findText(view, 'A \\*') + 1);
  view.dom.dispatchEvent(new MouseEvent('mouseup', {bubbles: true}));
  await wait(50);
  document.querySelector<HTMLButtonElement>('.citation-link-card [data-action="change"]').click();
  await wait(300);
  const field = document.querySelector<HTMLInputElement>('.citation-subject-search input[type="search"]');
  field.dispatchEvent(new KeyboardEvent('keydown', {key: 'Enter', bubbles: true}));
  expect(editor.getMarkdown()).toBe('See [A \\*B\\*](subject/Old) x.');
});
