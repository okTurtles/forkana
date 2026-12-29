import {parseSourceRange, sourceRangeAttr} from './moderation-passage.ts';

/* The owner's Needs a source markers (#545, Figma Flagged passage (owner) 8159:4172): the
   server renders one per flagged claim, hidden (custom/templates/shared/repo/
   source_requests.tmpl), with the data-source-range of its block; each is put on that block
   of the article, which then shows as flagged. A block flagged twice gets one marker. A list
   item or a table cell takes the marker inside it; any other block is wrapped, since a table,
   a code block or a quote can't hold it. Returns how many blocks were marked. */
export function placeSourceFlags(root: ParentNode): number {
  const store = root.querySelector<HTMLElement>('[data-role="article-source-flags"]');
  const content = root.querySelector<HTMLElement>('.article-content');
  if (!store || !content) return 0;
  let placed = 0;
  for (const flag of store.querySelectorAll<HTMLElement>('[data-source-flag]')) {
    const range = flag.getAttribute('data-source-flag');
    // a range is digits: it can go in the selector as it is
    if (!parseSourceRange(range)) continue;
    const block = content.querySelector<HTMLElement>(`[${sourceRangeAttr}="${range}"]`);
    if (!block || block.closest('.article-source-flagged')) continue;
    if (block.matches('li, td, th')) {
      block.classList.add('article-source-flagged');
      block.prepend(flag);
    } else {
      const box = document.createElement('div');
      box.className = 'article-source-flagged';
      block.before(box);
      box.append(flag, block);
    }
    placed++;
  }
  return placed;
}
