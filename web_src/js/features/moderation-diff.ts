/* The changes of a case (#543): the hunks of the #521 contract (DiffHunk, a part's changes on
   the case page and the whole article's in "Compare full article") drawn side by side (Compare
   table 8703:31790, 8543:113713) or as a − / + list on a phone (8703:32236). Lines are the
   README's own, numbered as in the README: plain text, set with textContent, never HTML. */

export type DiffLine = {op: ' ' | '-' | '+', old: number, new: number, text: string};
export type DiffHunk = {old_start: number, old_lines: number, new_start: number, new_lines: number, lines: DiffLine[]};

export type SideCell = {number: number, text: string};
/* One row of the side-by-side table: the line as reported, the line now (either can be
   missing: an added or a removed line), and whether it changed. */
export type SideRow = {old: SideCell | null, now: SideCell | null, changed: boolean};

/* A blank line carries nothing to read: the tables leave it out, as the design does. */
export function isBlank(text: string): boolean {
  return text.trim() === '';
}

/* Whether a hunk changes a line the tables show: one that only adds or removes blank lines
   has nothing to draw, so it isn't counted as a change. */
export function hasVisibleChange(hunk: DiffHunk): boolean {
  return hunk.lines.some((l) => l.op !== ' ' && !isBlank(l.text));
}

/* A Markdown ATX heading ("## Career") without its marks, or null for any other line. */
export function headingText(text: string): string | null {
  const m = /^#{1,6}\s+(.*?)\s*#*\s*$/.exec(text);
  return m ? m[1] : null;
}

/* The rows of one hunk, side by side: unchanged lines face themselves; a run of removed lines
   faces the run of added lines that follows it, row by row, and the longer run's extra lines
   face nothing. Blank lines are left out. */
export function sideBySideRows(lines: DiffLine[]): SideRow[] {
  const rows: SideRow[] = [];
  let removed: DiffLine[] = [];
  let added: DiffLine[] = [];
  const flush = () => {
    const removedShown = removed.filter((l) => !isBlank(l.text));
    const addedShown = added.filter((l) => !isBlank(l.text));
    for (let i = 0; i < Math.max(removedShown.length, addedShown.length); i++) {
      const o = removedShown[i], n = addedShown[i];
      rows.push({old: o ? {number: o.old, text: o.text} : null, now: n ? {number: n.new, text: n.text} : null, changed: true});
    }
    removed = [];
    added = [];
  };
  for (const line of lines) {
    if (line.op === '-') {
      if (added.length) flush(); // a "+" run followed by "-": a new pair
      removed.push(line);
    } else if (line.op === '+') {
      added.push(line);
    } else {
      flush();
      if (!isBlank(line.text)) rows.push({old: {number: line.old, text: line.text}, now: {number: line.new, text: line.text}, changed: false});
    }
  }
  flush();
  return rows;
}

/* The lines of a hunk for the − / + list, blank ones left out. */
export function unifiedLines(lines: DiffLine[]): DiffLine[] {
  return lines.filter((l) => !isBlank(l.text));
}

/* Whether a hunk changes the README lines first..last as reported (the reported part, in
   "Compare full article"): one of its removed lines is in the range, or a line is added after
   one that is. Its unchanged context lines don't count: an edit just before or after the
   part isn't in it. */
export function hunkInRange(hunk: DiffHunk, first: number, last: number): boolean {
  if (!first || !last) return false;
  // the old line an added line follows
  let before = hunk.old_lines ? hunk.old_start - 1 : hunk.old_start;
  for (const l of hunk.lines) {
    if (l.op === '-' && l.old >= first && l.old <= last) return true;
    if (l.op === '+' && before >= first && before <= last) return true;
    if (l.op !== '+') before = l.old;
  }
  return false;
}

/* Two digits at least, as the side-by-side table numbers lines (02, 03, …). */
export function padLine(n: number): string {
  return String(n).padStart(2, '0');
}

function el<K extends keyof HTMLElementTagNameMap>(tag: K, className: string, text?: string): HTMLElementTagNameMap[K] {
  const e = document.createElement(tag);
  e.className = className;
  if (text !== undefined) e.textContent = text;
  return e;
}

// a line's text: a heading without its marks, in bold
function lineText(text: string, className: string): HTMLElement {
  const heading = headingText(text);
  return el('span', className + (heading === null ? '' : ' heading'), heading ?? text);
}

function sideCell(cell: SideCell | null, changed: boolean, side: 'old' | 'now'): HTMLElement {
  const div = el('div', `moderation-diff-cell ${side}${changed ? ' changed' : ''}${cell ? '' : ' empty'}`);
  div.append(el('span', 'moderation-diff-number', cell ? padLine(cell.number) : ''));
  const text = el('div', 'moderation-diff-text');
  if (cell) {
    const content = lineText(cell.text, 'moderation-diff-line');
    if (changed && side === 'now') content.classList.add('moderation-diff-mark');
    text.append(content);
  }
  div.append(text);
  return div;
}

export type RenderOptions = {
  header?: HTMLTemplateElement | null, // the column titles (case_diff_header.tmpl)
  band?: {text: string, before: number} | null, // a band above the hunk at that index
};

/* The side-by-side table of the hunks: rows of two cells, a gap between hunks. Each hunk's
   first row carries data-hunk="index". */
export function renderSideBySide(hunks: DiffHunk[], opts: RenderOptions = {}): HTMLElement {
  const table = el('div', 'moderation-diff-table');
  const head = opts.header?.content.firstElementChild;
  if (head) table.append(head.cloneNode(true));
  for (const [i, hunk] of hunks.entries()) {
    if (opts.band && opts.band.before === i) table.append(el('div', 'moderation-diff-band', opts.band.text));
    else if (i > 0) table.append(el('div', 'moderation-diff-gap', '⋯'));
    for (const [j, row] of sideBySideRows(hunk.lines).entries()) {
      const tr = el('div', `moderation-diff-row${row.changed ? ' changed' : ''}`);
      if (j === 0) tr.setAttribute('data-hunk', String(i));
      tr.append(sideCell(row.old, row.changed, 'old'), sideCell(row.now, row.changed, 'now'));
      table.append(tr);
    }
  }
  return table;
}

/* The − / + list of the hunks (8703:32236): the line number (the new one, or the old one for
   a removed line), the mark, the text. */
export function renderUnified(hunks: DiffHunk[]): HTMLElement {
  const list = el('div', 'moderation-diff-unified');
  for (const [i, hunk] of hunks.entries()) {
    if (i > 0) list.append(el('div', 'moderation-diff-gap', '⋯'));
    for (const [j, line] of unifiedLines(hunk.lines).entries()) {
      const kind = line.op === '-' ? 'removed' : line.op === '+' ? 'added' : 'same';
      const row = el('div', `moderation-diff-urow ${kind}`);
      if (j === 0) row.setAttribute('data-hunk', String(i));
      row.append(
        el('span', 'moderation-diff-number', String(line.op === '-' ? line.old : line.new)),
        el('span', 'moderation-diff-sign', line.op === '-' ? '−' : line.op === '+' ? '+' : ''),
        lineText(line.text, 'moderation-diff-text'),
      );
      list.append(row);
    }
  }
  return list;
}
