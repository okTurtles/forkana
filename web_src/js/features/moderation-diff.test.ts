import {hasVisibleChange, hunkInRange, padLine, renderSideBySide, renderUnified, sideBySideRows, unifiedLines} from './moderation-diff.ts';
import type {DiffHunk, DiffLine} from './moderation-diff.ts';

const same = (old: number, now: number, text: string): DiffLine => ({op: ' ', old, new: now, text});
const removed = (old: number, text: string): DiffLine => ({op: '-', old, new: 0, text});
const added = (now: number, text: string): DiffLine => ({op: '+', old: 0, new: now, text});

// the integration test's Career section: line 9 edited
const career: DiffHunk = {
  old_start: 6, old_lines: 6, new_start: 6, new_lines: 6,
  lines: [{...same(7, 7, '## Career'), heading: true, heading_text: 'Career'}, same(8, 8, ''), removed(9, 'Worked at NASA.'), added(9, 'Worked at NASA from 1950.'), same(10, 10, ''), same(11, 11, 'Retired.')],
};

// a "# comment" in a code block, "Title" underlined, and a link added to a heading
const headings: DiffHunk = {
  old_start: 1, old_lines: 4, new_start: 1, new_lines: 5,
  lines: [
    same(1, 1, '# comment'),
    {...same(2, 2, 'Title'), heading: true, heading_text: 'Title'},
    {...same(3, 3, '====='), in_heading: true},
    {...removed(4, '## Moon'), heading: true, heading_text: 'Moon'},
    {...added(4, '## [Moon](https://example.com)'), heading: true},
    {...added(5, 'New'), heading: true, heading_text: 'New'},
    {...added(6, '---'), in_heading: true},
  ],
};

test('sideBySideRows pairs a removed run with the added run, and leaves blank lines out', () => {
  expect(sideBySideRows(career.lines)).toEqual([
    {old: {number: 7, text: 'Career', heading: true}, now: {number: 7, text: 'Career', heading: true}, changed: false},
    {old: {number: 9, text: 'Worked at NASA.', heading: false}, now: {number: 9, text: 'Worked at NASA from 1950.', heading: false}, changed: true},
    {old: {number: 11, text: 'Retired.', heading: false}, now: {number: 11, text: 'Retired.', heading: false}, changed: false},
  ]);
});

test('sideBySideRows: a longer run faces nothing', () => {
  const rows = sideBySideRows([removed(3, 'a'), added(3, 'b'), added(4, 'c'), same(4, 5, 'd')]);
  expect(rows.map((r) => [r.old?.number ?? null, r.now?.number ?? null, r.changed])).toEqual([[3, 3, true], [null, 4, true], [4, 5, false]]);
  // an added run before a removed one starts a new pair
  expect(sideBySideRows([added(1, 'x'), removed(1, 'y')]).map((r) => [r.old?.text, r.now?.text])).toEqual([[undefined, 'x'], ['y', undefined]]);
});

test('unifiedLines leaves blank lines out', () => {
  expect(unifiedLines(career.lines).map((l) => l.op + l.text)).toEqual([' ## Career', '-Worked at NASA.', '+Worked at NASA from 1950.', ' Retired.']);
});

test('hunkInRange: by the lines as reported', () => {
  expect(hunkInRange(career, 7, 11)).toBe(true);
  expect(hunkInRange(career, 3, 5)).toBe(false);
  expect(hunkInRange(career, 0, 0)).toBe(false);
  // only context lines in the range: the change (line 9) is outside it
  expect(hunkInRange(career, 10, 20)).toBe(false);
  expect(hunkInRange(career, 1, 8)).toBe(false);
  // a hunk that only adds counts where it adds
  expect(hunkInRange({old_start: 8, old_lines: 0, new_start: 9, new_lines: 1, lines: [added(9, 'new')]}, 7, 11)).toBe(true);
});

test('padLine', () => {
  expect(padLine(4)).toBe('04');
  expect(padLine(123)).toBe('123');
});

test('renderSideBySide: numbers, the changed row, plain text, the band and the hunks', () => {
  const second: DiffHunk = {old_start: 20, old_lines: 1, new_start: 20, new_lines: 1, lines: [removed(20, '<b>x</b>'), added(20, 'y')]};
  const table = renderSideBySide([career, second], {band: {text: 'Reported section', before: 1}});
  const rows = table.querySelectorAll('.moderation-diff-row');
  expect(rows).toHaveLength(4);
  expect(rows[0].querySelector('.moderation-diff-number').textContent).toBe('07');
  expect(rows[0].querySelector('.moderation-diff-line').textContent).toBe('Career');
  expect(rows[0].querySelector('.heading')).not.toBeNull();
  expect(rows[1].classList.contains('changed')).toBe(true);
  expect(rows[1].querySelector('.now .moderation-diff-mark').textContent).toBe('Worked at NASA from 1950.');
  expect(rows[3].querySelector('.old .moderation-diff-line').textContent).toBe('<b>x</b>');
  expect(rows[3].querySelector('b')).toBeNull();
  expect(table.querySelector('.moderation-diff-band').textContent).toBe('Reported section');
  expect(Array.from(table.querySelectorAll('[data-hunk]'), (r) => r.getAttribute('data-hunk'))).toEqual(['0', '1']);
});

test('renderUnified: − / + marks and the line numbers of each side', () => {
  const list = renderUnified([career]);
  const rows = Array.from(list.querySelectorAll('.moderation-diff-urow'));
  expect(rows.map((r) => [r.querySelector('.moderation-diff-number').textContent, r.querySelector('.moderation-diff-sign').textContent])).toEqual([['7', ''], ['9', '−'], ['9', '+'], ['11', '']]);
  expect(rows[1].classList.contains('removed')).toBe(true);
  expect(rows[2].classList.contains('added')).toBe(true);
});

test('headings: the server marks them, in both layouts', () => {
  // the text shown, "*" before a bold one
  const shown = (cell: Element) => cell.textContent && (cell.classList.contains('heading') ? '*' : '') + cell.textContent;
  const table = renderSideBySide([headings]);
  const column = (side: string) => Array.from(table.querySelectorAll(`.${side} .moderation-diff-line`), shown);
  expect(column('old')).toEqual(['# comment', '*Title', '*Moon']);
  expect(column('now')).toEqual(['# comment', '*Title', '*## [Moon](https://example.com)', '*New']);
  expect(table.querySelector('a')).toBeNull();

  const list = renderUnified([headings]);
  expect(Array.from(list.querySelectorAll('.moderation-diff-text'), shown)).toEqual(['# comment', '*Title', '*Moon', '*## [Moon](https://example.com)', '*New']);
});

test('hasVisibleChange: a hunk that only adds or removes blank lines has nothing to show', () => {
  const hunk = (lines: DiffLine[]): DiffHunk => ({old_start: 1, old_lines: 1, new_start: 1, new_lines: 1, lines});
  expect(hasVisibleChange(hunk([same(1, 1, 'a'), {op: '+', old: 0, new: 2, text: '  '}]))).toBe(false);
  expect(hasVisibleChange(hunk([removed(2, '')]))).toBe(false);
  expect(hasVisibleChange(hunk([removed(2, 'b')]))).toBe(true);
});
