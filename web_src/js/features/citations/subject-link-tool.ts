// The internal-link tool of the article editor (issue #399; the Nov 26 design of #158, Figma
// "Citations and references" 7017:69710: "Subject search" 7017:81034, "Subject search – from
// toolbar" 7017:81406/81407, "Subject article submenu" 7017:81035, "Section popover"
// 7017:81405/81589, "Link popover – URL detected" of #399 6597:45396).
//
// Two ways open the same list where the writer is typing:
//   - typing "[[" (Wikipedia's syntax): what follows is the search ("[[Apol"), no search box;
//   - the toolbar's link button: a search box on top, holding the selected text if any (which
//     becomes the link's label), empty otherwise, with the subjects linked recently.
// Enter (or a click) links the whole subject; → (or hovering the arrow) opens the subject's
// articles beside the list: its first row still links the whole subject, the others one
// author's article (subject/Apollo 11/Tom66), and → on one lists its sections. Typing works
// too, as in Obsidian: "[[Apollo 11/" lists the articles, "[[Apollo 11/Tom66#" the sections,
// and the link reads "Apollo 11 › Crew" (subject/Apollo 11/Tom66#crew). "Link "…" as a new
// subject" links a subject nobody created yet (a red link). Esc closes everything and leaves
// the text unlinked. A web address typed or pasted is an outside source: the tool offers to
// cite it, or to insert it as a plain link; another page of this instance is a plain link.

import {citationText} from './i18n.ts';
import {caretRect, currentView, focusEditor, insertLink, isInCode, textBefore, textBeforeCaretInBlock, type ToolsEditor} from './editor-ops.ts';
import {closePopover, isPhoneLayout, openPopover, type Popover} from './popover.ts';
import {footnoteDefinitions, nextFootnoteLabel, referenceNumberAt} from './footnote-markdown.ts';
import {parseHttpURL} from './citation-format.ts';
import {openCiteTool} from './cite-tool.ts';
import {GET} from '../../modules/fetch.ts';
import {svg} from '../../svg.ts';
import {createElementFromHTML} from '../../utils/dom.ts';
import {html, htmlRaw} from '../../utils/html.ts';

type SubjectResult = {name: string, articles: number | null};
type ArticleInfo = {owner: string, updated?: number, sources?: number};
type Heading = {level: number, text: string, anchor: string};
type Row =
  | {kind: 'subject', subject: SubjectResult} |
  {kind: 'new', name: string} |
  {kind: 'whole', subject: string} | // the whole subject, first row of its articles
  {kind: 'author', subject: string, article: ArticleInfo} |
  {kind: 'more', subject: string, total: number} | // "See all N articles"
  {kind: 'section', subject: string, owner: string, heading: Heading | null} | // null: the top
  {kind: 'page', url: string, path: string}; // another page of this instance

// the list beside the main one: a subject's articles, or an article's sections
type Side = {
  kind: 'articles' | 'sections',
  subject: string,
  owner: string,
  rows: Row[],
  active: number,
  all: boolean, // every article, not only the first ones
  loading: boolean, // its rows are being fetched
  signedOut: boolean, // the server answers these lists to signed-in writers only
  el: HTMLElement,
};

type Session = {
  editor: ToolsEditor,
  // "brackets": the query is the text typed after "[[" at `start`; "field": the query is in
  // the popover's search field and the link replaces [from, to)
  mode: 'brackets' | 'field',
  start: number,
  from: number,
  to: number,
  label: string, // the selected text a "field" session links, "" otherwise
  query: string,
  rows: Row[],
  active: number,
  heading: string, // the list's heading, "" for none
  hints: 'subjects' | 'insert' | 'sections',
  side: Side | null,
  focus: 'main' | 'side',
  popover: Popover | null,
  searchSeq: number,
  // a phone turned the "[[" session into a field session: Esc drops the "[[" too
  fromBrackets?: boolean,
  // a web address in the query is offered as a citation: it was pasted, Enter was pressed,
  // or it is the selected text (not while the writer is still typing it)
  urlReady?: boolean,
};

let session: Session | null = null;

const BRACKETS_RE = /\[\[([^[\]\n]{0,160})$/;
// the side list shows this many articles until "See all"
const ARTICLES_SHOWN = 3;

let searchTimer: ReturnType<typeof setTimeout>;
let listSeq = 0;

function endSession(): void {
  clearTimeout(searchTimer);
  const s = session;
  session = null;
  s?.side?.el.remove();
  if (s?.popover) s.popover.close();
  if (s) setComboboxState(s, false);
}

// the characters subject titles may not contain (modules/subjecttitle)
const FORBIDDEN_TITLE_CHARS = /[#<>[\]|{}]/;

// subjectLinkURL is the link destination of a subject (and author): the subject name as
// written, spaces included (the article format of issue #399), with only the characters that
// would break the link or the path escaped.
export function subjectLinkURL(subject: string, owner?: string): string {
  let name = subject.replaceAll('%', '%25').replaceAll('/', '%2F').replaceAll('#', '%23').replaceAll('?', '%3F').replace(/[\n\\]/g, encodeURIComponent);
  // a quoted word at the end would be read as the link's title
  name = name.replaceAll('"', '%22').replace(/'$/, '%27');
  let depth = 0;
  let balanced = true;
  for (const c of name) {
    if (c === '(') depth++;
    if (c === ')' && --depth < 0) balanced = false;
  }
  if (!balanced || depth !== 0) name = name.replaceAll('(', '%28').replaceAll(')', '%29');
  return owner ? `subject/${name}/${encodeURIComponent(owner)}` : `subject/${name}`;
}

// internalSubjectOfURL returns the subject (and author) a URL of this instance points to.
export function internalSubjectOfURL(raw: string): {subject: string, owner: string} | null {
  const u = parseHttpURL(raw);
  if (!u || u.origin !== window.location.origin) return null;
  const prefix = `${window.config.appSubUrl}/subject/`;
  if (!u.pathname.startsWith(prefix)) return null;
  const [subject, owner] = u.pathname.slice(prefix.length).split('/').map((s) => {
    try {
      return decodeURIComponent(s);
    } catch {
      return s;
    }
  });
  return subject ? {subject, owner: owner ?? ''} : null;
}

// ---------- the subjects linked recently (Heading "Recently linked", 7017:81407) ----------

const RECENT_KEY = 'forkana-recent-subject-links';
// how many the list shows and keeps: three rows (7017:81407)
const RECENT_SHOWN = 3;

// The names only: an article count kept from the day the subject was linked would go stale,
// "no articles yet" blocking → on a subject that has some now (review of 2026-12-14, #19).
// The rows show no count; → asks the server.
function recentSubjects(): SubjectResult[] {
  try {
    const list = JSON.parse(localStorage.getItem(RECENT_KEY) ?? '[]');
    if (!Array.isArray(list)) return [];
    return list.filter((r) => typeof r?.name === 'string').slice(0, RECENT_SHOWN).map((r): SubjectResult => ({name: r.name, articles: null}));
  } catch {
    return [];
  }
}

function rememberSubject(subject: SubjectResult): void {
  try {
    const names = [subject.name, ...recentSubjects().map((r) => r.name).filter((n) => n !== subject.name)].slice(0, RECENT_SHOWN);
    localStorage.setItem(RECENT_KEY, JSON.stringify(names.map((name) => ({name}))));
  } catch {
    // no storage: nothing to remember
  }
}

// ---------- what the server says about a subject's articles ----------

// How an answer about a subject's articles came: 'ok' (the subject may still be unknown, with
// subject ""), 'signed-out' (the server answers these to signed-in writers only, with a 401: a
// signed-out reader can open the logged-out Edit tab), or 'failed' (network, server error).
// Only 'ok' says something about the subject: a failure is not "this subject doesn't exist"
// (review of 2026-12-14, #2 and #6).
type FetchStatus = 'ok' | 'signed-out' | 'failed';
type ArticlesAnswer = {subject: string, articles: ArticleInfo[], status: FetchStatus};
type HeadingsAnswer = {headings: Heading[], status: FetchStatus};

const articlesCache = new Map<string, Promise<ArticlesAnswer>>();
const headingsCache = new Map<string, Promise<HeadingsAnswer>>();

// getJSON fetches an endpoint of the link tools and tells a 401 and a failure apart.
async function getJSON(url: string): Promise<{data: any, status: FetchStatus}> {
  try {
    const resp = await GET(url);
    if (resp.status === 401) return {data: null, status: 'signed-out'};
    if (!resp.ok) return {data: null, status: 'failed'};
    return {data: await resp.json(), status: 'ok'};
  } catch {
    return {data: null, status: 'failed'};
  }
}

// How many source counts a list of articles asks for: none, those of the first articles shown
// ("detail=1"), or those "See all" shows ("detail=all", up to the server's limit). They are git
// reads on the server: only the lists that show them ask for them (review #4, CI review #14).
type ArticlesDetail = '' | 'some' | 'all';

// fetchArticles lists a subject's articles. The cache key keeps the name's case (the server
// looks it up exactly), and only a found subject is kept: a missing one may be created
// meanwhile, or be found under its own case (CI review #7), and a failure may not happen again.
function fetchArticles(subject: string, detail: ArticlesDetail = 'some'): Promise<ArticlesAnswer> {
  const key = JSON.stringify([detail, subject]);
  if (!articlesCache.has(key)) {
    articlesCache.set(key, (async () => {
      const param = detail === 'all' ? 'detail=all&' : detail ? 'detail=1&' : '';
      const {data, status} = await getJSON(`${window.config.appSubUrl}/explore/subjects/articles?${param}subject=${encodeURIComponent(subject)}`);
      const result: ArticlesAnswer = {subject: data?.subject ?? '', articles: data?.articles ?? [], status};
      if (!result.subject) articlesCache.delete(key);
      return result;
    })());
  }
  return articlesCache.get(key);
}

function fetchHeadings(subject: string, owner: string): Promise<HeadingsAnswer> {
  const key = JSON.stringify([subject, owner]);
  if (!headingsCache.has(key)) {
    headingsCache.set(key, (async () => {
      const {data, status} = await getJSON(`${window.config.appSubUrl}/explore/subjects/headings?subject=${encodeURIComponent(subject)}&owner=${encodeURIComponent(owner)}`);
      if (status !== 'ok') headingsCache.delete(key);
      return {headings: data?.headings ?? [], status};
    })());
  }
  return headingsCache.get(key);
}

// subjectExists reports whether a subject has been created (the link card, #158), or null
// when the server could not say: signed out, or the request failed (review of 2026-12-14, #6).
export async function subjectExists(subject: string): Promise<boolean | null> {
  const answer = await fetchArticles(subject, '');
  return answer.status === 'ok' ? answer.subject !== '' : null;
}

// ---------- texts ----------

function articlesText(n: number | null): string {
  if (n === null) return '';
  if (n === 0) return citationText('subject_articles_none');
  return n === 1 ? citationText('subject_articles_one') : citationText('subject_articles', n);
}

// "updated 3 days ago", "updated last month", "updated in 2025"
export function updatedText(unix: number, now = Date.now()): string {
  const seconds = (unix * 1000 - now) / 1000;
  const days = Math.abs(seconds) / 86400;
  if (days >= 365) return citationText('article_updated_in', new Date(unix * 1000).getFullYear());
  const lang = document.documentElement.lang || 'en';
  const rtf = new Intl.RelativeTimeFormat(lang, {numeric: 'auto'});
  let rel: string;
  if (days >= 30) rel = rtf.format(Math.round(seconds / (86400 * 30)), 'month');
  else if (days >= 7) rel = rtf.format(Math.round(seconds / (86400 * 7)), 'week');
  else if (days >= 1) rel = rtf.format(Math.round(seconds / 86400), 'day');
  else if (Math.abs(seconds) >= 3600) rel = rtf.format(Math.round(seconds / 3600), 'hour');
  else rel = rtf.format(Math.round(seconds / 60), 'minute');
  return citationText('article_updated', rel);
}

function articleMeta(a: ArticleInfo): string {
  const updated = a.updated ? updatedText(a.updated) : '';
  if (a.sources === undefined || a.sources === null) return updated;
  const sources = a.sources === 1 ? citationText('source_count_one') : citationText('source_count', a.sources);
  return updated ? citationText('article_meta', sources, updated) : sources;
}

// ---------- choosing a row ----------

// range is what the link replaces: in a "[[" session, the "[[" and the query typed after it,
// wherever the caret is (review #11)
function range(s: Session): {from: number, to: number} {
  if (s.mode === 'field') return {from: s.from, to: s.to};
  return {from: s.start, to: s.start + 2 + s.query.length};
}

// caretLeftBrackets reports whether the caret of a "[[" session is no longer at the end of its
// query (an arrow key, Home, a click): the session is then over.
function caretLeftBrackets(s: Session): boolean {
  if (s.mode !== 'brackets') return false;
  const {from, to} = currentView(s.editor).state.selection;
  return from !== to || from !== s.start + 2 + s.query.length;
}

function chooseRow(s: Session, row: Row): void {
  if (row.kind === 'more') {
    if (s.side) {
      s.side.all = true;
      s.side.rows = s.side.rows.filter((r) => r.kind !== 'more');
      showArticlesSide(s, row.subject, true);
    }
    return;
  }
  const {from, to} = range(s);
  let label: string;
  let url: string;
  if (row.kind === 'page') {
    label = s.label || row.path;
    url = row.url;
  } else if (row.kind === 'author') {
    label = s.label || row.subject;
    url = subjectLinkURL(row.subject, row.article.owner);
  } else if (row.kind === 'section') {
    label = s.label || (row.heading ? `${row.subject} › ${row.heading.text}` : row.subject);
    // a custom heading id is the author's text: encoded, it cannot end the link (review #23)
    url = subjectLinkURL(row.subject, row.owner) + (row.heading ? `#${encodeURIComponent(row.heading.anchor)}` : '');
  } else {
    const name = row.kind === 'subject' ? row.subject.name : row.kind === 'whole' ? row.subject : row.name;
    label = s.label || name;
    url = subjectLinkURL(name);
    if (row.kind === 'subject') rememberSubject(row.subject);
  }
  endSession();
  insertLink(s.editor, from, to, label, url);
}

// setComboboxState puts the combobox attributes on what has the focus while the list is open:
// the search field, or the editor's document in a "[[" session.
function setComboboxState(s: Session, open: boolean): void {
  const field = s.popover?.el.querySelector<HTMLInputElement>('input[type="search"]');
  const owner: HTMLElement = field ?? currentView(s.editor).dom;
  if (!open) {
    for (const attr of ['aria-controls', 'aria-expanded', 'aria-activedescendant', 'aria-autocomplete']) owner.removeAttribute(attr);
    if (!field) owner.removeAttribute('aria-haspopup');
    return;
  }
  const list = s.focus === 'side' && s.side ? s.side.el.querySelector('.citation-subject-results') : s.popover?.el.querySelector('.citation-subject-results');
  owner.setAttribute('aria-controls', list?.id ?? '');
  owner.setAttribute('aria-expanded', 'true');
  owner.setAttribute('aria-autocomplete', 'list');
  if (field) field.setAttribute('role', 'combobox');
  else owner.setAttribute('aria-haspopup', 'listbox');
  const active = list?.querySelector('.citation-subject-row.is-active');
  if (active) owner.setAttribute('aria-activedescendant', active.id);
  else owner.removeAttribute('aria-activedescendant');
}

// ---------- rendering ----------

function hintsHTML(kind: Session['hints'] | 'side'): string {
  const keys = kind === 'subjects' ? ['hint_move', 'hint_link_subject', 'hint_articles'] :
    kind === 'side' ? ['hint_move', 'hint_insert', 'hint_close_left'] :
      ['hint_move', 'hint_insert', 'hint_close_esc'];
  return keys.map((k) => html`<span>${citationText(k)}</span>`).join('');
}

function rowElement(s: Session, row: Row, where: 'main' | 'side'): HTMLElement {
  const atom = svg('forkana-atom', 16, 'citation-subject-icon');
  switch (row.kind) {
    case 'subject': {
      const el = createElementFromHTML(html`
        <div class="citation-subject-row" role="option">
          ${htmlRaw(atom)}
          <span class="citation-subject-text"><span class="citation-subject-name">${row.subject.name}</span><span class="citation-subject-meta">${articlesText(row.subject.articles)}</span></span>
          ${htmlRaw(row.subject.articles !== 0 ? html`<span class="citation-subject-chevron" data-action="articles">${htmlRaw(svg('octicon-chevron-right', 16))}</span>` : '')}
        </div>
      `);
      // "Hover the arrow or press →": the subject's articles open beside the list
      const chevron = el.querySelector<HTMLElement>('[data-action="articles"]');
      if (chevron) {
        const open = (e: Event) => {
          e.stopPropagation();
          if (s.side?.kind === 'articles' && s.side.subject === row.subject.name) return;
          s.active = s.rows.indexOf(row);
          renderRows(s);
          showArticlesSide(s, row.subject.name, false);
        };
        chevron.addEventListener('mouseenter', open);
        chevron.addEventListener('click', open);
      }
      return el;
    }
    case 'whole':
      return createElementFromHTML(html`
        <div class="citation-subject-row citation-subject-whole" role="option">
          ${htmlRaw(atom)}
          <span class="citation-subject-text"><span class="citation-subject-name">${row.subject}</span><span class="citation-subject-meta">${citationText('whole_subject')}</span></span>
        </div>
      `);
    case 'author': {
      const el = createElementFromHTML(html`
        <div class="citation-subject-row" role="option">
          ${htmlRaw(atom)}
          <span class="citation-subject-text"><span class="citation-subject-name">${citationText('by_author', row.article.owner)}</span><span class="citation-subject-meta">${articleMeta(row.article)}</span></span>
          ${htmlRaw(where === 'side' ? html`<span class="citation-subject-chevron" data-action="sections">${htmlRaw(svg('octicon-chevron-right', 16))}</span>` : '')}
        </div>
      `);
      el.querySelector('[data-action="sections"]')?.addEventListener('click', (e) => {
        e.stopPropagation();
        showSectionsSide(s, row.subject, row.article.owner);
      });
      return el;
    }
    case 'more':
      return createElementFromHTML(html`<div class="citation-subject-row citation-subject-see-all" role="option">${citationText('see_all_articles', row.total)}</div>`);
    case 'section':
      if (!row.heading) {
        return createElementFromHTML(html`
          <div class="citation-subject-row citation-section-row" role="option">
            ${htmlRaw(svg('octicon-heading', 16, 'citation-subject-icon'))}
            <span class="citation-subject-text"><span class="citation-subject-name">${citationText('top_of_article')}</span></span>
          </div>
        `);
      }
      return createElementFromHTML(html`
        <div class="citation-subject-row citation-section-row" role="option" data-level="${Math.min(row.heading.level, 3)}">
          <span class="citation-section-hash">#</span>
          <span class="citation-subject-text"><span class="citation-subject-name">${row.heading.text}</span></span>
        </div>
      `);
    case 'page':
      return createElementFromHTML(html`
        <div class="citation-subject-row" role="option">
          ${htmlRaw(svg('octicon-link', 16, 'citation-subject-icon'))}
          <span class="citation-subject-text"><span class="citation-subject-name">${row.path}</span></span>
        </div>
      `);
    default:
      return createElementFromHTML(html`
        <div class="citation-subject-row citation-subject-new" role="option">
          ${htmlRaw(svg('octicon-plus', 16, 'citation-subject-icon'))}
          <span class="citation-subject-text"><span class="citation-subject-name">${citationText('new_subject', row.name)}</span></span>
        </div>
      `);
  }
}

// renderList fills a list with rows; dividers and group headings go where the design has them
function renderList(s: Session, list: Element, rows: Row[], active: number, where: 'main' | 'side', emptyText: string): void {
  list.textContent = '';
  if (!rows.length) {
    list.append(createElementFromHTML(html`<div class="citation-subject-empty">${emptyText}</div>`));
    return;
  }
  for (const [i, row] of rows.entries()) {
    const prev = rows[i - 1];
    if (row.kind === 'new' || (prev?.kind === 'section' && !prev.heading) || (prev?.kind === 'whole')) {
      list.append(createElementFromHTML(html`<div class="citation-subject-divider" role="separator"></div>`));
    }
    if (prev?.kind === 'whole') {
      list.append(createElementFromHTML(html`<div class="citation-subject-group" role="presentation">${citationText('specific_article')}</div>`));
    }
    const el = rowElement(s, row, where);
    el.id = `${list.id}-${i}`;
    el.classList.toggle('is-active', i === active && (where === 'side' ? s.focus === 'side' : s.focus === 'main'));
    el.setAttribute('aria-selected', String(i === active));
    el.addEventListener('pointerdown', (e) => e.preventDefault()); // keep the editor's caret
    el.addEventListener('click', () => chooseRow(s, row));
    list.append(el);
    if (i === active) el.scrollIntoView?.({block: 'nearest'});
  }
}

function renderRows(s: Session): void {
  const el = s.popover?.el;
  if (!el) return;
  const headingEl = el.querySelector<HTMLElement>('.citation-subject-heading');
  headingEl.textContent = s.heading;
  headingEl.hidden = !s.heading;
  headingEl.classList.toggle('is-context', s.hints === 'sections');
  el.querySelector('.citation-subject-hints').innerHTML = hintsHTML(s.hints);
  renderList(s, el.querySelector('.citation-subject-results'), s.rows, s.active, 'main', citationText('search_subjects'));
  if (s.side) renderSide(s);
  setComboboxState(s, true);
}

function renderSide(s: Session): void {
  const side = s.side;
  const header = side.el.querySelector<HTMLElement>('.citation-subject-heading');
  // "Apollo 11 · by Tom66" (7017:81589), word order and separator from the locale
  header.textContent = side.kind === 'sections' ? citationText('subject_by_author', side.subject, side.owner) : '';
  header.hidden = side.kind !== 'sections';
  header.classList.add('is-context');
  // "Loading…" while the rows are fetched, then what an empty answer means (CI review #18)
  const empty = side.loading ? citationText('loading') : side.signedOut ? citationText('sign_in_to_link') :
    side.kind === 'sections' ? citationText('no_sections') : citationText('no_articles');
  renderList(s, side.el.querySelector('.citation-subject-results'), side.rows, side.active, 'side', empty);
  setComboboxState(s, true);
}

// ---------- the list beside: articles, sections ----------

function openSide(s: Session, kind: Side['kind'], subject: string, owner: string): Side {
  s.side?.el.remove();
  const el = createElementFromHTML(html`
    <div class="citation-popover citation-subject-search citation-subject-side${kind === 'sections' ? ' is-sections' : ''}" role="dialog">
      ${htmlRaw(isPhoneLayout() ? html`<button type="button" class="citation-side-back">${htmlRaw(svg('octicon-chevron-left', 16))}<span>${subject}</span></button>` : '')}
      <div class="citation-subject-heading" hidden></div>
      <div class="citation-subject-results" id="citation-subject-side-${++listSeq}" role="listbox" aria-label="${subject}"></div>
      <div class="citation-subject-hints">${htmlRaw(hintsHTML('side'))}</div>
    </div>
  `);
  el.addEventListener('pointerdown', (e) => {
    // a click in the side list must not close the main popover (it listens outside itself)
    e.stopPropagation();
    if (!(e.target as Element).closest('input')) e.preventDefault();
  }, true);
  el.querySelector('.citation-side-back')?.addEventListener('click', () => closeSide(s));
  if (isPhoneLayout()) el.classList.add('citation-popover-sheet');
  document.body.append(el);
  const side: Side = {kind, subject, owner, rows: [], active: 0, all: false, loading: true, signedOut: false, el};
  s.side = side;
  s.focus = 'side';
  positionSide(s);
  return side;
}

function positionSide(s: Session): void {
  if (!s.side || !s.popover || s.side.el.classList.contains('citation-popover-sheet')) return;
  const main = s.popover.el.getBoundingClientRect();
  const width = s.side.el.offsetWidth;
  const viewport = document.documentElement.clientWidth;
  // beside the list (5px from it, Subject article submenu 7017:81035), or under it when the
  // window has no room
  let left = main.right + 5;
  let top = main.top;
  if (left + width > viewport - 8) {
    left = Math.max(8, main.left);
    top = main.bottom + 5;
  }
  s.side.el.style.left = `${left + window.scrollX}px`;
  s.side.el.style.top = `${top + window.scrollY}px`;
}

function closeSide(s: Session): void {
  s.side?.el.remove();
  s.side = null;
  s.focus = 'main';
  renderRows(s);
}

async function showArticlesSide(s: Session, subject: string, all: boolean): Promise<void> {
  const side = s.side?.kind === 'articles' && s.side.subject === subject ? s.side : openSide(s, 'articles', subject, '');
  side.all = all;
  s.focus = 'side';
  renderSide(s);
  const data = await fetchArticles(subject, all ? 'all' : 'some');
  if (session !== s || s.side !== side) return;
  side.loading = false;
  if (data.status === 'signed-out') {
    // the list says to sign in, rather than that the subject has no articles
    side.signedOut = true;
    side.rows = [];
    renderSide(s);
    return;
  }
  const name = data.subject || subject;
  const shown = all ? data.articles : data.articles.slice(0, ARTICLES_SHOWN);
  side.rows = [{kind: 'whole', subject: name}, ...shown.map((article): Row => ({kind: 'author', subject: name, article}))];
  if (!all && data.articles.length > ARTICLES_SHOWN) side.rows.push({kind: 'more', subject: name, total: data.articles.length});
  side.active = Math.min(side.active, side.rows.length - 1);
  renderSide(s);
  positionSide(s);
}

async function showSectionsSide(s: Session, subject: string, owner: string): Promise<void> {
  const side = openSide(s, 'sections', subject, owner);
  renderSide(s);
  const {headings, status} = await fetchHeadings(subject, owner);
  if (session !== s || s.side !== side) return;
  side.loading = false;
  side.signedOut = status === 'signed-out';
  // no headings: the list says so (the whole article is linked from its articles' list)
  side.rows = headings.length ? sectionRows(subject, owner, headings, '') : [];
  renderSide(s);
  positionSide(s);
}

function sectionRows(subject: string, owner: string, headings: Heading[], filter: string): Row[] {
  const f = filter.trim().toLowerCase();
  const rows: Row[] = f ? [] : [{kind: 'section', subject, owner, heading: null}];
  for (const heading of headings) {
    if (!f || heading.text.toLowerCase().includes(f)) rows.push({kind: 'section', subject, owner, heading});
  }
  return rows;
}

// ---------- URL detected ----------

// showURLDetected turns the popover into "Add a citation": the query is a web address.
function showURLDetected(s: Session, url: string): void {
  const {from, to} = range(s);
  const editor = s.editor;
  const label = s.label;
  const markdown = editor.getMarkdown();
  const view = currentView(editor);
  // a selected text stays: the reference goes after it
  const citeAt = label ? to : from;
  const number = referenceNumberAt(textBefore(view, citeAt), nextFootnoteLabel(markdown), new Set(footnoteDefinitions(markdown).keys()));
  endSession();
  const el = createElementFromHTML(html`
    <div class="citation-link-url" role="dialog" aria-label="${citationText('add_a_citation')}">
      <div class="citation-popover-header">
        <span class="citation-popover-title">${citationText('add_a_citation')}</span>
        <button type="button" class="citation-popover-close" aria-label="${citationText('close')}">${htmlRaw(svg('octicon-x', 16))}</button>
      </div>
      <label class="citation-text-input">
        <span class="citation-text-input-label">${citationText('link')}</span>
        <span class="citation-text-input-box">${htmlRaw(svg('octicon-link', 16))}<input type="url" value="${url}"></span>
      </label>
      <div class="citation-banner"><span><strong>${citationText('outside_source')}</strong> ${citationText('outside_source_desc', number)}</span></div>
      <div class="citation-popover-footer">
        <button type="button" class="citation-button citation-button-invisible" data-action="plain">${citationText('insert_plain_link')}</button>
        <button type="button" class="citation-button citation-button-primary" data-action="cite">${citationText('add_citation')}</button>
      </div>
    </div>
  `);
  const popover = openPopover(el, caretRect(view));
  const input = el.querySelector('input');
  el.querySelector('.citation-popover-close').addEventListener('click', () => popover.close());
  el.querySelector('[data-action="plain"]').addEventListener('click', () => {
    const typed = input.value.trim() || url;
    const target = parseHttpURL(typed)?.href ?? typed;
    popover.close();
    insertLink(editor, from, to, label || typed, target);
  });
  const cite = () => {
    const target = input.value.trim() || url;
    popover.close();
    openCiteTool(editor, {from: citeAt, to, query: target});
  };
  el.querySelector('[data-action="cite"]').addEventListener('click', cite);
  input.addEventListener('keydown', (e) => {
    if (e.key === 'Enter') {
      e.preventDefault();
      cite();
    }
  });
  el.querySelector<HTMLButtonElement>('[data-action="cite"]').focus();
}

// ---------- searching ----------

// parseQuery reads "Subject", "Subject/owner" and "Subject/Owner#section".
function parseQuery(query: string): {subject: string, owner: string | null, section: string | null} {
  const hash = query.indexOf('#');
  const before = hash >= 0 ? query.slice(0, hash) : query;
  const slash = before.indexOf('/');
  const subject = (slash >= 0 ? before.slice(0, slash) : before).trim();
  const owner = slash >= 0 ? before.slice(slash + 1).trim() : null;
  return {subject, owner, section: hash >= 0 && owner ? query.slice(hash + 1) : null};
}

// suggestSubjects returns the subjects matching a title, as the landing page suggests them.
async function suggestSubjects(title: string): Promise<SubjectResult[]> {
  try {
    const resp = await GET(`${window.config.appSubUrl}/explore/subjects/suggestions?detail=1&q=${encodeURIComponent(title)}`);
    const found = await resp.json();
    return found.details ?? (found.subjects ?? []).map((name: string): SubjectResult => ({name, articles: null}));
  } catch {
    return [];
  }
}

async function search(s: Session): Promise<void> {
  if (session !== s) return;
  const query = s.query.trim();
  const seq = ++s.searchSeq;
  s.heading = '';
  s.hints = 'subjects';
  // a new query: the list beside the old one goes, whatever the new one is (CI review #5)
  if (s.side) closeSide(s);
  const u = parseHttpURL(query);
  if (u) {
    const internal = internalSubjectOfURL(query);
    if (!internal && u.origin === window.location.origin) {
      // another page of this instance: a plain link
      s.rows = [{kind: 'page', url: u.href, path: u.pathname.slice(window.config.appSubUrl.length) + u.search + u.hash}];
      s.active = 0;
      renderRows(s);
      return;
    }
    if (!internal) {
      if (s.urlReady) {
        showURLDetected(s, query);
      } else {
        s.rows = []; // still being typed
        renderRows(s);
      }
      return;
    }
    s.rows = internal.owner ?
      [{kind: 'author', subject: internal.subject, article: {owner: internal.owner}}] :
      [{kind: 'subject', subject: {name: internal.subject, articles: null}}];
    s.active = 0;
    renderRows(s);
    return;
  }
  if (!query) {
    // the toolbar's list starts with the subjects linked recently
    const recent = recentSubjects();
    s.rows = recent.map((subject): Row => ({kind: 'subject', subject}));
    s.heading = recent.length ? citationText('recently_linked') : '';
    s.active = 0;
    renderRows(s);
    return;
  }
  const {subject, owner, section} = parseQuery(query);
  // "Subject/owner" only when the text before "/" is a subject and, once something follows the
  // "/", an author of it: "AC/DC" or "TCP/IP" are titles (review #10, CI review #6)
  const data = owner !== null && subject ? await fetchArticles(subject) : null;
  if (session !== s || seq !== s.searchSeq) return;
  const f = owner?.toLowerCase() ?? '';
  const authors = data?.articles.filter((a) => a.owner.toLowerCase().includes(f)) ?? [];
  const exact = data?.articles.find((a) => a.owner.toLowerCase() === f);
  if (data?.subject && owner !== null && (owner === '' || authors.length || (section !== null && exact))) {
    const name = data.subject;
    if (section !== null && exact) {
      // "[[Apollo 11/Tom66#": its sections
      const headings = await fetchHeadings(name, exact.owner);
      if (session !== s || seq !== s.searchSeq) return;
      s.rows = sectionRows(name, exact.owner, headings.headings, section);
      s.heading = citationText('sections_in', name, exact.owner);
      s.hints = 'sections';
    } else {
      // "[[Apollo 11/": the whole subject and its articles; a subject whose whole title is the
      // query ("AC/DC" beside "AC" and its author "DC…") is offered after them
      const titles = owner ? (await suggestSubjects(query)).filter((r) => r.name.toLowerCase() !== name.toLowerCase()) : [];
      if (session !== s || seq !== s.searchSeq) return;
      s.rows = [
        {kind: 'whole', subject: name},
        ...authors.map((article): Row => ({kind: 'author', subject: name, article})),
        ...titles.map((r): Row => ({kind: 'subject', subject: r})),
      ];
      s.hints = 'insert';
    }
    // a typed owner highlights its first article, after the whole subject; a section list starts on top
    s.active = s.hints !== 'sections' && s.rows.length > 1 && owner ? 1 : 0;
    renderRows(s);
    return;
  }
  // the whole query is a title; "Apollo 11#Crew" (a section without an author) searches
  // "Apollo 11", whose articles → then lists
  const hash = query.indexOf('#');
  const title = hash >= 0 && owner === null ? query.slice(0, hash).trim() : query;
  const results = await suggestSubjects(title);
  if (session !== s || seq !== s.searchSeq) return;
  s.rows = results.map((r) => ({kind: 'subject', subject: r}));
  if (title && !results.some((r) => r.name.toLowerCase() === title.toLowerCase()) && !FORBIDDEN_TITLE_CHARS.test(title)) {
    s.rows.push({kind: 'new', name: title});
  }
  s.active = 0;
  renderRows(s);
}

function scheduleSearch(s: Session): void {
  clearTimeout(searchTimer);
  // an address turns the list into "Add a citation": wait until it looks complete
  searchTimer = setTimeout(() => search(s), parseHttpURL(s.query.trim()) ? 500 : 150);
}

function openSession(s: Session): void {
  const listID = `citation-subject-results-${++listSeq}`;
  const withField = s.mode === 'field' || isPhoneLayout();
  const el = createElementFromHTML(html`
    <div class="citation-subject-search" aria-label="${citationText('tool_link')}">
      ${htmlRaw(isPhoneLayout() ? html`
        <div class="citation-popover-header citation-subject-header">
          <span class="citation-popover-title">${citationText('tool_link')}</span>
          <button type="button" class="citation-popover-close" aria-label="${citationText('close')}">${htmlRaw(svg('octicon-x', 16))}</button>
        </div>
      ` : '')}
      ${htmlRaw(withField ? html`
        <label class="citation-subject-field">
          <span class="citation-subject-field-box">${htmlRaw(svg('octicon-search', 16))}<input type="search" placeholder="${citationText('search_subjects')}…" value="${s.query}" aria-label="${citationText('search_subjects')}"></span>
        </label>
      ` : '')}
      <div class="citation-subject-heading" hidden></div>
      <div class="citation-subject-results" id="${listID}" role="listbox" aria-label="${citationText('tool_link')}"></div>
      <div class="citation-subject-hints"></div>
    </div>
  `);
  s.popover = openPopover(el, caretRect(currentView(s.editor)), () => {
    // closed from outside (a click, Escape, another tool): the list is gone
    setComboboxState(s, false);
    s.side?.el.remove();
    if (session === s) {
      clearTimeout(searchTimer);
      session = null;
    }
  }, {keepOpenWithin: '.citation-subject-side'}); // the list beside the search is the search's
  el.querySelector('.citation-popover-close')?.addEventListener('click', () => endSession());
  const field = el.querySelector<HTMLInputElement>('input[type="search"]');
  if (field) {
    if (s.mode === 'brackets') {
      // on a phone, the writer types in the sheet's field: "[[" stays in the text until a
      // subject is chosen
      s.mode = 'field';
      s.fromBrackets = true;
      s.from = s.start;
      s.to = currentView(s.editor).state.selection.from;
    }
    field.addEventListener('input', () => {
      s.query = field.value;
      scheduleSearch(s);
    });
    field.addEventListener('keydown', (e) => handleKey(s, e));
    field.addEventListener('paste', () => {
      s.urlReady = true;
    });
    field.focus();
  }
  renderRows(s);
  // the toolbar's list, empty, shows the recent subjects at once
  if (s.query || s.mode === 'field') scheduleSearch(s);
}

// ---------- keys ----------

function moveActive(count: number, active: number, down: boolean): number {
  return (active + (down ? 1 : count - 1)) % count;
}

// handleKey handles the lists' keys; it returns whether the key was used.
function handleKey(s: Session, e: KeyboardEvent): boolean {
  if (!s.popover) return false;
  if (caretLeftBrackets(s)) {
    // the caret moved out of the query: the key is the editor's
    endSession();
    return false;
  }
  const side = s.focus === 'side' ? s.side : null;
  const rows = side ? side.rows : s.rows;
  const active = side ? side.active : s.active;
  const row = rows[active];
  // In the search field, → opens the articles only at the end of the text: elsewhere it moves
  // the cursor (review of 2026-12-14, #3). A "[[" session's caret is always at the end of its
  // query.
  const field = e.target instanceof HTMLInputElement ? e.target : null;
  const atEnd = !field || (field.selectionStart === field.value.length && field.selectionEnd === field.value.length);
  switch (e.key) {
    case 'ArrowDown':
    case 'ArrowUp':
      if (!rows.length) return false;
      if (side) side.active = moveActive(rows.length, active, e.key === 'ArrowDown');
      else s.active = moveActive(rows.length, active, e.key === 'ArrowDown');
      renderRows(s);
      break;
    case 'Enter': {
      // a web address typed in full (the list may still show an earlier search's rows):
      // offer to cite it
      const q = s.query.trim();
      const u = parseHttpURL(q);
      if (!side && u && !internalSubjectOfURL(q) && u.origin !== window.location.origin) {
        s.urlReady = true;
        clearTimeout(searchTimer);
        search(s);
        break;
      }
      if (!row) return false;
      chooseRow(s, row);
      break;
    }
    case 'ArrowRight':
    case 'Tab': {
      if (e.key === 'Tab' && e.shiftKey) {
        if (!s.side) return false;
        closeSide(s);
        break;
      }
      if (e.key === 'ArrowRight' && !atEnd) return false;
      // → opens the subject's articles beside the list, or an article's sections
      if (!side && row?.kind === 'subject' && row.subject.articles !== 0) {
        showArticlesSide(s, row.subject.name, false);
      } else if (row?.kind === 'author') {
        showSectionsSide(s, row.subject, row.article.owner);
      } else {
        return false;
      }
      break;
    }
    case 'ArrowLeft':
      // with the list beside open, the keys are that list's ("← close" in its hints); with it
      // closed, ← is the text's
      if (!s.side) return false;
      if (s.side.kind === 'sections' && s.rows[s.active]?.kind === 'subject') {
        showArticlesSide(s, s.side.subject, false);
      } else {
        closeSide(s);
      }
      break;
    case 'Escape':
      // close everything and leave the text as plain words: drop the "[["
      if (s.mode === 'brackets' || s.fromBrackets) {
        const view = currentView(s.editor);
        const text = view.state.doc.textBetween(s.start, Math.min(s.start + 2, view.state.doc.content.size));
        endSession();
        if (text === '[[') view.dispatch(view.state.tr.delete(s.start, s.start + 2));
        focusEditor(s.editor);
      } else {
        endSession();
        focusEditor(s.editor);
      }
      break;
    default:
      return false;
  }
  e.preventDefault();
  e.stopPropagation();
  return true;
}

// onEditorInput follows what the writer types: "[[" opens the list, the text after it is
// the query.
function onEditorInput(editor: ToolsEditor): void {
  if (session && session.mode === 'field') return;
  const view = currentView(editor);
  const m = isInCode(editor, view.state.selection.from) ? null : BRACKETS_RE.exec(textBeforeCaretInBlock(view));
  if (!m) {
    if (session) endSession();
    return;
  }
  const start = view.state.selection.from - m[0].length;
  if (!session || session.editor !== editor || session.start !== start) {
    endSession();
    session = newSession(editor, 'brackets', start, start, start, '', m[1]);
    openSession(session);
    return;
  }
  if (session.query !== m[1]) {
    session.query = m[1];
    scheduleSearch(session);
  }
  session.popover?.reposition(caretRect(view));
  positionSide(session);
}

function newSession(editor: ToolsEditor, mode: Session['mode'], start: number, from: number, to: number, label: string, query: string): Session {
  return {editor, mode, start, from, to, label, query, rows: [], active: 0, heading: '', hints: 'subjects', side: null, focus: 'main', popover: null, searchSeq: 0};
}

// openSubjectLinkToolForRange opens the list with a search box to link [from, to) with the
// label: the toolbar button on a selection, and "Change" on a link (link-card.ts).
export function openSubjectLinkToolForRange(editor: ToolsEditor, from: number, to: number, label: string, query: string): void {
  closePopover();
  endSession();
  session = newSession(editor, 'field', from, from, to, label, query);
  session.urlReady = Boolean(parseHttpURL(query));
  openSession(session);
}

// openSubjectLinkTool is the toolbar button: it searches for the selected text, or opens the
// list with its search box (and the subjects linked recently) at the caret.
export function openSubjectLinkTool(editor: ToolsEditor): void {
  closePopover();
  const view = currentView(editor);
  const {from, to} = view.state.selection;
  const label = to > from ? view.state.doc.textBetween(from, to, ' ') : '';
  focusEditor(editor);
  openSubjectLinkToolForRange(editor, from, to, label, label);
}

// installSubjectLinkTool follows the editor's typing and keys for the "[[" list.
export function installSubjectLinkTool(editor: ToolsEditor, container: HTMLElement): void {
  container.addEventListener('input', () => {
    // after ProseMirror has applied the input
    queueMicrotask(() => onEditorInput(editor));
  });
  container.addEventListener('keydown', (e) => {
    if (session?.editor === editor && session.mode === 'brackets') handleKey(session, e);
  }, true);
  container.addEventListener('paste', () => {
    if (session?.editor === editor && session.mode === 'brackets') session.urlReady = true;
  }, true);
  // the caret left the "[[" query (←, →, Home, a click): the list closes, the text stays
  const checkCaret = () => setTimeout(() => {
    if (session?.editor === editor && caretLeftBrackets(session)) endSession();
  }, 0);
  container.addEventListener('keyup', checkCaret);
  container.addEventListener('mouseup', checkCaret);
  editor.on('changeMode', () => endSession());
}
