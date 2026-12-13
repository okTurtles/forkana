// Block-level splice of a Visual (WYSIWYG) edit back into the article's source (issue #562).
//
// Toast UI's WYSIWYG -> markdown serializer cannot represent every source construct: list
// items whose content is indented code become fenced code, `\[1\]` becomes `[[1]]`, `\(`
// loses its escape, two-space list indents and runs of blank lines are normalized. The
// line-level three-way merge (markdownThreeWayMerge.ts) undoes the cosmetic part of that,
// but it aligns the whole document at once and refuses the whole document as soon as too
// many lines fail to align, so on an imported Wikipedia article one typed word committed the
// serializer's rewrite of the entire file.
//
// This module works on the structure Toast UI itself builds instead of on lines:
//
//   1. When Visual mode is entered, the source is parsed with Toast UI's own parser and each
//      top-level markdown block is converted on its own, which says how many top-level
//      ProseMirror nodes of the Visual document it produced (a paragraph with soft breaks is
//      one paragraph node per line, a paragraph after a paragraph also gets the empty
//      separator paragraph, ...). So every top-level Visual node is tied to the source lines
//      of the block it came from (mapSourceBlocks).
//   2. When the markdown is read, the current Visual document's top-level nodes are aligned
//      with those blocks: a block is unchanged when its nodes are still there, equal and in a
//      row. ProseMirror shares untouched nodes between documents, so this is cheap.
//   3. Unchanged blocks, and the source text between them (blank-line runs included), are
//      copied from the source byte for byte. Only the nodes between two unchanged blocks
//      (a "region": edited, inserted or deleted blocks) are serialized, with their neighbors
//      as context so Toast UI chooses the same separators it would in the whole document.
//   4. Inside a region the serialization is three-way merged onto the region's source lines
//      (the same merge as before, now confined to the region), and a line the writer edited
//      keeps its own bytes around the edit (spliceLine). The merged region is used only when
//      it parses to the same document as Toast UI's own serialization of the region (or as
//      the edited nodes): otherwise the region takes Toast UI's serialization, which is what
//      the whole document used to get. Either way nothing outside the region changes.
//
// Everything that relies on Toast UI internals is checked (node counts, node types, position
// reports), and any surprise returns null: the caller then falls back to the line-level
// merge of the whole document, the behavior before this module.

import {adoptedByMultiset, lcsMatches, mergeVisualEdit, stripEscapes, ASCII_PUNCTUATION_RE, type MergeStats} from './markdownThreeWayMerge.ts';
import {unescapeLine, unescapeTypedMarkdown} from './unescapeTypedMarkdown.ts';
import {stripWidgetPlaceholders} from './base64ImageWidget.ts';

// ProseMirror nodes come from the prosemirror-model copy bundled in Toast UI, which has no
// types here.
type PMNode = any;
type MdNode = any;

// The part of Toast UI Editor this module uses.
export type BlockSpliceEditor = {
  convertor?: {
    toWysiwygModel?(mdNode: MdNode): PMNode,
    toMarkdownText?(doc: PMNode): string,
    getInfoForPosSync?(): unknown,
  },
  toastMark?: {parser?: {options?: unknown}},
};

type Block = {
  from: number, // offset of the first character of the block's first line
  to: number, // offset just after the block's last line (before its line break)
  // The top-level nodes of the Visual document the block produced, from index start of doc.
  // None for a block Toast UI shows nothing for: it is then always kept, byte for byte.
  nodes: PMNode[],
  start: number,
};

export type SourceBlocks = {
  source: string,
  doc: PMNode, // the Visual document when Visual mode was entered
  blocks: Block[],
  // The serialization of the original nodes of a region, by the blocks around it: it does
  // not change while the writer types in the region.
  baseCache?: Map<string, RegionText | null>,
};

export type SpliceStats = {
  regions?: number, // how many regions were rewritten
  serializedRegions?: number, // regions that took Toast UI's serialization (merge refused or did not round-trip)
};

// The DP of alignBlocks is O(blocks x nodes) in its middle part; the same budget as the
// line-level LCS.
const ALIGN_CELL_LIMIT = 4_000_000;

// a gap between blocks that holds a blank line
const BLANK_LINE_RE = /\n[ \t]*\n/;

type ToastMarkCtor = new (text: string, options: unknown) => {getRootNode(): MdNode};

function toastMarkOf(editor: BlockSpliceEditor): {ctor: ToastMarkCtor, options: unknown} | null {
  const tm: any = editor.toastMark;
  if (!tm || typeof tm.constructor !== 'function' || typeof tm.getRootNode !== 'function') return null;
  return {ctor: tm.constructor as ToastMarkCtor, options: tm.parser?.options ?? {}};
}

// Runs a conversion with Toast UI's caret-mapping hook pointed at info (default: a hook that
// matches nothing), so the conversions made here never move the caret position the core keeps
// for its next mode switch.
function withPosSync<T>(editor: BlockSpliceEditor, fn: () => T, info: unknown = {node: null, setMappedPos() {}}): T {
  const convertor: any = editor.convertor;
  const own = Object.hasOwn(convertor, 'getInfoForPosSync');
  const saved = convertor.getInfoForPosSync;
  convertor.getInfoForPosSync = () => info;
  try {
    return fn();
  } finally {
    if (own) convertor.getInfoForPosSync = saved;
    else delete convertor.getInfoForPosSync;
  }
}

function lineStarts(text: string): number[] {
  const starts = [0];
  for (let i = text.indexOf('\n'); i >= 0; i = text.indexOf('\n', i + 1)) starts.push(i + 1);
  return starts;
}

// parseToNodes converts markdown to the top-level nodes of a Visual document, as Toast UI
// would (without the editor's own post-processing, such as internal-link-view.ts).
function parseToNodes(editor: BlockSpliceEditor, markdown: string): PMNode[] | null {
  const tm = toastMarkOf(editor);
  if (!tm) return null;
  const root = new tm.ctor(markdown, tm.options).getRootNode();
  const doc = withPosSync(editor, () => editor.convertor.toWysiwygModel(root));
  if (!doc) return null;
  return childrenOf(doc);
}

function childrenOf(doc: PMNode): PMNode[] {
  const nodes: PMNode[] = [];
  for (let i = 0; i < doc.childCount; i++) nodes.push(doc.child(i));
  return nodes;
}

/**
 * mapSourceBlocks ties each top-level node of the Visual document doc to the source block it
 * was built from. Returns null when the source and the document do not correspond the way
 * Toast UI builds one from the other.
 */
export function mapSourceBlocks(editor: BlockSpliceEditor, source: string, doc: PMNode): SourceBlocks | null {
  if (typeof editor.convertor?.toWysiwygModel !== 'function' || typeof editor.convertor?.toMarkdownText !== 'function') return null;
  const tm = toastMarkOf(editor);
  if (!tm || !doc || typeof doc.childCount !== 'number') return null;
  // Toast UI's parser also breaks lines at \r; the offsets below assume \n only.
  if (source.includes('\r')) return null;
  const root = new tm.ctor(source, tm.options).getRootNode();
  const starts = lineStarts(source);
  const lineEnd = (line: number) => (line < starts.length ? starts[line] - 1 : source.length);

  const blocks: Block[] = [];
  let nodeIdx = 0;
  for (let md = root.firstChild; md; md = md.next) {
    const pos = md.sourcepos;
    if (!pos) return null;
    const from = starts[pos[0][0] - 1];
    let endLine = pos[1][0];
    // A list's (or list item's) range runs over the blank lines after it: they belong to the
    // separator, which stays the source's own unless the region around it changes.
    while (endLine > pos[0][0] && !source.slice(starts[endLine - 1], lineEnd(endLine)).trim()) endLine--;
    const to = lineEnd(endLine);
    if (from === undefined || to < from) return null;
    const prev = blocks.at(-1);
    if (prev && from <= prev.to) return null;
    const converted = withPosSync(editor, () => editor.convertor.toWysiwygModel(md));
    const count: number = converted?.childCount ?? 0;
    if (nodeIdx + count > doc.childCount) return null;
    const nodes: PMNode[] = [];
    for (let i = 0; i < count; i++) {
      const node = doc.child(nodeIdx + i);
      // Same node types: the conversion grouped the nodes the way the editor did. Contents may
      // differ (internal-link-view.ts turns some text into links after the conversion).
      if (node.type.name !== converted.child(i).type.name) return null;
      nodes.push(node);
    }
    blocks.push({from, to, nodes, start: nodeIdx});
    nodeIdx += count;
  }
  if (nodeIdx !== doc.childCount) return null;
  // Between blocks there may only be blank lines: everything else is in a block.
  let last = 0;
  for (const block of blocks) {
    if (source.slice(last, block.from).trim()) return null;
    last = block.to;
  }
  if (source.slice(last).trim()) return null;
  return {source, doc, blocks, baseCache: new Map()};
}

const sameNode = (a: PMNode, b: PMNode) => a === b || a.eq(b);

type Kept = {block: number, at: number};

// alignBlocks finds the largest set of blocks whose nodes are still in the document, in a
// row and in order. Returns, increasing in both, each kept block with the index of its first
// node in nodes; null when the problem is too large.
//
// ProseMirror keeps the very node objects of untouched blocks, so blocks are first anchored
// by identity in O(n) (the longest increasing run of them); the DP below only runs between
// two anchors, where the edits are, usually on a handful of blocks.
function alignBlocks(blocks: Block[], nodes: PMNode[]): Kept[] | null {
  const matchAt = (b: number, at: number) => {
    const own = blocks[b].nodes;
    if (at < 0 || at + own.length > nodes.length) return false;
    for (let k = 0; k < own.length; k++) if (!sameNode(own[k], nodes[at + k])) return false;
    return true;
  };
  const indexOf = new Map<PMNode, number>();
  for (let i = nodes.length - 1; i >= 0; i--) indexOf.set(nodes[i], i);
  const candidates: Kept[] = [];
  for (let b = 0; b < blocks.length; b++) {
    if (!blocks[b].nodes.length) continue;
    const at = indexOf.get(blocks[b].nodes[0]);
    if (at !== undefined && matchAt(b, at)) candidates.push({block: b, at});
  }
  const anchors = longestRun(candidates, blocks);

  const kept: Kept[] = [];
  let b0 = 0;
  let n0 = 0;
  for (const anchor of [...anchors, {block: blocks.length, at: nodes.length}]) {
    const between = alignRange(blocks, matchAt, b0, anchor.block, n0, anchor.at);
    if (!between) return null;
    kept.push(...between);
    if (anchor.block === blocks.length) break;
    kept.push(anchor);
    b0 = anchor.block + 1;
    n0 = anchor.at + blocks[anchor.block].nodes.length;
  }
  return kept;
}

// longestRun picks, among candidate anchors (increasing in block), the longest run that is
// also increasing in node index without overlapping (patience sorting, O(n log n)).
function longestRun(candidates: Kept[], blocks: Block[]): Kept[] {
  const tails: number[] = []; // index in candidates of the smallest tail of each run length
  const prev = new Array<number>(candidates.length).fill(-1);
  for (let i = 0; i < candidates.length; i++) {
    let lo = 0;
    let hi = tails.length;
    while (lo < hi) {
      const mid = (lo + hi) >> 1;
      if (candidates[tails[mid]].at < candidates[i].at) lo = mid + 1;
      else hi = mid;
    }
    if (lo > 0) prev[i] = tails[lo - 1];
    tails[lo] = i;
  }
  const run: Kept[] = [];
  for (let i = tails.length ? tails[tails.length - 1] : -1; i >= 0; i = prev[i]) run.unshift(candidates[i]);
  // the same node object twice in a document could make two anchors overlap: drop those
  const out: Kept[] = [];
  let end = 0;
  for (const a of run) {
    if (a.at < end) continue;
    out.push(a);
    end = a.at + blocks[a.block].nodes.length;
  }
  return out;
}

// alignRange aligns blocks [b0, b1) with nodes [n0, n1): common head and tail first, then a
// DP over the middle; null when that middle is too large.
function alignRange(blocks: Block[], matchAt: (b: number, at: number) => boolean, b0: number, b1: number, n0: number, n1: number): Kept[] | null {
  const head: Kept[] = [];
  while (b0 < b1 && n0 + blocks[b0].nodes.length <= n1 && matchAt(b0, n0)) {
    head.push({block: b0, at: n0});
    n0 += blocks[b0].nodes.length;
    b0++;
  }
  const tail: Kept[] = [];
  while (b1 > b0 && n1 - blocks[b1 - 1].nodes.length >= n0 && matchAt(b1 - 1, n1 - blocks[b1 - 1].nodes.length)) {
    n1 -= blocks[b1 - 1].nodes.length;
    b1--;
    tail.unshift({block: b1, at: n1});
  }
  const rows = b1 - b0;
  const cols = n1 - n0;
  if (rows === 0) return [...head, ...tail];
  if ((rows + 1) * (cols + 1) > ALIGN_CELL_LIMIT) return null;
  // dp[i][j]: most nodes kept with blocks b0+i.. and nodes n0+j.. (exclusive bounds b1, n1)
  const width = cols + 1;
  const dp = new Uint32Array((rows + 1) * width);
  const take = new Uint8Array((rows + 1) * width);
  for (let i = rows - 1; i >= 0; i--) {
    const size = blocks[b0 + i].nodes.length;
    for (let j = cols; j >= 0; j--) {
      let best = Math.max(dp[(i + 1) * width + j], j < cols ? dp[i * width + j + 1] : 0);
      if (j + size <= cols && matchAt(b0 + i, n0 + j)) {
        const kept = size + dp[(i + 1) * width + j + size];
        if (kept >= best) {
          best = kept;
          take[i * width + j] = 1;
        }
      }
      dp[i * width + j] = best;
    }
  }
  const middle: Kept[] = [];
  let i = 0;
  let j = 0;
  while (i < rows) {
    if (take[i * width + j]) {
      middle.push({block: b0 + i, at: n0 + j});
      j += blocks[b0 + i].nodes.length;
      i++;
    } else if (j >= cols || dp[(i + 1) * width + j] >= dp[i * width + j + 1]) {
      i++;
    } else {
      j++;
    }
  }
  return [...head, ...middle, ...tail];
}

// serializeNodes serializes nodes as one document and returns the text each node added
// (separators before it included), widget placeholders removed; null when Toast UI did not
// report every node's end.
function serializeNodes(editor: BlockSpliceEditor, schema: any, nodes: PMNode[]): string[] | null {
  const doc = schema.topNodeType.create(null, nodes);
  const ends: Array<[number, number]> = [];
  // Toast UI reports, through this hook, the [line, ch] where the top-level node `node`
  // ended in the text written so far; it asks for each top-level node in turn.
  const info = {
    get node() {
      return ends.length < doc.childCount ? doc.child(ends.length) : null;
    },
    setMappedPos(pos: unknown) {
      if (Array.isArray(pos)) ends.push([pos[0], pos[1]]);
    },
  };
  const text: string = withPosSync(editor, () => editor.convertor.toMarkdownText(doc), info);
  if (ends.length !== nodes.length) return null;
  const starts = lineStarts(text);
  const segments: string[] = [];
  let last = 0;
  for (const [line, ch] of ends) {
    const end = starts[line - 1] + ch - 1;
    if (!(end >= last && end <= text.length)) return null;
    segments.push(stripWidgetPlaceholders(text.slice(last, end)));
    last = end;
  }
  if (segments.length) segments[segments.length - 1] += stripWidgetPlaceholders(text.slice(last));
  return segments;
}

const leadingNewlines = (s: string) => s.length - s.replace(/^\n+/, '').length;
const trailingNewlines = (s: string) => s.length - s.replace(/\n+$/, '').length;
const isEmptyParagraph = (node: PMNode) => node?.type.name === 'paragraph' && node.childCount === 0;

type RegionText = {
  core: string, // the region's markdown, without the line breaks around it
  lead: number, // line breaks Toast UI puts between the previous node and the region
  tail: number, // line breaks Toast UI puts between the region and the next node
};

// regionText serializes nodes between their neighbors prev and next (either may be absent).
function regionText(editor: BlockSpliceEditor, schema: any, prev: PMNode, nodes: PMNode[], next: PMNode): RegionText | null {
  const all = [...(prev ? [prev] : []), ...nodes, ...(next ? [next] : [])];
  const segments = serializeNodes(editor, schema, all);
  if (!segments) return null;
  const first = prev ? 1 : 0;
  const raw = segments.slice(first, first + nodes.length).join('');
  const core = raw.replace(/^\n+/, '').replace(/\n+$/, '');
  const lead = (prev ? trailingNewlines(segments[0]) : 0) + leadingNewlines(raw);
  let tail = trailingNewlines(raw) + (next ? leadingNewlines(segments.at(-1)) : 0);
  // An empty paragraph after the region is a blank line itself.
  if (next && isEmptyParagraph(next)) tail = Math.max(tail, 2);
  return {core, lead, tail};
}

// Without empty paragraphs at either end: they are separators, which the source writes as
// blank lines between blocks.
function trimEmpty(nodes: PMNode[]): PMNode[] {
  let a = 0;
  let b = nodes.length;
  while (a < b && isEmptyParagraph(nodes[a])) a++;
  while (b > a && isEmptyParagraph(nodes[b - 1])) b--;
  return nodes.slice(a, b);
}

function sameNodes(a: PMNode[], b: PMNode[]): boolean {
  if (!a || !b) return false;
  const x = trimEmpty(a);
  const y = trimEmpty(b);
  return x.length === y.length && x.every((n, i) => sameNode(n, y[i]));
}

// Is the backslash at i (if any) the start of an escape in line?
function escapesNext(line: string, i: number): boolean {
  if (line[i] !== '\\' || i + 1 >= line.length || !ASCII_PUNCTUATION_RE.test(line[i + 1])) return false;
  let run = 0;
  for (let k = i - 1; k >= 0 && line[k] === '\\'; k--) run++;
  return run % 2 === 0;
}

// strippedWithMap removes backslash escapes as stripEscapes does, keeping for each kept
// character the index in line where it starts (its backslash, for an escaped one).
function strippedWithMap(line: string): {text: string, index: number[]} {
  let text = '';
  const index: number[] = [];
  for (let i = 0; i < line.length; i++) {
    const start = i;
    if (escapesNext(line, i)) i++;
    text += line[i];
    index.push(start);
  }
  index.push(line.length);
  return {text, index};
}

export type SplicedLine = {
  line: string,
  // the part of line that came from the edit: [start, end) in line, and where it starts in
  // the serialized line
  start: number,
  end: number,
  theirsStart: number,
};

/**
 * spliceLine applies the difference between base (Toast UI's serialization of the source line
 * ours) and theirs (its serialization after the writer's edit) to ours, so the rest of the
 * line keeps its own bytes (escapes, spacing). The place of the edit in ours is found from
 * the text around it, escapes aside, and must be unique; null otherwise.
 */
export function spliceLine(ours: string, base: string, theirs: string): SplicedLine | null {
  if (base === theirs) return null;
  let p = 0;
  while (p < base.length && p < theirs.length && base[p] === theirs[p]) p++;
  let s = 0;
  while (s < base.length - p && s < theirs.length - p && base[base.length - 1 - s] === theirs[theirs.length - 1 - s]) s++;
  // Do not cut an escape in two: the common prefix may end on its backslash, and the common
  // suffix may start on the character it escapes.
  const escapeStartBefore = (line: string, at: number) => at > 0 && escapesNext(line, at - 1);
  while (p > 0 && (escapeStartBefore(base, p) || escapeStartBefore(theirs, p))) p--;
  while (s > 0 && (escapeStartBefore(base, base.length - s) || escapeStartBefore(theirs, theirs.length - s))) s--;
  const baseEnd = base.length - s;
  const theirsEnd = theirs.length - s;

  const target = strippedWithMap(ours);
  const head = stripEscapes(base.slice(0, p));
  const removed = stripEscapes(base.slice(p, baseEnd));
  const tail = stripEscapes(base.slice(baseEnd));
  for (const size of [40, 24, 12]) {
    const h = head.slice(-size);
    const t = tail.slice(0, size);
    if (!h && !t) break;
    const found: number[] = [];
    const after = removed + t;
    for (let k = h.length; k + after.length <= target.text.length; k++) {
      if (target.text.startsWith(after, k) && target.text.slice(k - h.length, k) === h) found.push(k);
    }
    if (found.length > 1) return null;
    if (found.length === 1) {
      const start = target.index[found[0]];
      const end = target.index[found[0] + removed.length];
      const fragment = theirs.slice(p, theirsEnd);
      return {line: ours.slice(0, start) + fragment + ours.slice(end), start, end: start + fragment.length, theirsStart: p};
    }
  }
  return null;
}

type RegionLines = {
  lines: string[],
  adopted: boolean[], // the line is the serializer's: unescape typed markdown in it
  spliced: Array<SplicedLine & {index: number, theirs: string}>, // source lines with an edit spliced in
};

// commonIndent is the indentation (up to 3 spaces: more would be code) of the least indented
// non-blank line.
function commonIndent(lines: string[]): string {
  let min = 4;
  for (const line of lines) {
    if (!line.trim()) continue;
    min = Math.min(min, line.length - line.replace(/^ +/, '').length);
  }
  return min < 4 ? ' '.repeat(min) : '';
}

// mergeRegion merges the region's new serialization theirs onto its source lines ours, base
// being the serialization of those source lines.
function mergeRegion(editor: BlockSpliceEditor, ours: string, base: string, theirs: string, edited: PMNode[], stats: SpliceStats): RegionLines {
  const serialized = (): RegionLines => {
    stats.serializedRegions = (stats.serializedRegions ?? 0) + 1;
    return {lines: theirs.split('\n'), adopted: adoptedByMultiset(base, theirs), spliced: []};
  };
  const mergeStats: MergeStats = {};
  const merged = mergeVisualEdit(ours, base, theirs, mergeStats);
  if (merged === null) return serialized();
  const lines = merged.split('\n');
  const adopted = Array.from(mergeStats.adoptedLines ?? lines.map(() => true));
  const spliced: RegionLines['spliced'] = [];

  // Lines the writer edited: a run of serialized lines that replaced as many baseline lines.
  // Each is spliced into its source line, so only the edit itself changes the line.
  const baseLines = base.split('\n');
  const theirLines = theirs.split('\n');
  const ourLines = ours.split('\n');
  const matches = lcsMatches(baseLines, theirLines);
  if (matches) {
    const used = new Set(mergeStats.sourceLines?.filter((i) => i >= 0));
    let pb = 0;
    let pt = 0;
    for (const [mb, mt] of [...matches, [baseLines.length, theirLines.length]]) {
      if (mb - pb === mt - pt) {
        for (let k = 0; k < mb - pb; k++) {
          const t = pt + k;
          if (!adopted[t]) continue;
          const o = mergeStats.oursOfBase?.get(pb + k);
          if (o === undefined || used.has(o)) continue;
          const result = spliceLine(ourLines[o], baseLines[pb + k], theirLines[t]);
          if (!result) continue;
          used.add(o);
          lines[t] = result.line;
          adopted[t] = false;
          spliced.push({...result, index: t, theirs: theirLines[t]});
        }
      }
      pb = mb + 1;
      pt = mt + 1;
    }
  }

  // Toast UI writes the region from column 0, the source may indent it (`  * item`): the
  // lines taken from the serialization get the source's indent too, or a serialized item
  // next to indented source items would read as their sibling at another depth (or nest the
  // next one).
  const indent = commonIndent(ourLines);
  if (indent) {
    for (let t = 0; t < lines.length; t++) {
      if (adopted[t] && lines[t].trim()) lines[t] = indent + lines[t];
    }
  }

  // The merge keeps source lines next to serialized ones; check the result still means what
  // the writer sees. Escapes are compared as they are (typed markdown is unescaped later, in
  // both cases alike).
  const text = lines.join('\n');
  if (text !== theirs) {
    const parsed = parseToNodes(editor, text);
    if (!sameNodes(parsed, parseToNodes(editor, theirs)) && !sameNodes(parsed, edited)) return serialized();
  }
  return {lines, adopted, spliced};
}

/**
 * spliceVisualEdit returns the source with the Visual document doc's edits spliced in, block
 * by block; null when the document cannot be mapped (the caller then falls back).
 */
export function spliceVisualEdit(editor: BlockSpliceEditor, map: SourceBlocks, doc: PMNode, stats: SpliceStats = {}): string | null {
  const {source, blocks, baseCache} = map;
  const oldDoc = map.doc;
  if (doc === oldDoc || doc.eq(oldDoc)) return source;
  const schema = doc.type.schema;
  const nodes = childrenOf(doc);
  const kept = alignBlocks(blocks, nodes);
  if (!kept) return null;

  const out: string[] = [];
  const adoptedOut: boolean[] = [];
  const splicedOut: Array<RegionLines['spliced'][number] & {lineIndex: number}> = [];
  let lineCount = 0; // line breaks in out so far
  const emit = (text: string) => {
    out.push(text);
    for (let i = text.indexOf('\n'); i >= 0; i = text.indexOf('\n', i + 1)) lineCount++;
  };
  const emitRegion = (region: RegionLines) => {
    for (const [i, adopted] of region.adopted.entries()) {
      if (adopted) adoptedOut[lineCount + i] = true;
    }
    for (const s of region.spliced) splicedOut.push({...s, lineIndex: lineCount + s.index});
    emit(region.lines.join('\n'));
  };

  let regions = 0;
  let cursor = 0; // source offset copied so far
  const anchors = [{block: -1, at: 0}, ...kept, {block: blocks.length, at: nodes.length}];
  for (let a = 0; a + 1 < anchors.length; a++) {
    const prevAnchor = anchors[a];
    const nextAnchor = anchors[a + 1];
    const prevBlock = prevAnchor.block >= 0 ? blocks[prevAnchor.block] : null;
    const nextBlock = nextAnchor.block < blocks.length ? blocks[nextAnchor.block] : null;
    const removed = blocks.slice(prevAnchor.block + 1, nextAnchor.block);
    const nodesStart = prevBlock ? prevAnchor.at + prevBlock.nodes.length : 0;
    const added = nodes.slice(nodesStart, nextAnchor.at);
    if (!removed.length && !added.length) continue;
    regions++;

    const prevNode = nodesStart > 0 ? nodes[nodesStart - 1] : null;
    const nextNode = nextAnchor.at < nodes.length ? nodes[nextAnchor.at] : null;
    const theirs = added.length ? regionText(editor, schema, prevNode, added, nextNode) : null;
    if (added.length && !theirs) return null;
    const prevEnd = prevBlock ? prevBlock.to : 0;
    const nextStart = nextBlock ? nextBlock.from : source.length;

    if (!theirs?.core) {
      // Deleted blocks (or only empty paragraphs added): the neighbors are joined with the
      // separator Toast UI writes between them, a soft break or a blank line. A blank line
      // keeps the source's own spelling when one of the gaps around the deleted blocks had
      // one: "Intro:\n* a\n\nNext" without its list is "Intro:\n\nNext" (an empty
      // paragraph was left) or "Intro:\nNext" (the paragraphs were joined), never the gap
      // that only worked before a list.
      if (!removed.length) continue;
      if (!prevBlock || !nextBlock) {
        emit(source.slice(cursor, nextBlock ? removed[0].from : prevEnd));
        cursor = nextBlock ? nextStart : removed.at(-1).to;
        continue;
      }
      const joined = theirs ?? regionText(editor, schema, prevNode, [], nextNode);
      if (!joined) return null;
      const breaks = added.length ? Math.max(joined.lead + joined.tail, 2) : joined.lead + joined.tail;
      const gapBefore = source.slice(prevEnd, removed[0].from);
      const gapAfter = source.slice(removed.at(-1).to, nextStart);
      let separator = '\n';
      // (a neighbor Toast UI shows nothing for sits between nodes Toast UI would join: keep the gap)
      if (breaks > 1 || !prevBlock.nodes.length || !nextBlock.nodes.length) separator = BLANK_LINE_RE.test(gapBefore) ? gapBefore : BLANK_LINE_RE.test(gapAfter) ? gapAfter : '\n\n';
      emit(source.slice(cursor, prevEnd));
      emit(separator);
      cursor = nextStart;
      continue;
    }

    // The separator before the region: a single line break where Toast UI joins the region to
    // the previous paragraph (a soft break), the source's own blank lines otherwise.
    const firstRemoved = removed[0];
    const lastRemoved = removed.at(-1);
    let before: string;
    if (!prevBlock) before = firstRemoved ? source.slice(0, firstRemoved.from) : '';
    else if (theirs.lead <= 1 && prevBlock.nodes.length) before = '\n';
    else if (firstRemoved && keepsSeparator(source.slice(prevEnd, firstRemoved.from), firstRemoved.nodes[0], added[0])) before = source.slice(prevEnd, firstRemoved.from);
    else before = '\n\n';
    let after: string;
    if (!nextBlock) after = source.slice(lastRemoved ? lastRemoved.to : prevEnd);
    else if (theirs.tail <= 1 && nextBlock.nodes.length) after = '\n';
    else {
      const gap = source.slice(lastRemoved ? lastRemoved.to : prevEnd, nextStart);
      after = keepsSeparator(gap, lastRemoved?.nodes.at(-1), added.at(-1)) ? gap : '\n\n';
    }

    let region: RegionLines;
    if (removed.length) {
      const ours = source.slice(firstRemoved.from, lastRemoved.to);
      const key = `${prevAnchor.block}:${nextAnchor.block}`;
      let base = baseCache?.get(key);
      if (base === undefined) {
        const removedNodes = removed.flatMap((b) => b.nodes);
        const oldStart = firstRemoved.start;
        const oldEnd = lastRemoved.start + lastRemoved.nodes.length;
        const prevOld = oldStart > 0 ? oldDoc.child(oldStart - 1) : null;
        const nextOld = oldEnd < oldDoc.childCount ? oldDoc.child(oldEnd) : null;
        base = regionText(editor, schema, prevOld, removedNodes, nextOld);
        baseCache?.set(key, base);
      }
      if (!base) return null;
      region = mergeRegion(editor, ours, base.core, theirs.core, added, stats);
    } else {
      const lines = theirs.core.split('\n');
      region = {lines, adopted: lines.map(() => true), spliced: []};
    }

    emit(source.slice(cursor, prevEnd));
    emit(before);
    emitRegion(region);
    emit(after);
    cursor = nextBlock ? nextStart : source.length;
  }
  emit(source.slice(cursor));
  stats.regions = regions;

  const raw = out.join('');
  const rawLines = raw.split('\n');
  const adopted = rawLines.map((_, i) => adoptedOut[i] === true);
  const text = adopted.includes(true) ? unescapeTypedMarkdown(raw, adopted) : raw;
  if (!splicedOut.length) return text;

  // The edit spliced into a source line is the serializer's text: unescape it as an adopted
  // line would be, unless it is code. Whether the line is code is read from the serialized
  // line in place, with the same fence tracking unescapeTypedMarkdown does.
  const probe = Array.from(rawLines);
  const probeAdopted = Array.from(adopted);
  for (const s of splicedOut) {
    probe[s.lineIndex] = s.theirs;
    probeAdopted[s.lineIndex] = true;
  }
  const probed = unescapeTypedMarkdown(probe.join('\n'), probeAdopted).split('\n');
  const result = text.split('\n');
  for (const s of splicedOut) {
    if (probed[s.lineIndex] === s.theirs) continue; // code, or nothing to unescape
    const ticksBefore = (s.theirs.slice(0, s.theirsStart).match(/`/g) ?? []).length;
    if (ticksBefore % 2 === 1) continue; // inside an inline code span
    const line = result[s.lineIndex];
    result[s.lineIndex] = line.slice(0, s.start) + unescapeLine(line.slice(s.start, s.end)) + line.slice(s.end);
  }
  return result.join('\n');
}

// keepsSeparator tells whether the source's separator gap may stay between a neighbor and
// the region. A gap without a blank line is only kept while the region starts (or ends) with
// the same kind of block as the source did: "# Title\ntext" may stay as it is, but a
// paragraph right under a list item would become part of it.
function keepsSeparator(gap: string, oldNode: PMNode, newNode: PMNode): boolean {
  if (BLANK_LINE_RE.test(gap)) return true;
  if (!oldNode || !newNode) return false;
  // the markup too: "text\n1. item" is a list after a paragraph, "text\n3. item" is not
  return oldNode.sameMarkup(newNode);
}
