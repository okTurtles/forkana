// A Visual edit changes only what the writer edited (issue #562), against the REAL Toast UI
// Editor installed like the article editor (toast-editor.ts). Visual edits are ProseMirror
// transactions dispatched at the WYSIWYG view, which is what a keystroke ends up doing.

// @ts-expect-error - @toast-ui/editor has type definition issues with package.json exports
import Editor from '@toast-ui/editor';
import {readFileSync} from 'node:fs';
import {dirname, join} from 'node:path';
import {fileURLToPath} from 'node:url';
import {installLosslessMarkdownTracker} from './losslessMarkdown.ts';
import {installBase64WidgetPatch} from './base64ImageWidget.ts';
import {articleEditorMarkdownOptions} from './toastEditorOptions.ts';
import {lcsMatches} from './markdownThreeWayMerge.ts';
import {mapSourceBlocks, spliceLine, spliceVisualEdit, type SpliceStats} from './visualBlockSplice.ts';
import {installInternalLinkView} from '../citations/internal-link-view.ts';

// The Wikipedia import of "Outline of natural science" (README.md at 74e5bfa6f2ac), trimmed
// to its first sections and its end: front matter, `\(list\)` escapes, two-space list
// indents, list items whose content is indented code (`  *     * [Astronomy]`), runs of
// blank lines, a table, numbered references and abbreviation lines.
const OUTLINE = readFileSync(join(dirname(fileURLToPath(import.meta.url)), 'testdata/outline-of-natural-science.md'), 'utf8');

// The fixture of #561 (citations.editor.test.ts): what Toast UI's serializer rewrites.
const IMPORTED = [
  'The following [outline](./Outline_\\(list\\) "Outline \\(list\\)") is provided as an overview:',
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
  '#### Physics',
  '',
  'Last paragraph.',
  '',
].join('\n');

const flush = () => new Promise((resolve) => setTimeout(resolve, 0));

function createEditor(initialValue: string) {
  const el = document.createElement('div');
  document.body.append(el);
  const textarea = document.createElement('textarea');
  textarea.value = initialValue;
  document.body.append(textarea);
  const editor = new Editor({el, initialEditType: 'wysiwyg', usageStatistics: false, ...articleEditorMarkdownOptions});
  installBase64WidgetPatch(editor);
  installInternalLinkView(editor);
  installLosslessMarkdownTracker(editor, textarea);
  return {editor, textarea};
}

const view = (editor: any) => editor.wwEditor.view;

// The position in the Visual document just after `needle` (+ offset), in the first text
// node that is needle, else in the first that contains it.
function posOf(editor: any, needle: string, offset = needle.length): number {
  let pos = -1;
  for (const exact of [true, false]) {
    view(editor).state.doc.descendants((node: any, at: number) => {
      if (pos >= 0) return false;
      if (node.isText && (exact ? node.text === needle : node.text.includes(needle))) pos = at + node.text.indexOf(needle) + offset;
      return pos < 0;
    });
    if (pos >= 0) break;
  }
  if (pos < 0) throw new Error(`not in the Visual document: ${needle}`);
  return pos;
}

function typeAfter(editor: any, needle: string, text: string, offset?: number) {
  const pos = posOf(editor, needle, offset);
  view(editor).dispatch(view(editor).state.tr.insertText(text, pos, pos));
}

// The top-level node holding needle, and its range.
function topLevelOf(editor: any, needle: string): {from: number, to: number, node: any} {
  const {doc} = view(editor).state;
  let found: {from: number, to: number, node: any} = null;
  let offset = 0;
  for (let i = 0; i < doc.childCount; i++) {
    const node = doc.child(i);
    if (node.textContent.includes(needle)) {
      found = {from: offset, to: offset + node.nodeSize, node};
      break;
    }
    offset += node.nodeSize;
  }
  if (!found) throw new Error(`no block with: ${needle}`);
  return found;
}

// The lines removed from a and added in b, by a line LCS.
function lineDiff(a: string, b: string): {removed: string[], added: string[]} {
  const x = a.split('\n');
  const y = b.split('\n');
  const matches = lcsMatches(x, y);
  const keptX = new Set(matches.map(([i]) => i));
  const keptY = new Set(matches.map(([, j]) => j));
  return {removed: x.filter((_, i) => !keptX.has(i)), added: y.filter((_, j) => !keptY.has(j))};
}

describe('one typed word changes exactly one line', () => {
  test('in a paragraph of the imported article', async () => {
    const {editor, textarea} = createEditor(OUTLINE);
    await flush();
    typeAfter(editor, 'Natural science can be described', ' (briefly)');
    const md = editor.getMarkdown();
    expect(lineDiff(OUTLINE, md)).toEqual({
      removed: ['Natural science can be described as all of the following:'],
      added: ['Natural science can be described (briefly) as all of the following:'],
    });
    expect(textarea.value).toBe(md);
  });

  test('in a two-space-indented list item: the item keeps its indent and escapes', async () => {
    const {editor} = createEditor(OUTLINE);
    await flush();
    typeAfter(editor, 'Validity', 'X', 4);
    expect(lineDiff(OUTLINE, editor.getMarkdown())).toEqual({
      removed: ['  * [Validity](./Validity_\\(statistics\\) "Validity \\(statistics\\)")'],
      added: ['  * [ValiXdity](./Validity_\\(statistics\\) "Validity \\(statistics\\)")'],
    });
  });

  test('in a line with escapes: they stay, and only the word is added', async () => {
    const {editor} = createEditor(IMPORTED);
    await flush();
    typeAfter(editor, 'Physical science', ' at large');
    expect(lineDiff(IMPORTED, editor.getMarkdown())).toEqual({
      removed: ['  * Physical science \\(organic chemistry, for example\\).'],
      added: ['  * Physical science at large \\(organic chemistry, for example\\).'],
    });
  });

  test('at the start and at the end of the document', async () => {
    const {editor} = createEditor(IMPORTED);
    await flush();
    typeAfter(editor, 'is provided as an overview', ' here');
    typeAfter(editor, 'Last paragraph', ' indeed');
    expect(lineDiff(IMPORTED, editor.getMarkdown())).toEqual({
      removed: [IMPORTED.split('\n')[0], 'Last paragraph.'],
      added: [IMPORTED.split('\n')[0].replace('an overview', 'an overview here'), 'Last paragraph indeed.'],
    });
  });

  test('two edits far apart change two lines', async () => {
    const {editor} = createEditor(OUTLINE);
    await flush();
    typeAfter(editor, 'Natural science can be described', ' X');
    typeAfter(editor, 'Hypothesis', ' Y');
    const {removed, added} = lineDiff(OUTLINE, editor.getMarkdown());
    expect(removed).toHaveLength(2);
    // typed at the end of the link text, so after the link
    expect(added).toEqual(['Natural science can be described X as all of the following:', '  * [Hypothesis](./Hypothesis "Hypothesis") Y']);
  });
});

describe('blocks', () => {
  test('a new paragraph only adds its own lines', async () => {
    const {editor} = createEditor(IMPORTED);
    await flush();
    const {to} = topLevelOf(editor, 'Each of these are natural sciences');
    const {schema} = view(editor).state;
    view(editor).dispatch(view(editor).state.tr.insert(to, [
      schema.nodes.paragraph.create(),
      schema.nodes.paragraph.create(null, schema.text('A new paragraph (with parentheses).')),
    ]));
    const md = editor.getMarkdown();
    expect(lineDiff(IMPORTED, md)).toEqual({removed: [], added: ['A new paragraph (with parentheses).', '']});
    expect(md).toContain('natural sciences.\n\nA new paragraph (with parentheses).\n\n  * Branch of');
  });

  test('a new heading between blocks only adds its own lines', async () => {
    const {editor} = createEditor(IMPORTED);
    await flush();
    const {to} = topLevelOf(editor, 'Each of these are natural sciences');
    const {schema} = view(editor).state;
    view(editor).dispatch(view(editor).state.tr.insert(to, schema.nodes.heading.create({level: 2, headingType: 'atx'}, schema.text('Scope'))));
    expect(lineDiff(IMPORTED, editor.getMarkdown())).toEqual({removed: [], added: ['## Scope', '']});
  });

  test('a deleted paragraph only removes its own lines', async () => {
    const {editor} = createEditor(IMPORTED);
    await flush();
    const {from, to} = topLevelOf(editor, 'Each of these are natural sciences');
    view(editor).dispatch(view(editor).state.tr.delete(from, to));
    const {removed, added} = lineDiff(IMPORTED, editor.getMarkdown());
    expect(added).toEqual([]);
    expect(removed).toEqual([IMPORTED.split('\n')[2], '']);
  });

  test('deleting the first and the last blocks', async () => {
    const {editor} = createEditor(IMPORTED);
    await flush();
    const first = topLevelOf(editor, 'The following');
    view(editor).dispatch(view(editor).state.tr.delete(first.from, first.to));
    const last = topLevelOf(editor, 'Last paragraph');
    view(editor).dispatch(view(editor).state.tr.delete(last.from, last.to));
    const md = editor.getMarkdown();
    expect(md.startsWith('**[Natural science]')).toBe(true);
    expect(md.endsWith('#### Physics\n')).toBe(true);
    expect(lineDiff(IMPORTED, md).added).toEqual([]);
  });

  test('an edit in a list item whose content is indented code changes only that list', async () => {
    const {editor} = createEditor(OUTLINE);
    await flush();
    typeAfter(editor, 'Astrobiology', 'X', 3);
    const md = editor.getMarkdown();
    const before = OUTLINE.split('\n');
    const start = before.findIndex((l) => l.startsWith('  *     * [Astronomy]'));
    const end = before.findIndex((l) => l.startsWith('      * [Stellar astronomy]'));
    // Toast UI cannot write that list item as it was (its first line is a code block in it):
    // the list takes Toast UI's serialization, and nothing else changes.
    const {removed, added} = lineDiff(OUTLINE, md);
    expect(removed).toEqual(before.slice(start, end + 1));
    expect(added.some((l) => l.includes('[AstXrobiology]'))).toBe(true);
    expect(md.startsWith(before.slice(0, start).join('\n'))).toBe(true);
    expect(md.endsWith(before.slice(end + 1).join('\n'))).toBe(true);
  });
});

test('escapes, nested markers, indents and blank-line runs survive an edit elsewhere', async () => {
  const {editor} = createEditor(IMPORTED);
  await flush();
  typeAfter(editor, 'Last paragraph', ' indeed');
  const md = editor.getMarkdown();
  expect(md).toBe(IMPORTED.replace('Last paragraph.', 'Last paragraph indeed.'));
  expect(md).toContain('[\\[1\\]](./Outline#cite_note-1)');
  expect(md).toContain('\\(organic chemistry, for example\\)');
  expect(md).toContain('\n  *     * [Astronomy]');
  expect(md).toContain('example\\).\n\n\n\n#### Astronomy');
});

test('`[[` link text typed in the Visual editor is saved as typed, the rest byte for byte', async () => {
  const {editor} = createEditor(IMPORTED);
  await flush();
  typeAfter(editor, 'Each of these are', ' [[Physics]] and');
  expect(lineDiff(IMPORTED, editor.getMarkdown())).toEqual({
    removed: [IMPORTED.split('\n')[2]],
    added: [IMPORTED.split('\n')[2].replace('Each of these are', 'Each of these are [[Physics]] and')],
  });
});

test('Visual and Markdown tabs, several times: each edit changes only its line', async () => {
  const {editor, textarea} = createEditor(OUTLINE);
  await flush();
  typeAfter(editor, 'Natural science can be described', ' X');
  editor.changeMode('markdown');
  await flush();
  const once = OUTLINE.replace('Natural science can be described', 'Natural science can be described X');
  expect(editor.getMarkdown()).toBe(once);
  editor.changeMode('wysiwyg');
  await flush();
  expect(editor.getMarkdown()).toBe(once);
  typeAfter(editor, 'Hypothesis', ' Y');
  editor.changeMode('markdown');
  await flush();
  editor.changeMode('wysiwyg');
  await flush();
  editor.changeMode('markdown');
  await flush();
  const twice = once.replace('  * [Hypothesis](./Hypothesis "Hypothesis")', '  * [Hypothesis](./Hypothesis "Hypothesis") Y');
  expect(editor.getMarkdown()).toBe(twice);
  expect(textarea.value).toBe(twice);
});

describe('mapSourceBlocks and spliceVisualEdit', () => {
  test('map every top-level Visual node to a source block', async () => {
    const {editor} = createEditor(OUTLINE);
    await flush();
    const map = mapSourceBlocks(editor, OUTLINE, view(editor).state.doc);
    expect(map).not.toBeNull();
    expect(map.blocks.reduce((n, b) => n + b.nodes.length, 0)).toBe(view(editor).state.doc.childCount);
    // the front matter is one block
    expect(OUTLINE.slice(map.blocks[0].from, map.blocks[0].to)).toBe(OUTLINE.split('\n').slice(0, 7).join('\n'));
    // an untouched document is the source itself
    expect(spliceVisualEdit(editor, map, view(editor).state.doc)).toBe(OUTLINE);
  });

  test('a source that is not the Visual document is not mapped', async () => {
    const {editor} = createEditor(IMPORTED);
    await flush();
    expect(mapSourceBlocks(editor, 'Something else entirely.\n', view(editor).state.doc)).toBeNull();
  });

  test('only the edited region is rewritten', async () => {
    const {editor} = createEditor(OUTLINE);
    await flush();
    const map = mapSourceBlocks(editor, OUTLINE, view(editor).state.doc);
    typeAfter(editor, 'Experiment', 'al');
    const stats: SpliceStats = {};
    spliceVisualEdit(editor, map, view(editor).state.doc, stats);
    expect(stats.regions).toBe(1);
    expect(stats.serializedRegions ?? 0).toBe(0);
  });
});

describe('spliceLine', () => {
  test('puts the edit into the source line, escapes kept', () => {
    expect(spliceLine('  * a \\(b\\) c', '* a (b) c', '* a (b) new c')?.line).toBe('  * a \\(b\\) new c');
    expect(spliceLine('[\\[1\\]](./a) y', '[[1]](./a) y', '[[1]](./a) y z')?.line).toBe('[\\[1\\]](./a) y z');
  });

  test('replaces a word, escapes in it included', () => {
    expect(spliceLine('a \\(b\\) c', 'a (b) c', 'a d c')?.line).toBe('a d c');
  });

  test('gives up when the place is ambiguous or the whole line changed', () => {
    expect(spliceLine('ab ab', 'ab ab', 'abX ab')).not.toBeNull();
    expect(spliceLine('ab ab', 'ab', 'abX')).toBeNull();
    expect(spliceLine('old', 'old', 'new')).toBeNull();
  });
});
