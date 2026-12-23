/* Moderation passage anchors. A report anchors to one block of the rendered article: the
   renderer gives each block it can map a data-source-range="start-end" attribute
   (RenderOptions.SourceRanges, modules/markup/markdown/source_range.go). The case page's
   "Show current article" marks the reported blocks by it (moderation-case.ts).

   The values are byte offsets into the README; the DOM's text is UTF-16, so offsets must
   never be computed from it. Only the attribute is ever read, and its value compared as it
   is. */

export const sourceRangeAttr = 'data-source-range';

const reRange = /^(0|[1-9]\d{0,9})-([1-9]\d{0,9})$/;

// parseSourceRange returns the offsets of a "start-end" value, or null. It is only used to
// check a value: the value itself is what is compared.
export function parseSourceRange(value: string | null): {start: number, end: number} | null {
  const m = reRange.exec(value ?? '');
  if (!m) return null;
  const start = Number(m[1]), end = Number(m[2]);
  return start < end ? {start, end} : null;
}
