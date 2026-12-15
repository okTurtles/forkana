// A Visual edit changes only what the writer edited (issue #562), against the REAL Toast UI
// Editor installed like the article editor (toast-editor.ts). Visual edits are ProseMirror
// transactions dispatched at the WYSIWYG view, which is what a keystroke ends up doing.

// @ts-expect-error - @toast-ui/editor has type definition issues with package.json exports
import Editor from '@toast-ui/editor';
import {readFileSync} from 'node:fs';
import {dirname, join} from 'node:path';
import {fileURLToPath} from 'node:url';
import {installLosslessMarkdownTracker} from './losslessMarkdown.ts';
import {createBase64WidgetRule, installBase64WidgetPatch} from './base64ImageWidget.ts';
import {installRawHtmlGuard, rawInlineHtmlWidgetRule} from './rawHtmlGuard.ts';
import {articleEditorMarkdownOptions} from './toastEditorOptions.ts';
import {lcsMatches} from './markdownThreeWayMerge.ts';
import {inCodeSpan, mapSourceBlocks, spliceLine, spliceVisualEdit, type SpliceStats} from './visualBlockSplice.ts';
import {findText, insertFootnote} from '../citations/editor-ops.ts';
import {installInternalLinkView} from '../citations/internal-link-view.ts';

// The Wikipedia import of "Outline of natural science": README.md of the article
// admin/outline-of-natural-science-1 on Forkana's development data, commit 74e5bfa6f2ac,
// trimmed to its first sections and its end (a comment after the front matter says so, as
// CC BY-SA asks changes to be indicated): front matter, `\(list\)` escapes, two-space list
// indents, list items whose content is indented code (`  *     * [Astronomy]`), runs of
// blank lines, a table, numbered references and abbreviation lines.
const OUTLINE = readFileSync(join(dirname(fileURLToPath(import.meta.url)), 'testdata/outline-of-natural-science.md'), 'utf8');

// The fixture of #561, shared with citations.editor.test.ts: what Toast UI's serializer
// rewrites.
const IMPORTED = readFileSync(join(dirname(fileURLToPath(import.meta.url)), 'testdata/outline-excerpt.md'), 'utf8');

const flush = () => new Promise((resolve) => setTimeout(resolve, 0));

// The article editor's construction order (toast-editor.ts): widget rules, raw HTML guard,
// widget placeholder patch, internal link view, then the tracker.
function createEditor(initialValue: string) {
  const el = document.createElement('div');
  document.body.append(el);
  const textarea = document.createElement('textarea');
  textarea.value = initialValue;
  document.body.append(textarea);
  const ref = {current: null as any};
  const widgetRules: unknown[] = [createBase64WidgetRule(() => ref.current), rawInlineHtmlWidgetRule];
  const editor = new Editor({el, initialEditType: 'wysiwyg', usageStatistics: false, widgetRules, ...articleEditorMarkdownOptions});
  ref.current = editor;
  installRawHtmlGuard(editor, widgetRules);
  installBase64WidgetPatch(editor);
  installInternalLinkView(editor);
  installLosslessMarkdownTracker(editor, textarea);
  return {editor, textarea};
}

// Every test must go through the block splice: the tracker warns when it falls back to the
// whole-document merge, which can give the same text on a small document. (Other warnings,
// such as ProseMirror's, are not the tracker's.)
let warn: any;
beforeEach(() => {
  warn = vi.spyOn(console, 'warn').mockImplementation(() => {});
});
afterEach(() => {
  try {
    expect(warn.mock.calls.filter(([message]: unknown[]) => String(message).startsWith('losslessMarkdown:'))).toEqual([]);
  } finally {
    warn.mockRestore();
    document.body.innerHTML = '';
  }
});

const view = (editor: any) => editor.wwEditor.view;

// The position in the Visual document after `needle`, or `offset` characters into it, in the
// first text node that is needle, else in the first that contains it.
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
  expect(matches).not.toBeNull();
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
    expect(removed).toEqual(['Natural science can be described as all of the following:', '  * [Hypothesis](./Hypothesis "Hypothesis")']);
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
    expect(lineDiff(IMPORTED, md)).toEqual({removed: [IMPORTED.split('\n')[0], '', '', 'Last paragraph.'], added: []});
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
  // the whole text: `\\[1\\]`, `\\(…\\)`, `  *     * [Astronomy]` and the blank-line runs included
  expect(md).toBe(IMPORTED.replace('Last paragraph.', 'Last paragraph indeed.'));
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
    // the front matter is one block, up to its closing ---
    const lines = OUTLINE.split('\n');
    expect(OUTLINE.slice(map.blocks[0].from, map.blocks[0].to)).toBe(lines.slice(0, lines.indexOf('---', 1) + 1).join('\n'));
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
    expect(spliceVisualEdit(editor, map, view(editor).state.doc, stats)).toBe(OUTLINE.replace('[Experiment](./Experiment "Experiment")', '[Experiment](./Experiment "Experiment")al'));
    expect(stats.regions).toBe(1);
    expect(stats.serializedRegions ?? 0).toBe(0);
  });

  test('a region whose merge does not parse back takes Toast UI\'s serialization', async () => {
    const {editor} = createEditor(OUTLINE);
    await flush();
    const map = mapSourceBlocks(editor, OUTLINE, view(editor).state.doc);
    typeAfter(editor, 'Astrobiology', 'X', 3);
    const stats: SpliceStats = {};
    const md = spliceVisualEdit(editor, map, view(editor).state.doc, stats);
    expect(stats).toEqual({regions: 1, serializedRegions: 1});
    expect(md).toContain('    ```\n    * [Astronomy]');
    expect(md).toContain('    * [AstXrobiology]');
  });

  test('a document with one more node than the source is not mapped', async () => {
    const {editor} = createEditor(IMPORTED);
    await flush();
    const {doc, schema} = view(editor).state;
    const longer = doc.copy(doc.content.addToEnd(schema.nodes.paragraph.create(null, schema.text('extra'))));
    expect(mapSourceBlocks(editor, IMPORTED, longer)).toBeNull();
  });
});

// Blocks Toast UI shows nothing for (HTML its sanitizer removes: <script>, <style>, ...). The
// article editor's guard keeps such HTML visible, so a converter that drops `<aside>` blocks
// stands in for them here.
describe('a block Toast UI shows nothing for', () => {
  const SOURCE = 'Alpha.\n\n<aside>hidden</aside>\n\nCharlie.\nDelta.\n\nBravo.\n';

  async function hiddenFixture(source = SOURCE) {
    const {editor} = createEditor('x\n');
    await flush();
    const convertor = Object.create(editor.convertor);
    convertor.toWysiwygModel = (md: any) => {
      const doc = editor.convertor.toWysiwygModel(md);
      if (md.type === 'htmlBlock') return doc.copy(doc.content.cut(0, 0));
      if (md.type !== 'document') return doc;
      // a whole document: its blocks as this converter makes them, the HTML ones dropped
      const children: any[] = [];
      for (let child = md.firstChild; child; child = child.next) {
        const part = convertor.toWysiwygModel(child);
        for (let i = 0; i < part.childCount; i++) children.push(part.child(i));
      }
      return doc.type.create(null, children);
    };
    const fake = {convertor, toastMark: editor.toastMark};
    const {schema} = view(editor).state;
    // the Visual document such a converter builds, block by block
    const nodes: any[] = [];
    for (let md = new editor.toastMark.constructor(source, editor.toastMark.parser.options).getRootNode().firstChild; md; md = md.next) {
      const part = convertor.toWysiwygModel(md);
      for (let i = 0; i < part.childCount; i++) nodes.push(part.child(i));
    }
    const docOf = (list: any[]) => schema.topNodeType.create(null, list);
    const map = mapSourceBlocks(fake, source, docOf(nodes));
    const para = (text: string) => schema.nodes.paragraph.create(null, schema.text(text));
    const at = (text: string) => {
      const i = nodes.findIndex((n) => n.textContent === text);
      if (i < 0) throw new Error(`no node: ${text}`);
      return i;
    };
    return {fake, map, nodes, docOf, para, at};
  }

  test('is glued to the block before it, never aligned on its own', async () => {
    const {map} = await hiddenFixture();
    expect(map.blocks.map((b) => b.nodes.length)).toEqual([1, 2, 2]);
    expect(SOURCE.slice(map.blocks[0].from, map.blocks[0].to)).toBe('Alpha.\n\n<aside>hidden</aside>');
  });

  test('stays when the block it is glued to is edited', async () => {
    const {fake, map, nodes, docOf, para, at} = await hiddenFixture();
    const edited = nodes.with(at('Alpha.'), para('Alpha, edited.'));
    expect(spliceVisualEdit(fake, map, docOf(edited))).toBe(SOURCE.replace('Alpha.', 'Alpha, edited.'));
  });

  test('stays in place when the blocks on both sides of it are edited', async () => {
    const {fake, map, nodes, docOf, para, at} = await hiddenFixture();
    const edited = nodes.with(at('Alpha.'), para('Alpha, edited.')).with(at('Charlie.'), para('Charlie, edited.'));
    expect(spliceVisualEdit(fake, map, docOf(edited))).toBe(SOURCE.replace('Alpha.', 'Alpha, edited.').replace('Charlie.', 'Charlie, edited.'));
  });

  test('stays when the block it is glued to is deleted', async () => {
    const {fake, map, nodes, docOf, at} = await hiddenFixture();
    const edited = nodes.filter((_, i) => i !== at('Alpha.'));
    expect(spliceVisualEdit(fake, map, docOf(edited))).toBe(SOURCE.replace('Alpha.\n\n', ''));
  });

  test('stays after the block it is glued to when that block is rewritten whole', async () => {
    const {fake, map, nodes, docOf, para, at} = await hiddenFixture();
    // nothing of the old line is left: the line is the serializer's, not a spliced source line
    const edited = nodes.with(at('Alpha.'), para('Totally new.'));
    expect(spliceVisualEdit(fake, map, docOf(edited))).toBe(SOURCE.replace('Alpha.', 'Totally new.'));
  });

  test('at the start of the document, goes with the first block', async () => {
    const source = '<aside>first</aside>\n\nAlpha.\n\nBravo.\n';
    const {fake, map, nodes, docOf, para, at} = await hiddenFixture(source);
    expect(map.blocks.map((b) => source.slice(b.from, b.to))).toEqual(['<aside>first</aside>\n\nAlpha.', 'Bravo.']);
    expect(spliceVisualEdit(fake, map, docOf(nodes.with(at('Alpha.'), para('Alpha, edited.'))))).toBe(source.replace('Alpha.', 'Alpha, edited.'));
    expect(spliceVisualEdit(fake, map, docOf(nodes.with(at('Alpha.'), para('All new.'))))).toBe(source.replace('Alpha.', 'All new.'));
    expect(spliceVisualEdit(fake, map, docOf(nodes.filter((_, i) => i !== at('Alpha.'))))).toBe('<aside>first</aside>\n\nBravo.\n');
  });

  test('several in a row, and at the end of the document', async () => {
    const source = 'Alpha.\n\n<aside>one</aside>\n\n<aside>two</aside>\n\nBravo.\n\n<aside>end</aside>\n';
    const {fake, map, nodes, docOf, para, at} = await hiddenFixture(source);
    expect(map.blocks.map((b) => b.hidden.length)).toEqual([2, 1]);
    const edited = nodes.with(at('Alpha.'), para('Alpha, edited.')).with(at('Bravo.'), para('Bravo, edited.'));
    expect(spliceVisualEdit(fake, map, docOf(edited))).toBe(source.replace('Alpha.', 'Alpha, edited.').replace('Bravo.', 'Bravo, edited.'));
    // the last visible block deleted: its hidden blocks stay
    expect(spliceVisualEdit(fake, map, docOf(nodes.filter((n) => n.textContent !== 'Bravo.')))).toBe('Alpha.\n\n<aside>one</aside>\n\n<aside>two</aside>\n\n<aside>end</aside>\n');
  });

  test('stays between both neighbours when the block it is glued to is deleted', async () => {
    const {fake, map, nodes, docOf, at} = await hiddenFixture();
    const edited = nodes.filter((_, i) => i !== at('Alpha.'));
    expect(spliceVisualEdit(fake, map, docOf(edited))).toBe(SOURCE.replace('Alpha.\n\n', ''));
    const source = 'Zero.\n\nAlpha.\n\n<aside>hidden</aside>\n\nBravo.\n';
    const second = await hiddenFixture(source);
    const without = second.nodes.filter((_, i) => i !== second.at('Alpha.') && i !== second.at('Alpha.') - 1);
    expect(spliceVisualEdit(second.fake, second.map, second.docOf(without))).toBe('Zero.\n\n<aside>hidden</aside>\n\nBravo.\n');
  });

  test('stays when the block after it is deleted', async () => {
    const {fake, map, nodes, docOf, at} = await hiddenFixture();
    // Charlie's block is its two lines
    const edited = nodes.filter((_, i) => i !== at('Charlie.') && i !== at('Delta.'));
    expect(spliceVisualEdit(fake, map, docOf(edited))).toBe(SOURCE.replace('Charlie.\nDelta.\n\n', ''));
  });
});

describe('deleting a block between two others', () => {
  test('a list right after a paragraph, leaving an empty paragraph: a blank line separates them', async () => {
    const source = 'Intro:\n* a\n* b\n\nNext para.\n'.replace('* a\n* b', '* ab\n* cd');
    const {editor} = createEditor(source);
    await flush();
    const list = topLevelOf(editor, 'ab');
    expect(list.node.type.name).toBe('bulletList');
    view(editor).dispatch(view(editor).state.tr.replaceWith(list.from, list.to, view(editor).state.schema.nodes.paragraph.create()));
    expect(editor.getMarkdown()).toBe('Intro:\n\nNext para.\n');
  });

  test('next to a heading after it: the heading keeps its own gap', async () => {
    const {editor} = createEditor('# A\n\nOne.\n\n## B\n');
    await flush();
    const one = topLevelOf(editor, 'One.');
    view(editor).dispatch(view(editor).state.tr.delete(one.from, one.to));
    expect(editor.getMarkdown()).toBe('# A\n\n## B\n');
  });

  test('a heading right after a paragraph, joining them: Toast UI\'s soft break', async () => {
    const source = 'Intro:\n# Title\n\nNext para.\n';
    const {editor} = createEditor(source);
    await flush();
    const heading = topLevelOf(editor, 'Title');
    view(editor).dispatch(view(editor).state.tr.delete(heading.from, heading.to));
    // the Visual editor now holds two paragraphs in a row, which Toast UI writes as lines of one
    expect(editor.getMarkdown()).toBe('Intro:\nNext para.\n');
  });
});

describe('structural edits', () => {
  test('Enter inside a paragraph splits its line', async () => {
    const {editor} = createEditor(IMPORTED);
    await flush();
    const pos = posOf(editor, 'Last ');
    view(editor).dispatch(view(editor).state.tr.split(pos));
    expect(lineDiff(IMPORTED, editor.getMarkdown())).toEqual({removed: ['Last paragraph.'], added: ['Last ', 'paragraph.']});
  });

  test('Enter inside a list item makes a new item, the other items untouched', async () => {
    const {editor} = createEditor(OUTLINE);
    await flush();
    const pos = posOf(editor, 'Hypo');
    view(editor).dispatch(view(editor).state.tr.split(pos, 2));
    const {removed, added} = lineDiff(OUTLINE, editor.getMarkdown());
    expect(removed).toEqual(['  * [Hypothesis](./Hypothesis "Hypothesis")']);
    expect(added).toEqual(['  * [Hypo](./Hypothesis "Hypothesis")', '  * [thesis](./Hypothesis "Hypothesis")']);
  });

  test('joining two paragraphs (Backspace at the start of the second)', async () => {
    const {editor} = createEditor(IMPORTED);
    await flush();
    const second = topLevelOf(editor, 'Each of these are natural sciences');
    const separator = view(editor).state.doc.resolve(second.from).nodeBefore;
    expect(separator.childCount).toBe(0); // the empty paragraph between them
    let tr = view(editor).state.tr.delete(second.from - separator.nodeSize, second.from);
    tr = tr.join(second.from - separator.nodeSize);
    view(editor).dispatch(tr);
    const {removed, added} = lineDiff(IMPORTED, editor.getMarkdown());
    expect(removed).toEqual([IMPORTED.split('\n')[0], '', IMPORTED.split('\n')[2]]);
    expect(added).toHaveLength(1);
    expect(added[0]).toContain('is provided as an overview:**[Natural science]');
  });

  test('an edit in the front matter changes only its line', async () => {
    const {editor} = createEditor(OUTLINE);
    await flush();
    typeAfter(editor, 'license: CC BY-SA 4.0', ' (excerpt)');
    expect(lineDiff(OUTLINE, editor.getMarkdown())).toEqual({removed: ['license: CC BY-SA 4.0'], added: ['license: CC BY-SA 4.0 (excerpt)']});
  });

  test('an edit in a table changes only the table', async () => {
    const {editor} = createEditor(OUTLINE);
    await flush();
    const table = topLevelOf(editor, 'You can help by');
    expect(table.node.type.name).toBe('table');
    const lines = OUTLINE.split('\n');
    const first = lines.findIndex((l) => l.startsWith('[![\\[icon\\]]'));
    typeAfter(editor, 'You can help by', ' (edited)');
    const md = editor.getMarkdown();
    const {removed} = lineDiff(OUTLINE, md);
    expect(removed.length).toBeGreaterThan(0);
    expect(lines.slice(first, first + 2)).toEqual(expect.arrayContaining(removed));
    expect(md).toContain('You can help by (edited)');
    // everything before and after the table is byte for byte the source
    expect(md.startsWith(`${lines.slice(0, first).join('\n')}\n`)).toBe(true);
    expect(md.endsWith(`\n${lines.slice(first + 2).join('\n')}`)).toBe(true);
  });

  test('removing what was typed gives the source back, byte for byte', async () => {
    const {editor} = createEditor(OUTLINE);
    await flush();
    const pos = posOf(editor, 'Natural science can be described');
    view(editor).dispatch(view(editor).state.tr.insertText(' X', pos, pos));
    expect(editor.getMarkdown()).not.toBe(OUTLINE);
    view(editor).dispatch(view(editor).state.tr.delete(pos, pos + 2));
    expect(editor.getMarkdown()).toBe(OUTLINE);
  });
});

describe('typed markdown in an edited source line', () => {
  test('**bold** typed in a line with escapes: the escapes stay, the bold is markdown', async () => {
    const {editor} = createEditor(IMPORTED);
    await flush();
    typeAfter(editor, 'Physical science', ' **really**');
    expect(lineDiff(IMPORTED, editor.getMarkdown()).added).toEqual(['  * Physical science **really** \\(organic chemistry, for example\\).']);
  });

  test('next to inline code: the code keeps its backslash, the typed text is unescaped', async () => {
    const source = 'Use `a\\_b` here.\n';
    const {editor} = createEditor(source);
    await flush();
    typeAfter(editor, ' here', ' x_y');
    expect(editor.getMarkdown()).toBe('Use `a\\_b` here x_y.\n');
  });
});

test('the caret stays on the edited line when switching to the Source editor', async () => {
  const {editor} = createEditor(IMPORTED);
  await flush();
  editor.focus();
  typeAfter(editor, 'Last paragraph', ' indeed');
  editor.changeMode('markdown');
  await flush();
  const lines = editor.getMarkdown().split('\n');
  const [[line]] = editor.getSelection();
  expect(lines[line - 1]).toBe('Last paragraph indeed.');
});

test('a citation in a Visual document already edited adds only its reference and definition', async () => {
  const {editor} = createEditor(IMPORTED);
  await flush();
  typeAfter(editor, 'Last paragraph', ' indeed');
  const at = findText(view(editor), 'natural sciences.') + 'natural sciences.'.length;
  insertFootnote(editor as any, at, at, '1', 'A source.');
  const expected = `${IMPORTED.replace('natural sciences.', 'natural sciences.[^1]').replace('Last paragraph.', 'Last paragraph indeed.')}\n[^1]: A source.\n`;
  expect(editor.getMarkdown()).toBe(expected);
});

test('a source with \\r\\n line breaks is not mapped, and still saves the edit', async () => {
  const {editor} = createEditor('First line.\r\n\r\nSecond line.\r\n');
  await flush();
  expect(mapSourceBlocks(editor, 'First line.\r\n\r\nSecond line.\r\n', view(editor).state.doc)).toBeNull();
  typeAfter(editor, 'Second', ' and last');
  // the line merge of the whole document (not mapped by design: no warning): \r\n kept on
  // the untouched lines; the final line break is lost, as before #562
  expect(editor.getMarkdown()).toBe('First line.\r\n\r\nSecond and last line.');
});

describe('moves, duplicates, large articles, boundaries and typed markdown', () => {
  test('a moved paragraph keeps its source bytes, escapes included', async () => {
    const source = 'Intro.\n\n1986\\. The year *it* began.\n\nMiddle.\n\nEnd.\n';
    const {editor} = createEditor(source);
    await flush();
    const {doc} = view(editor).state;
    const nodes = Array.from({length: doc.childCount}, (_, i) => doc.child(i));
    const year = nodes.findIndex((n: any) => n.textContent.startsWith('1986'));
    // drag the paragraph (with the empty paragraph before it) to the end
    const moved = [...nodes.slice(0, year - 1), ...nodes.slice(year + 1), nodes[year - 1], nodes[year]];
    const tr = view(editor).state.tr.replaceWith(0, doc.content.size, moved);
    view(editor).dispatch(tr);
    expect(editor.getMarkdown()).toBe('Intro.\n\nMiddle.\n\nEnd.\n\n1986\\. The year *it* began.\n');
  });

  test('two identical blocks: one deleted, the other edited', async () => {
    const {editor} = createEditor('Same.\n\nOther.\n\nSame.\n');
    await flush();
    const {doc} = view(editor).state;
    const nodes = Array.from({length: doc.childCount}, (_, i) => doc.child(i));
    const {schema} = view(editor).state;
    // [Same, gap, Other, gap, Same]: the first Same and its following gap go, the last is edited
    const edited = [nodes[2], nodes[3], schema.nodes.paragraph.create(null, schema.text('Same, edited.'))];
    view(editor).dispatch(view(editor).state.tr.replaceWith(0, doc.content.size, edited));
    expect(editor.getMarkdown()).toBe('Other.\n\nSame, edited.\n');
  });

  test('an article of about 100 KB: one typed word changes one line', async () => {
    const big = Array.from({length: 4}, () => OUTLINE.replace(/^---[\s\S]*?\n---\n/, '')).join('\n');
    const {editor} = createEditor(big);
    await flush();
    typeAfter(editor, 'Natural science can be described', ' X');
    expect(lineDiff(big, editor.getMarkdown())).toEqual({
      removed: ['Natural science can be described as all of the following:'],
      added: ['Natural science can be described X as all of the following:'],
    });
  });

  test('a document rebuilt with new node objects aligns by equality', async () => {
    const {editor} = createEditor(OUTLINE);
    await flush();
    const map = mapSourceBlocks(editor, OUTLINE, view(editor).state.doc);
    typeAfter(editor, 'Experiment', 'X', 3);
    const {doc} = view(editor).state;
    const copy = doc.type.schema.nodeFromJSON(doc.toJSON());
    expect(copy.child(1)).not.toBe(doc.child(1));
    expect(spliceVisualEdit(editor, map, copy)).toBe(OUTLINE.replace('[Experiment]', '[ExpXeriment]'));
  });

  test('a paragraph inserted before the first block and after the last', async () => {
    const {editor} = createEditor(IMPORTED);
    await flush();
    const {schema} = view(editor).state;
    const para = (text: string) => schema.nodes.paragraph.create(null, schema.text(text));
    view(editor).dispatch(view(editor).state.tr.insert(0, [para('New first.'), schema.nodes.paragraph.create()]));
    const end = view(editor).state.doc.content.size;
    view(editor).dispatch(view(editor).state.tr.insert(end, [schema.nodes.paragraph.create(), para('New last.')]));
    expect(editor.getMarkdown()).toBe(`New first.\n\n${IMPORTED}\nNew last.\n`);
  });

  test('a heading made a paragraph: a blank line after the heading before it, a soft break before the paragraph after it', async () => {
    const {editor} = createEditor('# A\n# Title\n\nNext.\n');
    await flush();
    const title = topLevelOf(editor, 'Title');
    view(editor).dispatch(view(editor).state.tr.setNodeMarkup(title.from, view(editor).state.schema.nodes.paragraph));
    // "# A\nTitle" would make Title part of nothing else, but Toast UI writes two paragraphs in
    // a row as lines of one paragraph, and the Visual editor now has two in a row
    expect(editor.getMarkdown()).toBe('# A\n\nTitle\nNext.\n');
  });

  test('two adjacent blocks edited one after the other: both edits are saved', async () => {
    const {editor} = createEditor(OUTLINE);
    await flush();
    typeAfter(editor, 'Overview of and topical guide', ' (A)');
    expect(editor.getMarkdown()).toContain('Overview of and topical guide (A) to natural science');
    typeAfter(editor, 'The following ', '(B) ');
    expect(lineDiff(OUTLINE, editor.getMarkdown()).added).toEqual([
      'Overview of and topical guide (A) to natural science',
      'The following (B) [outline](./Outline_\\(list\\) "Outline \\(list\\)") is provided as an overview of and topical guide to natural science:',
    ]);
  });

  test('typed markdown after an escaped backtick is unescaped', async () => {
    const {editor} = createEditor('A \\` tick here.\n');
    await flush();
    typeAfter(editor, ' tick here', ' **b**');
    expect(editor.getMarkdown()).toBe('A \\` tick here **b**.\n');
  });

  test('inline HTML and a base64 image next to an edit keep their bytes, no placeholder', async () => {
    const image = `![dot](data:image/png;base64,${'A'.repeat(60)})`;
    const source = `Inline <!-- note --> comment.\n\nSee ${image} here.\n\nOther.\n`;
    const {editor} = createEditor(source);
    await flush();
    typeAfter(editor, ' here.', ' Now', ' here'.length);
    typeAfter(editor, ' comment.', ' Yes', ' comment'.length);
    const md = editor.getMarkdown();
    expect(md).not.toContain('$$widget');
    expect(md).toBe(`Inline <!-- note --> comment Yes.\n\nSee ${image} here Now.\n\nOther.\n`);
  });
});

describe('list markers other than Toast UI\'s', () => {
  test('a `-` list keeps its bullets around an edited item', async () => {
    const source = '- one item\n- two item\n\nEnd.\n';
    const {editor} = createEditor(source);
    await flush();
    typeAfter(editor, 'two', ' X');
    expect(editor.getMarkdown()).toBe('- one item\n- two X item\n\nEnd.\n');
  });

  test('a `1)` list keeps its markers around an edited item', async () => {
    const {editor} = createEditor('1) one\n2) two\n');
    await flush();
    typeAfter(editor, 'two', ' X');
    expect(editor.getMarkdown()).toBe('1) one\n2) two X\n');
  });

  test('a new item in a `+` list gets the list\'s bullet', async () => {
    const {editor} = createEditor('+ one\n+ two\n');
    await flush();
    view(editor).dispatch(view(editor).state.tr.split(posOf(editor, 'two', 1), 2));
    expect(editor.getMarkdown()).toBe('+ one\n+ t\n+ wo\n');
  });
});

test('one empty paragraph added between blocks is the blank line already there', async () => {
  const {editor} = createEditor('# T\n\nA.\n');
  await flush();
  const first = view(editor).state.doc.child(0).nodeSize;
  view(editor).dispatch(view(editor).state.tr.insert(first, view(editor).state.schema.nodes.paragraph.create()));
  // Toast UI would write "# T\n\n\nA.", which reads back the same
  expect(editor.getMarkdown()).toBe('# T\n\nA.\n');
});

test('inCodeSpan reads backtick runs, not single backticks', () => {
  const line = 'Use ``a`b`` here, `c` and \\` d';
  expect(inCodeSpan(line, line.indexOf('a`b'))).toBe(true);
  expect(inCodeSpan(line, line.indexOf(' here'))).toBe(false);
  expect(inCodeSpan(line, line.indexOf('c`'))).toBe(true);
  expect(inCodeSpan(line, line.indexOf(' d'))).toBe(false);
  // an unmatched run is literal backticks
  expect(inCodeSpan('a ``` b', 6)).toBe(false);
});

describe('spliceLine', () => {
  test('puts the edit into the source line, escapes kept', () => {
    expect(spliceLine('  * a \\(b\\) c', '* a (b) c', '* a (b) new c')?.line).toBe('  * a \\(b\\) new c');
    expect(spliceLine('[\\[1\\]](./a) y', '[[1]](./a) y', '[[1]](./a) y z')?.line).toBe('[\\[1\\]](./a) y z');
  });

  test('replaces a word, escapes in it included', () => {
    expect(spliceLine('a \\(b\\) c', 'a (b) c', 'a d c')?.line).toBe('a d c');
  });

  test('keeps the source\'s list marker', () => {
    expect(spliceLine('-   a \\(b\\)', '* a (b)', '* a (b) c')?.line).toBe('-   a \\(b\\) c');
    expect(spliceLine('1) a', '1. a', '1. ab')?.line).toBe('1) ab');
  });

  test('does not cut an escape in two', () => {
    expect(spliceLine('a \\* b', 'a \\* b', 'a \\_ b')?.line).toBe('a \\_ b');
  });

  test('finds the place from the text before it', () => {
    expect(spliceLine('ab ab', 'ab ab', 'abX ab')?.line).toBe('abX ab');
  });

  test('gives up when the place is ambiguous or the whole line changed', () => {
    expect(spliceLine('ab ab', 'ab', 'abX')).toBeNull();
    expect(spliceLine('old', 'old', 'new')).toBeNull();
  });
});
