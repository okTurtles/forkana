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
//   - a genuine edit in the Visual editor adopts the serialized form only for the lines it
//     actually touched: the serialization is three-way merged back onto the pristine source
//     (see markdownThreeWayMerge.ts), so untouched paragraphs keep their original bytes and
//     their reference links keep rendering. When that merge cannot be done confidently the
//     whole serialization is used, which is the pre-merge behavior;
//   - markdown typed or pasted into the Visual editor is interpreted as markdown: the
//     serializer's backslash escapes are removed from the adopted lines (see
//     unescapeTypedMarkdown.ts), so `# Heading` or a ```mermaid fence typed in Visual mode
//     is committed as real markdown instead of escaped literal text (issues #322, #367).
//
// It installs itself by overriding `editor.getMarkdown`/`editor.setMarkdown` (the same
// pattern as installBase64WidgetPatch, which must be installed first so widget-placeholder
// stripping is applied uniformly to every comparison).

import {mergeVisualEdit, type MergeStats} from './markdownThreeWayMerge.ts';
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
  convertor?: {getMappedPos?(): unknown, setMappedPos?(pos: unknown): void};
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

// Puts the caret back after the document was replaced, clamped into the new text so the
// position is always structurally valid (an out-of-range position makes Toast UI throw).
function restoreMarkdownSelection(editor: LosslessEditor, selection: [MarkdownPos, MarkdownPos] | null, text: string): void {
  if (!selection || !editor.setSelection) return;
  const lines = text.split('\n');
  try {
    editor.setSelection(clampMarkdownPos(selection[0], lines), clampMarkdownPos(selection[1], lines));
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
  // Both callers below already pre-check this, but a future caller that does not must get
  // the pristine bytes back, never a full-document unescape.
  if (serialized === baseline) return pristine;
  const stats: MergeStats = {};
  const merged = mergeVisualEdit(pristine, baseline, serialized, stats);
  if (merged !== null) return unescapeTypedMarkdown(merged, stats.adoptedLines);
  // Wholesale fallback: the merge refused, so the serialization is committed as-is — but
  // only the lines the user actually changed or added may be unescaped. A serialization
  // line byte-identical to an entry-baseline line is untouched serializer output (the same
  // positive evidence the merge's SUBSTITUTION RULE uses), and the serializer reproduces an
  // author's deliberate Source-mode escapes byte-for-byte, so unescaping those lines would
  // turn a deliberate `\*` into real emphasis.
  const unclaimed = new Map<string, number>();
  for (const line of baseline.split('\n')) unclaimed.set(line, (unclaimed.get(line) ?? 0) + 1);
  const adopted = serialized.split('\n').map((line) => {
    const left = unclaimed.get(line) ?? 0;
    if (left > 0) unclaimed.set(line, left - 1);
    return left === 0;
  });
  return unescapeTypedMarkdown(serialized, adopted);
}

// The tracker's state, for the tools that must not commit a serialization the writer did not
// make (#158: the citation tools). Set by installLosslessMarkdownTracker.
export type VisualSnapshot = {
  pristine: string, // the source text
  baseline: string, // the serialization taken when Visual mode was entered
  serialize: () => string, // Toast UI's own serialization of the Visual document, now
};
const snapshots = new WeakMap<object, () => VisualSnapshot | null>();

// visualSnapshot returns the tracker's state while the editor is in Visual mode and the
// writer has made no Visual edit yet (its serialization is still the baseline), or null.
export function visualSnapshot(editor: object): VisualSnapshot | null {
  return snapshots.get(editor)?.() ?? null;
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

  const getLosslessMarkdown = (): string => {
    if (editor.isMarkdownMode()) return sourceText;
    const serialized = baseGetMarkdown();
    if (serialized === wysiwygBaseline) return sourceText;
    // The user edited in Visual mode: keep their edit, but only let it overwrite the lines
    // it actually touched. `sourceText` is still the pristine source here — the change
    // handler below only reassigns it in markdown mode.
    return resolveSerialization(sourceText, wysiwygBaseline, serialized);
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
    if (!editor.isMarkdownMode()) wysiwygBaseline = baseGetMarkdown();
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
        wysiwygBaseline = baseGetMarkdown();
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
    const resolved = serialized === wysiwygBaseline ?
      mdSnapshot :
      resolveSerialization(mdSnapshot, wysiwygBaseline, serialized);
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
      // emitting `changeMode`), mapped against the serialized document. The merge emits
      // exactly one line per serialized line, in order (the safety invariant in
      // markdownThreeWayMerge.ts), so the line number carries over unchanged; only the column
      // can shift, because the merged line may be the shorter unescaped spelling. Both are
      // clamped into the new text, which is what makes the restored position structurally
      // valid where the auto-mapped one was not.
      queueMicrotask(() => {
        // The user may have switched modes again before the microtask ran.
        if (!editor.isMarkdownMode()) return;
        const selection = readMarkdownSelection(editor);
        applyMarkdown(sourceText, true);
        restoreMarkdownSelection(editor, selection, sourceText);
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
    wysiwygBaseline = baseGetMarkdown();
  }

  // Every consumer (submit handlers reading getMarkdown(), external code replacing the
  // content via setMarkdown()) now goes through the lossless layer.
  editor.getMarkdown = getLosslessMarkdown;
  editor.setMarkdown = applyMarkdown;

  snapshots.set(editor, () => {
    if (editor.isMarkdownMode() || baseGetMarkdown() !== wysiwygBaseline) return null;
    return {pristine: sourceText, baseline: wysiwygBaseline, serialize: baseGetMarkdown};
  });
}
