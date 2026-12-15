// The cards of an internal link in the article editor (#158, "Edit link and create subject
// cards" of Figma 7017:69710): with the caret in a link to a Forkana subject, "Link card"
// (7017:83511) shows where it goes, with Change, Remove link and Copy; when the subject does
// not exist yet, "Missing subject card" (7017:83525) says so, with Change and Create subject.

import {citationText} from './i18n.ts';
import {currentView, focusEditor, isInCode, type ToolsEditor} from './editor-ops.ts';
import {openPopover, type Popover} from './popover.ts';
import {openSubjectLinkToolForRange, subjectExists} from './subject-link-tool.ts';
import {svg} from '../../svg.ts';
import {createElementFromHTML} from '../../utils/dom.ts';
import {html, htmlRaw} from '../../utils/html.ts';

export type InternalLink = {
  from: number, // the link's range in the document of the current mode
  to: number,
  label: string,
  url: string, // "subject/Apollo 11/Tom66#crew"
  subject: string,
  owner: string,
};

function decode(s: string): string {
  try {
    return decodeURIComponent(s);
  } catch {
    return s;
  }
}

// parseSubjectURL reads the subject and owner of "subject/Name/owner#frag".
export function parseSubjectURL(url: string): {subject: string, owner: string} | null {
  const m = /^subject\/([^#?]*)/.exec(url);
  if (!m) return null;
  const [subject, owner = ''] = m[1].split('/').map(decode);
  return subject ? {subject, owner} : null;
}

// markdownLinkAt finds the "[label](subject/…)" of a Source editor line that covers offset;
// the destination may hold balanced parentheses ("Mercury (planet)"). A label holding brackets
// ("[Apollo [11]](…)") is not found: its card is not shown.
export function markdownLinkAt(line: string, offset: number): {start: number, end: number, label: string, url: string} | null {
  // a character is escaped by an odd run of backslashes before it ("\\[" is a real "[")
  const escaped = (j: number) => {
    let n = 0;
    for (let b = j - 1; b >= 0 && line[b] === '\\'; b--) n++;
    return n % 2 === 1;
  };
  for (let i = line.indexOf('](subject/'); i >= 0; i = line.indexOf('](subject/', i + 1)) {
    if (escaped(i)) continue;
    // the label's "[": the closest one before, not escaped
    let open = -1;
    for (let j = i - 1; j >= 0; j--) {
      if (line[j] === '[' && !escaped(j)) {
        open = j;
        break;
      }
      if (line[j] === ']' && !escaped(j)) break;
    }
    // an image ("![alt](subject/X)") is no link: Remove link would leave "!alt" (review of
    // 2026-12-14, #14)
    if (open < 0 || (line[open - 1] === '!' && !escaped(open - 1))) continue;
    let depth = 1;
    let k = i + 2;
    for (; k < line.length && depth > 0; k++) {
      if (line[k] === '(') depth++;
      if (line[k] === ')') depth--;
    }
    if (depth !== 0) continue;
    const end = k;
    if (offset > open && offset < end) {
      return {start: open, end, label: line.slice(open + 1, i), url: line.slice(i + 2, end - 1)};
    }
  }
  return null;
}

// internalLinkAtCaret returns the internal link the caret is in, if any.
export function internalLinkAtCaret(editor: ToolsEditor): InternalLink | null {
  const view = currentView(editor);
  const {from, to, $from} = view.state.selection;
  // (in the Source editor a fenced code block is lines of text: isInCode knows it, review #28)
  if (from !== to || isInCode(editor, from)) return null;
  if (editor.isMarkdownMode()) {
    const line = $from.parent.textContent as string;
    const link = markdownLinkAt(line, $from.parentOffset);
    const target = link && parseSubjectURL(link.url);
    if (!link || !target) return null;
    const start = from - $from.parentOffset;
    return {from: start + link.start, to: start + link.end, label: link.label, url: link.url, ...target};
  }
  const linkType = view.state.schema.marks.link;
  const parent = $from.parent;
  const markAt = (node: any) => node?.marks?.find((m: any) => m.type === linkType);
  const mark = markAt($from.nodeAfter) ?? markAt($from.nodeBefore);
  const url: string = mark?.attrs.linkUrl ?? '';
  const target = parseSubjectURL(url);
  if (!mark || !target) return null;
  // the runs of text carrying this mark; the link is the one around the caret
  const base = from - $from.parentOffset;
  const runs: Array<[number, number]> = [];
  let childFrom = base;
  for (let i = 0; i < parent.childCount; i++) {
    const child = parent.child(i);
    if (child.marks.some((m: any) => m.eq(mark))) {
      const last = runs.at(-1);
      if (last && last[1] === childFrom) last[1] = childFrom + child.nodeSize;
      else runs.push([childFrom, childFrom + child.nodeSize]);
    }
    childFrom += child.nodeSize;
  }
  const run = runs.find(([a, b]) => a <= from && from <= b);
  if (!run) return null;
  return {from: run[0], to: run[1], label: view.state.doc.textBetween(run[0], run[1]), url, ...target};
}

let card: Popover | null = null;
let cardKey = '';
let cardSeq = 0;

function closeCard(): void {
  card?.close();
  card = null;
  cardKey = '';
}

// absoluteURL is the address of a link's destination as it can be pasted: each path segment
// encoded ("Nobody wrote this" → "Nobody%20wrote%20this"), the fragment kept (review #27)
export function absoluteURL(url: string): string {
  const hash = url.indexOf('#');
  const path = hash >= 0 ? url.slice(0, hash) : url;
  const fragment = hash >= 0 ? url.slice(hash) : '';
  const encoded = path.split('/').map((s) => encodeURIComponent(decode(s))).join('/');
  return `${window.location.origin}${window.config.appSubUrl}/${encoded}${fragment}`;
}

function removeLink(editor: ToolsEditor, link: InternalLink): void {
  const view = currentView(editor);
  if (editor.isMarkdownMode()) {
    view.dispatch(view.state.tr.insertText(link.label, link.from, link.to));
  } else {
    view.dispatch(view.state.tr.removeMark(link.from, link.to, view.state.schema.marks.link));
  }
  focusEditor(editor);
}

function cardButton(action: string, text: string, primary = false): string {
  return html`<button type="button" class="citation-button ${primary ? 'citation-button-primary' : 'citation-button-secondary'}" data-action="${action}">${text}</button>`;
}

// the key of a card: typing in the link changes its range or label, and so the card (review #5)
const linkKey = (link: InternalLink) => `${link.from}:${link.to}:${link.url}:${link.label}`;

async function showCard(editor: ToolsEditor, found: InternalLink): Promise<void> {
  if (card && cardKey === linkKey(found)) return;
  const seq = ++cardSeq;
  const exists = await subjectExists(found.subject);
  if (seq !== cardSeq) return;
  // the caret may have left the link, or the text changed, while the subject was looked up:
  // use the link as it is now
  const link = internalLinkAtCaret(editor);
  if (!link || link.url !== found.url) return;
  const key = linkKey(link);
  // the link as the buttons find it when clicked, if it is still the card's
  const current = () => {
    const l = internalLinkAtCaret(editor);
    return l && l.url === link.url ? l : null;
  };
  // another tool's popover or dialog is open: leave it
  if (document.querySelector('.citation-subject-search, .citation-link-url, .citation-dialog-backdrop')) return;

  // "forkana.org/subject/Apollo 11/Tom66", as written
  const shown = `${window.location.host}${window.config.appSubUrl}/${decode(link.url)}`;
  // only a subject the server says is missing gets the missing card: when it could not say
  // (signed out, a failed request), the link card, without "Create subject" (review of
  // 2026-12-14, #6)
  const el = createElementFromHTML(exists !== false ? html`
    <div class="citation-link-card" data-role="link-card" aria-label="${link.label}">
      <div class="citation-link-card-url">${htmlRaw(svg('forkana-atom', 16))}<span>${shown}</span></div>
      <div class="citation-link-card-actions">
        ${htmlRaw(cardButton('change', citationText('change')))}
        ${htmlRaw(cardButton('remove', citationText('remove_link')))}
        ${htmlRaw(cardButton('copy', citationText('copy')))}
      </div>
    </div>
  ` : html`
    <div class="citation-link-card is-missing" data-role="missing-subject-card" aria-label="${link.label}">
      <div class="citation-link-card-title">${citationText('missing_subject', link.subject)}</div>
      <div class="citation-link-card-text">${citationText('missing_subject_desc')}</div>
      <div class="citation-link-card-actions">
        ${htmlRaw(cardButton('change', citationText('change')))}
        ${htmlRaw(cardButton('create', citationText('create_subject'), true))}
      </div>
    </div>
  `);
  const view = currentView(editor);
  let rect: DOMRect;
  try {
    const start = view.coordsAtPos(link.from);
    const end = view.coordsAtPos(link.to);
    rect = new DOMRect(start.left, start.top, Math.max(1, end.right - start.left), Math.max(start.bottom, end.bottom) - start.top);
  } catch {
    rect = view.dom.getBoundingClientRect();
  }
  closeCard();
  card = openPopover(el, rect, () => {
    card = null;
    cardKey = '';
  });
  cardKey = key;
  // the card's buttons must not take the caret out of the document
  for (const b of el.querySelectorAll('button')) b.addEventListener('mousedown', (e) => e.preventDefault());
  el.querySelector('[data-action="change"]').addEventListener('click', () => {
    closeCard();
    const l = current();
    // the Source editor's label is Markdown: insertLink escapes it again (CI review #4)
    if (l) openSubjectLinkToolForRange(editor, l.from, l.to, editor.isMarkdownMode() ? l.label.replace(/\\(.)/g, '$1') : l.label, l.subject);
  });
  el.querySelector('[data-action="remove"]')?.addEventListener('click', () => {
    closeCard();
    const l = current();
    if (l) removeLink(editor, l);
  });
  const copyButton = el.querySelector<HTMLButtonElement>('[data-action="copy"]');
  copyButton?.addEventListener('click', async () => {
    const button = copyButton;
    try {
      await navigator.clipboard.writeText(absoluteURL(link.url));
      button.textContent = citationText('copied');
    } catch {
      // no clipboard: the address is on the card
    }
  });
  el.querySelector('[data-action="create"]')?.addEventListener('click', () => {
    closeCard();
    window.open(`${window.config.appSubUrl}/repo/create?subject=${encodeURIComponent(link.subject)}`, '_blank', 'noopener');
  });
}

// installLinkCards shows the card of the link the caret is in, after a click or a key.
export function installLinkCards(editor: ToolsEditor, container: HTMLElement): void {
  const check = () => setTimeout(() => {
    const view = currentView(editor);
    if (!view.hasFocus()) return;
    const link = internalLinkAtCaret(editor);
    if (link) {
      showCard(editor, link);
    } else if (card) {
      cardSeq++;
      closeCard();
    }
  }, 0);
  container.addEventListener('mouseup', check);
  container.addEventListener('keyup', (e) => {
    if (e.key !== 'Escape') check();
  });
  editor.on('changeMode', () => {
    cardSeq++; // a lookup in flight belongs to the other mode's document
    closeCard();
  });
}
