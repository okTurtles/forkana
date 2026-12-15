// The article editor's toolbar. Its buttons are those of figma "Article view / Logged out -
// Edit" (7368:264887, _Markdown toolbar 7368:265005): heading, bold, italic | quote, code,
// link | bulleted, numbered and task lists | a fourth group, which in the figma is mention,
// cross-reference and saved replies with a dropdown. An article has no mentions or saved
// replies, so that group holds the figma's 40px reply-and-dropdown button, as a menu with the
// editor's code block, image and table, which the figma's toolbar has no room for.
// The link button links to a Forkana subject (tooltip "Insert internal link ([[)") or, given
// an address, to it. The Cite button follows it (#158, Nov 26 toolbar: "Insert external
// citation", Ctrl ⇧ K) and opens the citation dialog.

import {citationText} from './i18n.ts';
import {installSubjectLinkTool, openSubjectLinkTool} from './subject-link-tool.ts';
import {installCitationEditing, openCiteTool} from './cite-tool.ts';
import {installLinkCards} from './link-card.ts';
import type {ToolsEditor} from './editor-ops.ts';
import {svg, type SvgName} from '../../svg.ts';
import {html} from '../../utils/html.ts';

type ToolbarButton = {name: string, tooltip: string, el: HTMLButtonElement, popup?: {body: HTMLElement, className: string}};

function toolbarButton(name: string, tooltip: string, icon: string): ToolbarButton {
  const el = document.createElement('button');
  el.type = 'button';
  el.className = `toastui-editor-toolbar-icons forkana-toolbar-icon ${name}`;
  el.setAttribute('aria-label', tooltip);
  el.innerHTML = icon;
  return {name, tooltip, el};
}

type MoreMenu = ToolbarButton & {items: Record<'codeblock' | 'image' | 'table', HTMLButtonElement>};

// The 40px button with the reply icon and a dropdown triangle (Button: Icon 24px
// I7368:265009;1597:117 with "Action: Dropdown"), and the menu Toast UI shows under it.
function moreMenu(): MoreMenu {
  const button = toolbarButton('forkana-more', citationText('tool_more'), `${svg('octicon-reply', 16)}${svg('octicon-triangle-down', 16)}`);
  button.el.setAttribute('aria-haspopup', 'menu');
  const body = document.createElement('div');
  body.className = 'forkana-more-menu';
  body.setAttribute('role', 'menu');
  const item = (key: string, icon: SvgName) => {
    const el = document.createElement('button');
    el.type = 'button';
    el.className = 'forkana-more-item';
    el.setAttribute('role', 'menuitem');
    el.innerHTML = `${svg(icon, 16)}<span></span>`;
    el.querySelector('span').textContent = citationText(key);
    body.append(el);
    return el;
  };
  const items = {
    codeblock: item('tool_more_code_block', 'octicon-file-code'),
    image: item('tool_more_image', 'octicon-image'),
    table: item('tool_more_table', 'octicon-table'),
  };
  return {...button, popup: {body, className: 'forkana-more-popup'}, items};
}

// The Cite button's quote icon (#158, "Icon 4" 7017:80846 of the Nov 26 toolbar): a 28×24
// button with two closing-quote marks, each 6.6×14 at x 5.9 and 15.5, y 5, #59636e. (The cache
// holds no path for them: they are drawn here at those sizes and places.)
const quoteIcon = html`<svg class="svg forkana-quote-icon" viewBox="0 0 28 24" width="28" height="24" aria-hidden="true" fill="currentColor"><path d="M7.9 5h2.6a2 2 0 0 1 2 2v5c0 3.6-1.5 6.1-4.8 7l-.6-1.4c1.9-.8 2.8-2.2 2.9-4.1H7.9a2 2 0 0 1-2-2V7a2 2 0 0 1 2-2Z"/><path d="M17.5 5h2.6a2 2 0 0 1 2 2v5c0 3.6-1.5 6.1-4.8 7l-.6-1.4c1.9-.8 2.8-2.2 2.9-4.1h-2.1a2 2 0 0 1-2-2V7a2 2 0 0 1 2-2Z"/></svg>`;

// articleToolbarItems returns the article editor's toolbar (see the top of this file): the
// first three groups of the default toolbar, its link button being the internal link and the
// Cite button following it (#158: Frame 758532240 7017:80844, quote, code, link, then the
// quote-mark icon), and the menu as the fourth group, in place of the default's code block,
// image and table, which the menu holds.
export function articleToolbarItems(defaultItems: string[][]): {items: Array<Array<string | ToolbarButton>>, link: ToolbarButton, cite: ToolbarButton, more: MoreMenu} {
  // tooltips "Insert internal link ([[)" (Tooltip 7017:81221) and "Insert external citation"
  // (Tooltip 7017:83506) with its shortcut (note 7017:83481)
  const link = toolbarButton('forkana-subject-link', citationText('tool_link'), svg('octicon-link', 16));
  const shortcut = /Mac|iPhone|iPad/.test(navigator.userAgent) ? '⌘⇧K' : 'Ctrl+Shift+K';
  const cite = toolbarButton('forkana-cite', `${citationText('tool_cite')} (${shortcut})`, quoteIcon);
  const more = moreMenu();
  const items: Array<Array<string | ToolbarButton>> = defaultItems.slice(0, 3).map((group) => group.flatMap((item): Array<string | ToolbarButton> => (item === 'link' ? [link, cite] : [item])));
  items.push([more]);
  return {items, link, cite, more};
}

type ArticleToolsEditor = ToolsEditor & {
  exec(name: string, payload?: Record<string, unknown>): void,
  eventEmitter: {emit(event: string, ...args: any[]): void},
};

export function installArticleTools(editor: ArticleToolsEditor, container: HTMLElement, buttons: {link: ToolbarButton, cite: ToolbarButton, more: MoreMenu}): void {
  // a toolbar click must not take the caret out of the document
  for (const b of [buttons.link, buttons.cite, buttons.more]) b.el.addEventListener('mousedown', (e) => e.preventDefault());
  buttons.link.el.addEventListener('click', () => openSubjectLinkTool(editor));
  buttons.cite.el.addEventListener('click', () => openCiteTool(editor));
  container.addEventListener('keydown', (e) => {
    if ((e.ctrlKey || e.metaKey) && e.shiftKey && e.code === 'KeyK') {
      e.preventDefault();
      e.stopPropagation();
      openCiteTool(editor);
    }
  }, true);
  installSubjectLinkTool(editor, container);
  installCitationEditing(editor, container);
  installLinkCards(editor, container);

  // The menu's items: Toast UI's own commands. The image is uploaded through the editor's
  // image hook, as a pasted or dropped one is.
  const {items} = buttons.more;
  const closeMenu = () => editor.eventEmitter.emit('closePopup');
  for (const el of Object.values(items)) el.addEventListener('mousedown', (e) => e.preventDefault());
  items.codeblock.addEventListener('click', () => {
    closeMenu();
    editor.exec('codeBlock');
  });
  items.table.addEventListener('click', () => {
    closeMenu();
    editor.exec('addTable', {rowCount: 3, columnCount: 2, data: []});
  });
  const fileInput = document.createElement('input');
  fileInput.type = 'file';
  fileInput.accept = 'image/*';
  fileInput.hidden = true;
  container.append(fileInput);
  items.image.addEventListener('click', () => {
    closeMenu();
    fileInput.value = '';
    fileInput.click();
  });
  fileInput.addEventListener('change', () => {
    const file = fileInput.files?.[0];
    if (!file) return;
    editor.eventEmitter.emit('addImageBlobHook', file, (imageUrl: string, altText?: string) => {
      editor.exec('addImage', {imageUrl, altText: altText || file.name || 'image'});
    }, 'ui');
  });
}
