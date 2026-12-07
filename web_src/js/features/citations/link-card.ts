// The cards of an internal link in the article editor (#158, "Edit link and create subject
// cards" of Figma 7017:69710): with the caret in a link to a Forkana subject, "Link card"
// (7017:83511) shows where it goes, with Change, Remove link and Copy; when the subject does
// not exist yet, "Missing subject card" (7017:83525) says so, with Change and Create subject.

import {citationText} from './i18n.ts';
import {currentView, focusEditor, type ToolsEditor} from './editor-ops.ts';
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
// the destination may hold balanced parentheses ("Mercury (planet)").
export function markdownLinkAt(line: string, offset: number): {start: number, end: number, label: string, url: string} | null {
  for (let i = line.indexOf('](subject/'); i >= 0; i = line.indexOf('](subject/', i + 1)) {
    // the label's "[": the closest one before, not escaped
    let open = -1;
    for (let j = i - 1; j >= 0; j--) {
      if (line[j] === '[' && line[j - 1] !== '\\') {
        open = j;
        break;
      }
      if (line[j] === ']' && line[j - 1] !== '\\') break;
    }
    if (open < 0) continue;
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
  if (from !== to || $from.parent.type.spec.code) return null;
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

function absoluteURL(url: string): string {
  return `${window.location.origin}${window.config.appSubUrl}/${url}`;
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
  return html`<button type="button" class="citation-card-button${primary ? ' is-primary' : ''}" data-action="${action}">${text}</button>`;
}

async function showCard(editor: ToolsEditor, link: InternalLink): Promise<void> {
  const key = `${link.from}:${link.url}`;
  if (card && cardKey === key) return;
  const seq = ++cardSeq;
  const exists = await subjectExists(link.subject);
  if (seq !== cardSeq) return;
  // the caret may have left the link while the subject was looked up
  const now = internalLinkAtCaret(editor);
  if (!now || now.url !== link.url) return;
  // another tool's popover or dialog is open: leave it
  if (document.querySelector('.citation-subject-search, .citation-link-url, .citation-dialog-backdrop')) return;

  // "forkana.org/subject/Apollo 11/Tom66", as written
  const shown = `${window.location.host}${window.config.appSubUrl}/${decode(link.url)}`;
  const el = createElementFromHTML(exists ? html`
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
    openSubjectLinkToolForRange(editor, link.from, link.to, link.label, link.subject);
  });
  el.querySelector('[data-action="remove"]')?.addEventListener('click', () => {
    closeCard();
    removeLink(editor, link);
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
  editor.on('changeMode', () => closeCard());
}
