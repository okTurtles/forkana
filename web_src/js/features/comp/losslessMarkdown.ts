// Lossless markdown tracking for Toast UI Editor (issue #262).
//
// Toast UI's WYSIWYG→markdown serializer normalizes and escapes the source (headers
// rewritten, `\[` `\_` `\#` escapes added), and the core overwrites the markdown document
// with that lossy serialization on every Visual→Source mode switch, even when the user
// edited nothing. Committing `getMarkdown()` therefore rewrote articles wholesale and the
// escaped output no longer rendered as markdown.
//
// This tracker keeps the authoritative source text alongside the editor and guarantees:
//   - an untouched document round-trips byte-identical, regardless of tab switching;
//   - edits made purely in Source (markdown) mode keep the rest of the text verbatim;
//   - a genuine edit in the Visual editor changes only the blocks it touched (issue #562,
//     visualBlockSplice.ts): every top-level block of the Visual document is tied to the
//     source lines it was built from, unchanged blocks and the blank lines between them keep
//     their bytes, and only the edited blocks are serialized, three-way merged onto their
//     own source lines (markdownThreeWayMerge.ts) and, in an edited line, only the edit
//     itself spliced in. When the document cannot be mapped that way (Toast UI internals
//     not as expected), the line-level merge runs on the whole document instead, and when
//     that cannot be done confidently the whole serialization is used, which is the
//     pre-merge behavior;
//   - markdown typed or pasted into the Visual editor is interpreted as markdown: the
//     serializer's backslash escapes are removed from the adopted lines (see
//     unescapeTypedMarkdown.ts), so `# Heading` or a ```mermaid fence typed in Visual mode
//     is committed as real markdown instead of escaped literal text (issues #322, #367).
//
// It installs itself by overriding `editor.getMarkdown`/`editor.setMarkdown` (the same
// pattern as installBase64WidgetPatch, which must be installed first so widget-placeholder
// stripping is applied uniformly to every comparison).

import {adoptedByMultiset, lcsMatches, mergeVisualEdit, normalizeLine, type MergeStats} from './markdownThreeWayMerge.ts';
import {mapSourceBlocks, spliceVisualEdit, type BlockSpliceEditor, type SourceBlocks} from './visualBlockSplice.ts';
import {unescapeTypedMarkdown} from './unescapeTypedMarkdown.ts';

// Minimal structural surface of Toast UI Editor used by the tracker, so the fast unit tests
// in losslessMarkdown.test.ts can drive it with a fake editor. The real editor is exercised
// separately in losslessMarkdown.editor.test.ts, which pins the Toast UI behaviors the fake
// imitates (event order, lossy serialization) so the two cannot drift apart.
export type LosslessEditor = {
  isMarkdownMode(): boolean;
  getMarkdown(): string;
  setMarkdown(markdown: string, cursorToEnd?: boolean): void;
  on(event: string, handler: (...args: unknown[]) => void): void;
  // Optional: used only to put the caret back after the Source-mode writeback below. Toast UI
  // reports markdown-mode positions as 1-based [line, ch] pairs. The unit-test fakes omit
  // these, and the caret restore is skipped when they are absent.
  getSelection?(): unknown;
  setSelection?(start: unknown, end: unknown): void;
  // Optional: Toast UI's convertor keeps the stored mode-switch caret position that
  // clampStaleMappedPos below keeps valid. The unit-test fakes omit it, and the clamp is
  // skipped when it is absent.
  convertor?: {getMappedPos?(): unknown, setMappedPos?(pos: unknown): void} & BlockSpliceEditor['convertor'];
  // Optional: the Visual editor's ProseMirror view and Toast UI's markdown parser, used to
  // splice Visual edits into the source block by block (visualBlockSplice.ts). The unit-test
  // fakes omit them, and the line-level merge is used instead.
  wwEditor?: {view?: {state: {doc: unknown}}};
  toastMark?: BlockSpliceEditor['toastMark'];
  // Optional: puts the caret at the start of the document, focusing the editor only when
  // asked. The unit-test fakes omit it.
  moveCursorToStart?(focus?: boolean): void;
};

// A 1-based [line, ch] position in the markdown (Source) editor.
type MarkdownPos = [number, number];

// Clamps a 1-based markdown [line, ch] position into the given lines so it is always
// structurally valid (an out-of-range position makes Toast UI throw).
function clampMarkdownPos([line, ch]: MarkdownPos, lines: string[]): MarkdownPos {
  const clampedLine = Math.min(Math.max(line, 1), lines.length);
  return [clampedLine, Math.min(Math.max(ch, 1), lines[clampedLine - 1].length + 1)];
}

// Reads the markdown-mode caret/selection, or null if it is unavailable or not in the
// markdown-mode shape (in WYSIWYG mode Toast UI returns two flat numbers instead).
function readMarkdownSelection(editor: LosslessEditor): [MarkdownPos, MarkdownPos] | null {
  if (!editor.getSelection || !editor.setSelection) return null;
  let selection: unknown;
  try {
    selection = editor.getSelection();
  } catch {
    return null; // no selection to preserve
  }
  if (!Array.isArray(selection) || selection.length !== 2) return null;
  const positions: MarkdownPos[] = [];
  for (const end of selection) {
    if (!Array.isArray(end) || typeof end[0] !== 'number' || typeof end[1] !== 'number') return null;
    positions.push([end[0], end[1]]);
  }
  return [positions[0], positions[1]];
}

// lineMapper maps a 1-based line of `from` to the corresponding line of `to`, by a line
// alignment that ignores the serializer's escapes and spacing; a line without a counterpart
// keeps its distance to the nearest aligned line before it. Identity when the alignment is
// too large (above the LCS budget, ~2000 x 2000 lines): the caret then keeps its serialized
// line number, clamped. Exact mapping through the block map is left out: by the time the
// caret is restored the Visual document is gone, and this only places a caret.
function lineMapper(from: string, to: string): (line: number) => number {
  if (from === to) return (line) => line;
  const matches = lcsMatches(from.split('\n').map(normalizeLine), to.split('\n').map(normalizeLine));
  if (!matches) return (line) => line;
  return (line) => {
    let mapped = line;
    for (const [a, b] of matches) {
      if (a > line - 1) break;
      mapped = b + 1 + (line - 1 - a);
    }
    return mapped;
  };
}

// Puts the caret back after the document was replaced, clamped into the new text so the
// position is always structurally valid (an out-of-range position makes Toast UI throw).
// mapLine carries the caret's line over from the replaced text.
function restoreMarkdownSelection(editor: LosslessEditor, selection: [MarkdownPos, MarkdownPos] | null, text: string, mapLine: (line: number) => number = (line) => line): void {
  if (!selection || !editor.setSelection) return;
  const lines = text.split('\n');
  const mapped = selection.map(([line, ch]): MarkdownPos => [mapLine(line), ch]);
  try {
    editor.setSelection(clampMarkdownPos(mapped[0], lines), clampMarkdownPos(mapped[1], lines));
  } catch {
    // Leave the caret where setMarkdown(cursorToEnd) put it rather than break the mode switch.
  }
}

// Toast UI's core keeps a "mapped position" from the last markdown<->WYSIWYG conversion
// (convertor.mappedPosWhenConverting) and, on the next mode switch, applies it verbatim
// whenever it cannot re-derive a fresh one — which happens whenever the conversion finds no
// top-level match for its focusedNode: it is null before the first edit, or it is a node
// that does not belong to the document being converted (e.g. the stale WYSIWYG node left
// over from the other editor, or a text node when the caret sits inside a paragraph). That
// stored position was measured against the *serialized* document. After the writeback below
// replaces the markdown document with the pristine source — which can have fewer lines,
// since the serializer inserts blank-line separators between blocks the source ran
// together — a stale markdown [line, ch] position can point past the last line, and the
// core's mdEditor.setSelection then does doc.child(line - 1) and throws "Index N out of
// range for <paragraph(...)" on the next switch to Visual mode (issue #320). Clamping the
// stored position into the new text keeps it structurally valid; it is only ever a caret
// fallback, so precision does not matter.
function clampStaleMappedPos(editor: LosslessEditor, text: string): void {
  const convertor = editor.convertor;
  if (typeof convertor?.getMappedPos !== 'function' || typeof convertor?.setMappedPos !== 'function') return;
  const pos = convertor.getMappedPos();
  if (!Array.isArray(pos) || pos.length !== 2 || typeof pos[0] !== 'number' || typeof pos[1] !== 'number') return;
  const [line, ch] = clampMarkdownPos([pos[0], pos[1]], text.split('\n'));
  if (line !== pos[0] || ch !== pos[1]) convertor.setMappedPos([line, ch]);
}

// Resolves the markdown to commit for a WYSIWYG serialization, merging the user's Visual
// edit back onto the pristine source. `null` from mergeVisualEdit means "not confident",
// and the serialization is used wholesale (the behavior before the merge existed).
//
// Either way, the lines the user's Visual edit actually produced are then unescaped
// (issues #322/#367): the serializer backslash-escapes markdown punctuation in typed text,
// which would commit `\# Heading` or `\```mermaid` as literal text. Only adopted lines are
// touched — pristine lines substituted by the merge keep their exact bytes, including any
// deliberate `\*` escapes the author wrote in Source mode.
function resolveSerialization(pristine: string, baseline: string, serialized: string): string {
  // No effective Visual edit: nothing came from the user, so nothing may be unescaped.
  // resolveVisual already pre-checks this, but a future caller that does not must get the
  // pristine bytes back, never a full-document unescape.
  if (serialized === baseline) return pristine;
  const stats: MergeStats = {};
  const merged = mergeVisualEdit(pristine, baseline, serialized, stats);
  if (merged !== null) return unescapeTypedMarkdown(merged, stats.adoptedLines);
  // Wholesale fallback: the merge refused, so the serialization is committed as-is — but
  // only the lines the user actually changed or added may be unescaped (adoptedByMultiset).
  return unescapeTypedMarkdown(serialized, adoptedByMultiset(baseline, serialized));
}

// The tracker's block splice, for tools that need a Visual document's markdown without
// making it the editor's (#158/#562: the citation tools read where a position is in the
// source). Set by installLosslessMarkdownTracker.
const visualEditOfs = new WeakMap<object, (doc: unknown) => VisualEdit | null>();

export type VisualEdit = {
  current: string, // the article's markdown for the editor's Visual document
  edited: string, // the markdown for doc, a variant of that document
};

// visualEditOf returns the article's markdown for the editor's Visual document and for doc,
// a variant of it the caller made (not dispatched). doc's markdown is spliced into the
// current markdown, so only what differs between the two documents differs between the two
// texts. Null when the editor is not in Visual mode or a document cannot be mapped.
export function visualEditOf(editor: object, doc: unknown): VisualEdit | null {
  return visualEditOfs.get(editor)?.(doc) ?? null;
}

export function installLosslessMarkdownTracker(editor: LosslessEditor, textarea: HTMLTextAreaElement, {focus = true}: {focus?: boolean} = {}): void {
  // Captured after installBase64WidgetPatch: strips $$widget$$ placeholders, so baseline
  // comparisons can never differ on placeholder syntax alone.
  const baseGetMarkdown = editor.getMarkdown.bind(editor);
  const baseSetMarkdown = editor.setMarkdown.bind(editor);

  // Authoritative lossless markdown. In markdown mode the editor text is raw and kept in
  // sync by the change handler; in WYSIWYG mode this holds the last lossless text.
  let sourceText = textarea.value;
  // Serialization snapshot taken on every entry into WYSIWYG mode (including initial
  // load). Equality with the current serialization ⇔ "no effective Visual edit".
  let wysiwygBaseline = '';
  // The pristine source at the moment WYSIWYG mode was entered; restored when the user
  // returns to Source mode without having made an effective Visual edit.
  let mdSnapshot = sourceText;
  // Suppresses the change handler during programmatic setMarkdown (initial load, restore).
  let suppressChange = false;
  // The source's blocks tied to the Visual document's nodes, taken with the baseline; null
  // when Visual mode is not on or the document could not be mapped (visualBlockSplice.ts).
  let blockMap: SourceBlocks | null = null;
  // The block splice falling back is reported once per Visual session (#562): it means the
  // whole-document merge is used, which is what a Toast UI upgrade could silently cause.
  let warnedFallback = false;
  const warnFallback = (what: string, err?: unknown) => {
    if (warnedFallback) return;
    warnedFallback = true;
    console.warn(`losslessMarkdown: ${what}; the Visual edit is merged line by line over the whole document`, err ?? '');
  };

  const visualDoc = (): unknown => editor.wwEditor?.view?.state.doc;

  // Takes the "no effective Visual edit" snapshots for the Visual document just built from
  // source.
  const takeVisualBaseline = (source: string) => {
    wysiwygBaseline = baseGetMarkdown();
    blockMap = null;
    warnedFallback = false;
    const doc = visualDoc();
    if (!doc) return;
    try {
      blockMap = mapSourceBlocks(editor, source, doc);
      // an empty article, or one with \r line breaks, is not mapped by design
      if (!blockMap && source.trim() && !source.includes('\r')) warnFallback('the article could not be mapped to the Visual document');
    } catch (err) {
      blockMap = null; // Toast UI internals not as expected: the line-level merge is used
      warnFallback('mapping the article to the Visual document failed', err);
    }
  };

  // The markdown for the Visual document as it is now, from the pristine source: block by
  // block when the document is mapped, else through the line-level merge of the whole
  // serialization. `serialized` is the whole serialization when the caller already has it.
  const resolveVisual = (pristine: string, serialized?: string): string => {
    const doc = visualDoc();
    if (blockMap && blockMap.source === pristine && doc) {
      try {
        const spliced = spliceVisualEdit(editor, blockMap, doc);
        if (spliced !== null) return spliced;
        warnFallback('the Visual edit could not be spliced block by block');
      } catch (err) {
        warnFallback('splicing the Visual edit failed', err); // and fall back below
      }
      // Not retried on the next keystrokes of this Visual session: the line-level merge alone.
      blockMap = null;
    }
    const whole = serialized ?? baseGetMarkdown();
    if (whole === wysiwygBaseline) return pristine;
    return resolveSerialization(pristine, wysiwygBaseline, whole);
  };

  const getLosslessMarkdown = (): string => {
    if (editor.isMarkdownMode()) return sourceText;
    // The user may have edited in Visual mode: keep their edit, but only let it overwrite the
    // blocks (and in them the lines) it actually touched. `sourceText` is still the pristine
    // source here — the change handler below only reassigns it in markdown mode.
    return resolveVisual(sourceText);
  };

  const syncTextarea = () => {
    textarea.value = getLosslessMarkdown();
    textarea.dispatchEvent(new Event('change'));
  };

  // Programmatic content replacement: the given text becomes the new pristine source.
  const applyMarkdown = (markdown: string, cursorToEnd?: boolean) => {
    suppressChange = true;
    try {
      baseSetMarkdown(markdown, cursorToEnd);
    } finally {
      suppressChange = false;
    }
    sourceText = markdown;
    mdSnapshot = markdown;
    if (!editor.isMarkdownMode()) takeVisualBaseline(markdown);
    // The document just changed under the core's stored mode-switch position; keep that
    // position structurally valid for the new text (issue #320).
    clampStaleMappedPos(editor, markdown);
    syncTextarea();
  };

  editor.on('change', () => {
    if (suppressChange) return;
    // Markdown mode is lossless (the source is stored verbatim), so the editor content is authoritative.
    // WYSIWYG changes are only adopted lazily via getLosslessMarkdown's baseline check.
    if (editor.isMarkdownMode()) {
      sourceText = baseGetMarkdown();
      // Source-mode edits can shrink the document below the convertor's stored mode-switch
      // line exactly like the writeback does; keep that position valid here too (issue #320).
      clampStaleMappedPos(editor, sourceText);
    }
    syncTextarea();
  });

  editor.on('changeMode', (mode: unknown) => {
    if (mode !== 'markdown' && mode !== 'wysiwyg') return;
    if (mode === 'wysiwyg') {
      mdSnapshot = sourceText;
      // Deferred for the same reason as the markdown-mode branch below: the core still
      // reads its own tracked cursor/selection mapping and applies it to the WYSIWYG model
      // *after* emitting `changeMode`. Calling baseGetMarkdown() synchronously here forces
      // Toast UI's internal markdown<->WYSIWYG convertor to run a serialization pass right
      // in the middle of that, which can leave it with stale position-mapping state; the
      // core's own subsequent setSelection(pos) then throws a ProseMirror range error.
      queueMicrotask(() => {
        // The user may have switched modes again before the microtask ran.
        if (editor.isMarkdownMode()) return;
        takeVisualBaseline(sourceText);
        syncTextarea();
      });
      return;
    }
    // mode === 'markdown': the core just overwrote the markdown document with the WYSIWYG
    // serialization (lossy), even if nothing was edited, and that write already ran
    // through the change handler above, clobbering sourceText.
    const serialized = baseGetMarkdown();
    // Either nothing was edited in Visual mode (restore the pristine source verbatim) or
    // something was (merge it back onto the pristine source, keeping untouched lines). Note
    // `mdSnapshot`, not `sourceText`: the change handler above already clobbered sourceText
    // with the lossy serialization the core just wrote into the markdown document.
    const resolved = resolveVisual(mdSnapshot, serialized);
    blockMap = null;
    sourceText = resolved;
    if (resolved !== serialized) {
      // The editor's markdown document currently holds the lossy serialization, so the
      // Source editor would *display* text the user never wrote — the other half of #262.
      // Replace it with the resolved text.
      //
      // Deferred, because the core still restores focus/selection (with positions mapped
      // against the serialized doc) after emitting `changeMode`; replacing the document
      // synchronously would race that.
      // Must pass cursorToEnd=true: with false, Toast UI's markdown editor does a wholesale
      // ProseMirror document replace and lets the transaction auto-map the old (now-stale)
      // selection through it. That mapped position is not just imprecise, it can point
      // outside the new document's node structure entirely (different text, different
      // length), and Toast UI's next mode switch reuses that broken position to restore the
      // WYSIWYG selection, throwing "Index N out of range" from inside ProseMirror. Passing
      // true makes it call moveCursorToEnd instead, which is always structurally valid.
      //
      // On its own that would drop the user at the bottom of the article after every Visual
      // edit, so the caret is captured and re-applied explicitly. By the time this microtask
      // runs the core has already restored the caret itself (it does so synchronously, while
      // emitting `changeMode`), mapped against the serialized document. Its line is carried
      // over to the resolved text by a line alignment (the resolved text keeps the source's
      // blank-line runs and constructs the serializer rewrites, so line numbers can differ);
      // the column can shift, because the resolved line may be spelled differently. Both are
      // clamped into the new text, which is what makes the restored position structurally
      // valid where the auto-mapped one was not.
      queueMicrotask(() => {
        // The user may have switched modes again before the microtask ran.
        if (!editor.isMarkdownMode()) return;
        const selection = readMarkdownSelection(editor);
        const mapLine = lineMapper(serialized, sourceText);
        applyMarkdown(sourceText, true);
        restoreMarkdownSelection(editor, selection, sourceText, mapLine);
      });
    }
    syncTextarea();
  });

  // Initial content load, guarded so the setMarkdown-triggered change event cannot
  // overwrite the textarea (and thus later submits) with WYSIWYG-normalized output.
  if (textarea.value && !focus) {
    // Not with the caret at the end (setMarkdown's default): Toast UI then focuses the
    // editor and scrolls the page to its caret, so opening the Article view's Edit tab
    // jumped down the page (#469). The caret goes to the start instead, a structurally
    // valid position, without focus.
    applyMarkdown(textarea.value, false);
    editor.moveCursorToStart?.(false);
  } else if (textarea.value) {
    applyMarkdown(textarea.value);
  } else if (!editor.isMarkdownMode()) {
    takeVisualBaseline(sourceText);
  }

  // Every consumer (submit handlers reading getMarkdown(), external code replacing the
  // content via setMarkdown()) now goes through the lossless layer.
  editor.getMarkdown = getLosslessMarkdown;
  editor.setMarkdown = applyMarkdown;

  visualEditOfs.set(editor, (doc: unknown) => {
    const shown = visualDoc();
    if (editor.isMarkdownMode() || !shown || !blockMap || blockMap.source !== sourceText) return null;
    try {
      const current = spliceVisualEdit(editor, blockMap, shown);
      if (current === null) return null;
      // doc against the current markdown, not the source: the writer's own edits in the same
      // line must not be spliced again together with the caller's change
      const now = mapSourceBlocks(editor, current, shown);
      const edited = now ? spliceVisualEdit(editor, now, doc, {}) : null;
      return edited === null ? null : {current, edited};
    } catch {
      return null;
    }
  });
}
