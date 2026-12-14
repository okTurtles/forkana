// Reading and writing the Markdown footnotes that hold an article's citations (issue #399):
// "[^label]" in the text, "[^label]: citation" on a line of its own. The renderer numbers the
// references by the order of their first use in the text, as Wikipedia does, so these helpers
// do the same to show writers the number a reference gets.

export type FootnoteSource = {
  label: string,
  number: number, // as rendered: by first use in the text
  text: string, // the definition's first line, Markdown
};

const FENCE_RE = /^ {0,3}(`{3,}|~{3,})/;
const DEFINITION_RE = /^ {0,3}\[\^([^\]\s]+)\]:[ \t]?(.*)$/;
// a "[^1]:" in running text is a reference too (definition lines are skipped)
const REFERENCE_RE = /\[\^([^\]\s]+)\]/g;

type Line = {text: string, inCode: boolean};

// markdownLines splits the Markdown in lines, telling those in fenced code; openFence is the
// fence of a code block left open at the end, if any.
function markdownLines(markdown: string): {lines: Line[], openFence: string} {
  const out: Line[] = [];
  let fence = '';
  for (const text of markdown.split('\n')) {
    const m = FENCE_RE.exec(text);
    if (fence) {
      out.push({text, inCode: true});
      if (m && m[1][0] === fence[0] && m[1].length >= fence.length && text.trim() === m[1]) fence = '';
      continue;
    }
    if (m) {
      fence = m[1];
      out.push({text, inCode: true});
      continue;
    }
    out.push({text, inCode: false});
  }
  return {lines: out, openFence: fence};
}

// isInFencedCode reports whether the end of the Markdown is inside a fenced code block.
export function isInFencedCode(markdown: string): boolean {
  return markdownLines(markdown).lines.at(-1)?.inCode ?? false;
}

// stripCodeSpans blanks the inline code of a line, where "[^1]" is not a reference.
function stripCodeSpans(line: string): string {
  return line.replace(/(`+)[\s\S]*?\1/g, (s) => ' '.repeat(s.length));
}

// referenceMatches lists the footnote references of a line of text as the renderer reads them:
// not in inline code, not escaped ("\[^1]" is text, "\\[^1]" a reference; CI review #3). The
// indexes are those of the line.
function referenceMatches(line: string): Array<{label: string, start: number, end: number}> {
  const out = [];
  for (const m of stripCodeSpans(line).matchAll(REFERENCE_RE)) {
    let backslashes = 0;
    for (let i = m.index - 1; i >= 0 && line[i] === '\\'; i--) backslashes++;
    if (backslashes % 2 === 1) continue;
    out.push({label: m[1], start: m.index, end: m.index + m[0].length});
  }
  return out;
}

// footnoteDefinitions returns the footnote definitions of the Markdown, by label.
export function footnoteDefinitions(markdown: string): Map<string, string> {
  const defs = new Map<string, string>();
  for (const line of markdownLines(markdown).lines) {
    if (line.inCode) continue;
    const m = DEFINITION_RE.exec(line.text);
    if (m && !defs.has(m[1])) defs.set(m[1], m[2].trim());
  }
  return defs;
}

// referencedLabels returns the labels of the footnotes used in the text, in order of first
// use, whether they are defined or not.
export function referencedLabels(markdown: string): string[] {
  const seen = new Set<string>();
  const labels: string[] = [];
  for (const line of markdownLines(markdown).lines) {
    if (line.inCode || DEFINITION_RE.test(line.text)) continue;
    for (const {label} of referenceMatches(line.text)) {
      if (!seen.has(label)) {
        seen.add(label);
        labels.push(label);
      }
    }
  }
  return labels;
}

// footnoteSources returns the sources the article cites, numbered as they render.
export function footnoteSources(markdown: string): FootnoteSource[] {
  const defs = footnoteDefinitions(markdown);
  const sources: FootnoteSource[] = [];
  for (const label of referencedLabels(markdown)) {
    const text = defs.get(label);
    if (text !== undefined) sources.push({label, number: sources.length + 1, text});
  }
  return sources;
}

// nextFootnoteLabel returns an unused label for a new footnote: the next number.
export function nextFootnoteLabel(markdown: string): string {
  let max = 0;
  const labels = [...footnoteDefinitions(markdown).keys(), ...referencedLabels(markdown)];
  for (const label of labels) {
    if (/^\d+$/.test(label)) max = Math.max(max, Number(label));
  }
  return String(max + 1);
}

// referenceNumberAt returns the number a reference to label gets when it is inserted at the
// end of textBefore (the Markdown before the caret): an existing source keeps its number if
// it is already used before; otherwise it comes after the sources used before the caret.
// Like the renderer, it only numbers the references that have a definition: defined holds
// the article's labels (label itself counts as defined).
export function referenceNumberAt(textBefore: string, label: string, defined: ReadonlySet<string>): number {
  const before = referencedLabels(textBefore).filter((l) => l === label || defined.has(l));
  const i = before.indexOf(label);
  return i >= 0 ? i + 1 : before.length + 1;
}

// appendFootnoteDefinition adds "[^label]: text" at the end of the Markdown, after the other
// definitions when the document ends with them, else after a blank line. A code block left
// open at the end is closed first, or the definition would be code.
export function appendFootnoteDefinition(markdown: string, label: string, text: string): string {
  const definition = `[^${label}]: ${text}`;
  let body = markdown.replace(/\s+$/, '');
  const fence = markdownLines(body).openFence;
  if (fence) body += `\n${fence}`;
  if (!body) return `${definition}\n`;
  const lastLine = body.slice(body.lastIndexOf('\n') + 1);
  const separator = DEFINITION_RE.test(lastLine) ? '\n' : '\n\n';
  return `${body}${separator}${definition}\n`;
}

// replaceFootnoteDefinition puts text in place of the first definition of label (#158, Edit
// citation [n] → Save).
export function replaceFootnoteDefinition(markdown: string, label: string, text: string): string {
  const {lines} = markdownLines(markdown);
  const block = definitionBlock(lines, label);
  if (!block) return markdown;
  const out = lines.map((l) => l.text);
  const first = lines[block.start].text;
  // the dialog edited the whole definition (footnoteDefinitionText): its continuation goes too
  out.splice(block.start, block.end - block.start, `${first.slice(0, first.indexOf(']:') + 2)} ${text}`);
  return out.join('\n');
}

// a line that starts a block of its own, so no lazy continuation of a paragraph: a definition,
// a heading, a quote, a list item, a fence or a thematic break
const BLOCK_START_RE = /^ {0,3}(?:\[\^[^\]\s]+\]:|#{1,6}(?:\s|$)|>|[-*+]\s|\d{1,9}[.)]\s|`{3,}|~{3,}|(?:[-*_][ \t]*){3,}$)/;

// definitionBlock finds the lines of label's first definition: its own line and the lines that
// continue it: indented by 4 spaces or a tab, maybe after blank lines (review #6), or, right
// after it, any line that doesn't start a block of its own, which Markdown also reads as the
// same paragraph (a lazy continuation, review of 2026-12-14, #9).
function definitionBlock(lines: Line[], label: string): {start: number, end: number} | null {
  const start = lines.findIndex((line) => {
    const m = line.inCode ? null : DEFINITION_RE.exec(line.text);
    return m?.[1] === label;
  });
  if (start < 0) return null;
  let end = start + 1;
  let sawBlank = false;
  for (let j = start + 1; j < lines.length; j++) {
    const t = lines[j].text;
    if (t.trim() === '') {
      sawBlank = true;
    } else if (/^(?: {4}|\t)/.test(t) || (!sawBlank && !BLOCK_START_RE.test(t))) {
      end = j + 1;
      sawBlank = false;
    } else {
      break;
    }
  }
  return {start, end};
}

// footnoteDefinitionText returns the whole text of label's definition, its continuation lines
// joined to its first line, or undefined.
export function footnoteDefinitionText(markdown: string, label: string): string | undefined {
  const {lines} = markdownLines(markdown);
  const block = definitionBlock(lines, label);
  if (!block) return undefined;
  const first = DEFINITION_RE.exec(lines[block.start].text)[2];
  return [first, ...lines.slice(block.start + 1, block.end).map((l) => l.text)]
    .map((t) => t.trim()).filter(Boolean).join(' ');
}

// countReferencesBefore counts the uses of "[^label]" in text, which ends where a use starts:
// that use's index among the label's uses (definitions are not uses).
export function countReferencesBefore(text: string, label: string): number {
  let n = 0;
  for (const line of markdownLines(text).lines) {
    if (line.inCode || DEFINITION_RE.test(line.text)) continue;
    n += referenceMatches(line.text).filter((m) => m.label === label).length;
  }
  return n;
}

// removeFootnoteReference removes the use of "[^label]" at the given index (#158, Edit citation
// [n] → Remove) and, when the source has no other use left, its definition.
export function removeFootnoteReference(markdown: string, label: string, index: number): string {
  const {lines} = markdownLines(markdown);
  const out = lines.map((l) => l.text);
  let n = 0;
  let left = 0;
  for (const [li, line] of lines.entries()) {
    if (line.inCode) continue;
    const def = DEFINITION_RE.exec(line.text);
    if (def) {
      // another source's definition citing this one ("[^2]: See also [^1].") keeps it, though
      // its uses there are not the body's uses the index counts (review of 2026-12-14, #8)
      if (def[1] !== label) left += referenceMatches(def[2]).filter((m) => m.label === label).length;
      continue;
    }
    for (const m of referenceMatches(line.text)) {
      if (m.label !== label) continue;
      if (n === index) {
        out[li] = out[li].slice(0, m.start) + out[li].slice(m.end);
      } else {
        left++;
      }
      n++;
    }
  }
  if (left > 0) return out.join('\n');
  // the last use is gone: drop the definition with its continuation lines and, when it ended
  // the document, the blank lines it leaves there (only then: review of 2026-12-14, #10)
  const block = definitionBlock(lines, label);
  if (!block) return out.join('\n');
  const atEnd = lines.slice(block.end).every((l) => l.text.trim() === '');
  out.splice(block.start, block.end - block.start);
  const result = out.join('\n');
  return atEnd ? result.replace(/\n{2,}$/, '\n') : result;
}

// referenceAt finds the "[^label]" of a line that covers offset: a use, so not on a definition
// line ("See[^1]: details." is a use, CI review #17), and not escaped or in code.
export function referenceAt(line: string, offset: number): {label: string, start: number, end: number} | null {
  if (DEFINITION_RE.test(line)) return null;
  return referenceMatches(line).find((m) => offset >= m.start && offset <= m.end) ?? null;
}

// plainCitationSummary turns a citation's Markdown into the short text the reuse lists show:
// its title and publisher, e.g. '"Luna 2", NASA–NSSDC'.
export function plainCitationSummary(markdown: string): {title: string, publisher: string} {
  const unescape = (s: string) => s.replace(/\\(.)/g, '$1');
  // the title is quoted, and the quote ends before its link or the sentence's period
  const quoted = /"(.+?)"(?=\]\(|\.)/.exec(markdown);
  const italic = /(?<![\\*])\*([^*]+)\*(?!\*)/.exec(markdown);
  let title = quoted ? `"${unescape(quoted[1])}"` : '';
  let publisher = italic ? unescape(italic[1]) : '';
  if (!title && italic) {
    // a book: the italic text is its title
    title = unescape(italic[1]);
    publisher = '';
  }
  if (!title) {
    // drop the unescaped emphasis and autolink markers, then the escapes
    title = unescape(markdown.replace(/\[([^\]]*)\]\([^)]*\)/g, '$1').replace(/(?<!\\)[*_<>]/g, '')).trim();
    if (title.length > 80) title = `${title.slice(0, 79)}…`;
  }
  return {title, publisher};
}
