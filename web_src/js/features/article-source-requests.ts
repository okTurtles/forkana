import {parseSourceRange, sourceRangeAttr} from './moderation-passage.ts';

/* The owner's Needs a source markers (#545, Figma Flagged passage (owner) 8159:4172): the
   server renders one per flagged claim, hidden (custom/templates/shared/repo/
   source_requests.tmpl), with the data-source-range of its block; each is put on that block
   of the article, which then shows as flagged. A block flagged twice gets one marker. A list
   item takes the marker inside it; any other block (a paragraph, a heading, a whole table, a
   code block, a quote: a table cell never has a range) is wrapped, since some can't hold it. A claim whose block isn't on the page is shown in
   the note card's list instead (its hidden [data-source-claim] item), so every claim not
   sourced yet is visible somewhere. Returns how many blocks were marked. */
export function placeSourceFlags(root: ParentNode): number {
  const store = root.querySelector<HTMLElement>('[data-role="article-source-flags"]');
  const content = root.querySelector<HTMLElement>('.article-content');
  if (!store || !content) return 0;
  let placed = 0;
  for (const flag of store.querySelectorAll<HTMLElement>('[data-source-flag]')) {
    const range = flag.getAttribute('data-source-flag');
    // a range is digits: it can go in the selector as it is
    const block = parseSourceRange(range) ? content.querySelector<HTMLElement>(`[${sourceRangeAttr}="${range}"]`) : null;
    if (!block) {
      showInCard(root, range);
      continue;
    }
    // the same block, flagged by another claim (not an ancestor: a nested list item has its own)
    if (block.classList.contains('article-source-flagged') || block.parentElement?.classList.contains('article-source-flagged')) continue;
    if (block.matches('li')) {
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

// shows the note card's items of a claim that couldn't be marked, and their list
function showInCard(root: ParentNode, range: string) {
  for (const item of root.querySelectorAll<HTMLElement>('[data-source-claim]')) {
    if (item.getAttribute('data-source-claim') !== range) continue;
    item.hidden = false;
    item.setAttribute('data-role', 'article-source-claim');
    const list = item.closest<HTMLElement>('.article-source-claims');
    if (list) list.hidden = false;
  }
}
