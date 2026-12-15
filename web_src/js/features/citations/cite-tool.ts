// The Cite tool of the article editor: the "Insert citation" dialog and "Edit citation [n]"
// (issue #158, Figma "Citations and references" 7017:69710 of the Nov 26 wireframes: Website
// 7036:62858, Website pasted link 7036:63119, Journal 7036:63392, Book 7036:63682, Other
// 7036:63924, Edit citation 7036:64118; the phone dialogs 7039:*). It replaces the "Cite a
// source" popover and "Add citation" dialog of issue #399.
//
// The toolbar's Cite button (or Ctrl/⌘+Shift+K) opens the dialog at once. The writer picks the
// type of source and pastes a link, a DOI or an ISBN: Forkana fills in the rest
// (/-/citation/lookup) and marks those fields "✓"; a DOI or an ISBN pasted as a link switches to
// Journal or Book, with an Undo. "Already cited in this article?" reuses a source's number. The
// citation is inserted as a Markdown footnote: "[^n]" at the caret, "[^n]: …" at the end.
//
// Clicking a "[^n]" in the editor opens the same dialog as "Edit citation [n]", its fields read
// back from the footnote's text (parseCitation), with Remove (this use, and the source once it
// has no other use) and Save (the footnote's text).

import {citationText} from './i18n.ts';
import {
  detectSourceType,
  formatCitation,
  formatHandWrittenCitation,
  missingRequiredFields,
  normalizeDOI,
  normalizeISBN,
  parseCitation,
  parseHttpURL,
  pickerTypeOf,
  pickerTypes,
  requiredFields,
  type CitationFields,
  type ParsedCitation,
  type PickerType,
  type SourceType,
} from './citation-format.ts';
import {
  countReferencesBefore,
  footnoteDefinitionText,
  footnoteDefinitions,
  footnoteSources,
  nextFootnoteLabel,
  plainCitationSummary,
  referenceAt,
  referenceNumberAt,
  removeFootnoteReference,
  replaceFootnoteDefinition,
} from './footnote-markdown.ts';
import {currentView, findText, focusEditor, insertFootnote, isInCode, pristineOffsetOfVisual, setCaret, textBefore, type ToolsEditor} from './editor-ops.ts';
import {showErrorToast} from '../../modules/toast.ts';
import {closePopover} from './popover.ts';
import {POST} from '../../modules/fetch.ts';
import {svg, type SvgName} from '../../svg.ts';
import {createElementFromHTML} from '../../utils/dom.ts';
import {html, htmlEscape, htmlRaw} from '../../utils/html.ts';
import {stripWidgetPlaceholders} from '../comp/base64ImageWidget.ts';

export type CiteOptions = {
  from: number,
  to: number,
  query?: string, // a URL, DOI or ISBN to look up
  // Edit citation: the footnote's label and which of its uses was clicked (0-based)
  edit?: {label: string, index: number},
};

// "Type of source" icons (SegmentedControl 40000785:7475): globe, beaker, book, file
const typeIcons: Record<PickerType, SvgName> = {
  website: 'octicon-globe',
  journal: 'octicon-beaker',
  book: 'octicon-book',
  other: 'octicon-file',
};

type FieldSpec = {
  key: keyof CitationFields,
  label: string, // locale key
  half?: boolean,
  more?: boolean, // under "More fields"
  placeholder?: string, // locale key, or a literal starting with "="
  caption?: string, // locale key
  icon?: SvgName,
  type?: string,
  lookup?: boolean, // a value pasted or typed here is looked up
};

const AUTO = 'placeholder_filled_auto';

// The fields of each type, in the order of the design.
const typeFields: Record<PickerType, FieldSpec[]> = {
  website: [
    {key: 'url', label: 'field_link', type: 'url', placeholder: '=https://', caption: 'caption_link', icon: 'octicon-link', lookup: true},
    {key: 'title', label: 'field_title', placeholder: AUTO},
    {key: 'authors', label: 'field_authors', placeholder: AUTO},
    {key: 'site', label: 'field_website_or_publication', half: true, placeholder: AUTO},
    {key: 'published', label: 'field_published', half: true, placeholder: AUTO},
    {key: 'retrieved', label: 'field_retrieved', more: true},
  ],
  journal: [
    {key: 'doi', label: 'field_doi_or_link', lookup: true},
    {key: 'title', label: 'field_article_title', placeholder: AUTO},
    {key: 'journal', label: 'field_journal', half: true, placeholder: AUTO},
    {key: 'published', label: 'field_year', half: true, placeholder: AUTO},
    {key: 'volumeIssue', label: 'field_volume_issue', half: true, placeholder: '=167 / 3918'},
    {key: 'pages', label: 'field_pages', half: true},
    {key: 'authors', label: 'field_authors', more: true, placeholder: 'placeholder_authors'},
  ],
  book: [
    {key: 'isbn', label: 'field_isbn', caption: 'caption_isbn', lookup: true},
    {key: 'title', label: 'field_title'},
    {key: 'authors', label: 'field_authors', half: true, placeholder: 'placeholder_authors'},
    {key: 'published', label: 'field_year', half: true},
    {key: 'publisher', label: 'field_publisher', half: true, more: true},
    {key: 'edition', label: 'field_edition', half: true, more: true},
    {key: 'link', label: 'field_link_optional', type: 'url', more: true, placeholder: '=archive.org, openlibrary.org, goodreads.com'},
  ],
  other: [
    {key: 'citation', label: 'field_citation', caption: 'caption_other'},
    {key: 'link', label: 'field_link_optional', type: 'url', placeholder: '=https://'},
  ],
};

// What /-/citation/lookup returns (services/citation.Source).
type LookupSource = {
  type: SourceType,
  url?: string,
  title?: string,
  site?: string,
  authors?: string[],
  published?: string,
  journal?: string,
  volume?: string,
  issue?: string,
  pages?: string,
  doi?: string,
  isbn?: string,
  publisher?: string,
};

export function fieldsFromLookup(src: LookupSource): CitationFields {
  const f: CitationFields = {
    url: src.url,
    title: src.title,
    site: src.site,
    authors: src.authors?.join('; '),
    published: src.published,
    journal: src.journal,
    volumeIssue: [src.volume, src.issue].filter(Boolean).join(' / ') || undefined,
    pages: src.pages,
    doi: src.doi,
    isbn: src.isbn,
    publisher: src.publisher,
  };
  if (src.type === 'book' && src.url) f.link = src.url;
  for (const k of Object.keys(f) as Array<keyof CitationFields>) {
    if (!f[k]) delete f[k];
  }
  return f;
}

// fieldsFromQuery puts what the writer pasted in the field of its type.
function fieldsFromQuery(type: PickerType, query: string): CitationFields {
  if (type === 'journal') return {doi: normalizeDOI(query) || query};
  if (type === 'book') return {isbn: query.trim().replace(/^isbn(?:-1[03])?:?\s*/i, '')};
  if (type === 'other') return parseHttpURL(query) ? {link: query} : {citation: query};
  return {url: query};
}

// citationPreviewHTML renders the Markdown of a citation the way the References list shows it
// (only what formatCitation writes: links, emphasis, autolinks and escapes).
export function citationPreviewHTML(markdown: string): string {
  const escapes: string[] = [];
  let s = markdown.replace(/\\(.)/g, (_, c: string) => {
    escapes.push(c);
    return `\u0000${escapes.length - 1}\u0000`;
  });
  s = htmlEscape(s);
  const restore = (t: string) => t.replace(/\0(\d+)\0/g, (_, i: string) => htmlEscape(escapes[Number(i)]));
  // the text is HTML-escaped already: its pieces go in raw
  const link = (url: string, text: string) => html`<a class="external-link" href="${htmlRaw(/^https?:/i.test(url) ? url : '#')}" target="_blank" rel="noopener">${htmlRaw(text)}</a>`;
  // links first: their "(<…>)" destination would look like an autolink
  s = s.replace(/\[([^\]]*)\]\((?:&lt;((?:(?!&gt;).)*)&gt;|([^)\s]*))\)/g, (_, text: string, a: string, b: string) => link(a ?? b ?? '', text));
  s = s.replace(/&lt;(https?:\/\/(?:[^\s&]|&amp;)+)&gt;/g, (_, url: string) => link(url, url));
  s = s.replace(/\*([^*]+)\*/g, (_, text: string) => html`<em>${htmlRaw(text)}</em>`);
  return restore(s);
}

let lookupSeq = 0;

async function lookup(query: string): Promise<LookupSource | null> {
  try {
    const resp = await POST(`${window.config.appSubUrl}/-/citation/lookup`, {data: new URLSearchParams({q: query})});
    if (!resp.ok) return null;
    return await resp.json();
  } catch {
    return null;
  }
}

// setMarkdownKeepingUse rebuilds the document from the Markdown and puts the caret after the
// index-th use of "[^label]" or, without a label (or that use), at fallback. The index counts
// uses as the Markdown does (not in code, not escaped); the document's text counts every
// "[^label]". When the two counts disagree, the n-th text occurrence may be another use: the
// caret goes to fallback instead (review of 2026-12-14, #11).
function setMarkdownKeepingUse(editor: ToolsEditor, markdown: string, label: string | null, index: number, fallback: number): void {
  editor.setMarkdown(markdown, false);
  const view = currentView(editor);
  const ref = label ? `[^${label}]` : '';
  let at = -1;
  if (ref) {
    const uses = countReferencesBefore(markdown, label) + (footnoteDefinitions(markdown).has(label) ? 1 : 0);
    let occurrences = 0;
    view.state.doc.descendants((node: any) => {
      if (node.isText) occurrences += node.text.split(ref).length - 1;
    });
    if (occurrences === uses) at = findText(view, ref, index);
  }
  setCaret(view, at >= 0 ? at + ref.length : fallback);
  focusEditor(editor);
}

// the open dialog's close (one dialog at a time: opening another closes this one, listener
// included, review #22)
let closeOpenDialog: (() => void) | null = null;

type DialogState = {
  type: PickerType,
  values: Record<PickerType, CitationFields>,
  filled: Set<string>, // "type:field" filled in by a lookup
  more: Record<PickerType, boolean>,
  location: string,
  // a DOI or ISBN pasted as a link switched the type: Undo goes back
  notice: {to: PickerType, undo: {type: PickerType, values: CitationFields}} | null,
};

function newState(type: PickerType): DialogState {
  return {
    type,
    values: {website: {}, journal: {}, book: {}, other: {}},
    filled: new Set(),
    more: {website: false, journal: false, book: false, other: false},
    location: '',
    notice: null,
  };
}

// openCiteDialog opens "Insert citation", or "Edit citation [n]" with opts.edit.
function openCiteDialog(editor: ToolsEditor, opts: CiteOptions): void {
  closePopover();
  closeOpenDialog?.();
  const markdown = stripWidgetPlaceholders(editor.getMarkdown());
  const definitions = footnoteDefinitions(markdown);
  const editing = opts.edit && definitions.has(opts.edit.label) ? opts.edit : null;
  const sources = editing ? [] : footnoteSources(markdown);
  const label = editing ? editing.label : nextFootnoteLabel(markdown);
  const number = editing ?
    (footnoteSources(markdown).find((s) => s.label === editing.label)?.number ?? 1) :
    referenceNumberAt(textBefore(currentView(editor), opts.from), label, new Set(definitions.keys()));

  let parsed: ParsedCitation | null = null;
  const query = opts.query?.trim() ?? '';
  const detected = query ? detectSourceType(query) : null;
  const state = newState(detected ? pickerTypeOf(detected) : 'website');
  if (editing) {
    parsed = parseCitation(footnoteDefinitionText(markdown, editing.label));
    state.type = parsed.type;
    const {location, ...fields} = parsed.fields;
    state.values[parsed.type] = fields;
    state.location = location ?? '';
    // what is filled in is shown, and so are the extra fields holding a value
    state.more[parsed.type] = typeFields[parsed.type].some((spec) => spec.more && (fields as CitationFields)[spec.key]);
  } else if (query) {
    state.values[state.type] = fieldsFromQuery(state.type, query);
  }

  const title = editing ? citationText('edit_citation', number) : citationText('insert_citation');
  const dialog = createElementFromHTML(html`
    <div class="citation-dialog-backdrop">
      <div class="citation-dialog" role="dialog" aria-modal="true" aria-labelledby="citation-dialog-title">
        <div class="citation-dialog-header">
          <span id="citation-dialog-title">${title}</span>
          <button type="button" class="citation-dialog-close" aria-label="${citationText('close')}">${htmlRaw(svg('octicon-x', 16))}</button>
        </div>
        <div class="citation-dialog-body">
          ${htmlRaw(sources.length ? html`
            <div class="citation-dialog-reuse">
              <button type="button" class="citation-reuse-toggle" aria-expanded="false">
                ${htmlRaw(svg('octicon-search', 14))}
                <span>${sources.length === 1 ? citationText('already_cited_one') : citationText('already_cited', sources.length)}</span>
                ${htmlRaw(svg('octicon-chevron-right', 14, 'citation-reuse-chevron'))}
              </button>
              <div class="citation-reuse-list" hidden></div>
            </div>
          ` : '')}
          <div class="citation-dialog-type">
            <div class="citation-dialog-type-title" id="citation-type-title">${citationText('type_of_source')}</div>
            <div class="citation-type-picker" role="radiogroup" aria-labelledby="citation-type-title"></div>
          </div>
          <div class="citation-dialog-notice" hidden>
            ${htmlRaw(svg('octicon-zap', 14))}
            <span class="citation-dialog-notice-text"></span>
            <button type="button" class="citation-dialog-notice-undo">${citationText('undo')}</button>
          </div>
          <div class="citation-dialog-fields"></div>
          <div class="citation-lookup-status" hidden></div>
          <div class="citation-dialog-preview" hidden>
            <div class="citation-dialog-preview-title">${citationText('preview_title')}</div>
            <div class="citation-dialog-preview-text"></div>
          </div>
        </div>
        <div class="citation-dialog-footer">
          <label class="citation-field citation-field-location">
            <span class="citation-field-label">${citationText('field_location')}</span>
            <span class="citation-field-box"><input class="citation-field-input" placeholder="${citationText('placeholder_location')}"></span>
          </label>
          ${htmlRaw(editing ? html`<button type="button" class="citation-button citation-button-large citation-button-secondary citation-button-danger" data-action="remove">${citationText('remove')}</button>` : '')}
          <button type="button" class="citation-button citation-button-large citation-button-secondary" data-action="cancel">${citationText('cancel')}</button>
          <button type="button" class="citation-button citation-button-large citation-button-primary" data-action="insert">${editing ? citationText('save') : citationText('insert_reference', number)}</button>
        </div>
      </div>
    </div>
  `);

  function onKey(e: KeyboardEvent) {
    if (e.key === 'Escape') {
      e.preventDefault();
      e.stopPropagation();
      close();
    }
  }
  function close() {
    dialog.remove();
    document.removeEventListener('keydown', onKey, true);
    if (closeOpenDialog === close) closeOpenDialog = null;
    focusEditor(editor);
  }
  document.addEventListener('keydown', onKey, true);
  closeOpenDialog = close;
  dialog.addEventListener('pointerdown', (e) => {
    if (e.target === dialog) close();
  });
  dialog.querySelector('.citation-dialog-close').addEventListener('click', close);
  dialog.querySelector('[data-action="cancel"]').addEventListener('click', close);

  // "Already cited in this article? Choose it here"
  const reuseToggle = dialog.querySelector<HTMLButtonElement>('.citation-reuse-toggle');
  const reuseList = dialog.querySelector<HTMLElement>('.citation-reuse-list');
  if (reuseToggle) {
    for (const source of sources) {
      const {title: sourceTitle, publisher} = plainCitationSummary(source.text);
      const row = createElementFromHTML(html`
        <button type="button" class="citation-reuse-row">
          <span class="citation-reuse-number">[${source.number}]</span>
          <span class="citation-reuse-text">${sourceTitle}${htmlRaw(publisher ? html`<span class="citation-reuse-publisher">, ${publisher}</span>` : '')}</span>
        </button>
      `);
      row.addEventListener('click', () => {
        close();
        insertFootnote(editor, opts.from, opts.to, source.label);
      });
      reuseList.append(row);
    }
    reuseToggle.addEventListener('click', () => {
      const open = reuseList.hidden;
      reuseList.hidden = !open;
      reuseToggle.setAttribute('aria-expanded', String(open));
    });
  }

  const fieldsEl = dialog.querySelector<HTMLElement>('.citation-dialog-fields');
  const preview = dialog.querySelector<HTMLElement>('.citation-dialog-preview');
  const previewText = dialog.querySelector<HTMLElement>('.citation-dialog-preview-text');
  const status = dialog.querySelector<HTMLElement>('.citation-lookup-status');
  const notice = dialog.querySelector<HTMLElement>('.citation-dialog-notice');
  const submit = dialog.querySelector<HTMLButtonElement>('[data-action="insert"]');
  const currentFields = (): CitationFields => ({...state.values[state.type], location: state.location});

  // the citation's text: an Other source opened from a text parseCitation could not read keeps
  // its Markdown, edited or not (review #7)
  function citationMarkdown(): string {
    const f = currentFields();
    if (editing && parsed && !parsed.exact && state.type === 'other') return formatHandWrittenCitation(f);
    return formatCitation(state.type, f);
  }

  function update() {
    const f = currentFields();
    const ready = missingRequiredFields(state.type, f).length === 0;
    // Insert [n] stays disabled until the fields marked * are filled in (#dad5ff, 7036:62858)
    submit.disabled = !ready;
    const any = Object.values(state.values[state.type]).some((v) => v?.trim());
    preview.hidden = !any;
    previewText.innerHTML = any ? citationPreviewHTML(citationMarkdown()) : '';
    notice.hidden = !state.notice || state.notice.to !== state.type;
    if (state.notice) {
      notice.querySelector('.citation-dialog-notice-text').textContent = citationText(state.notice.to === 'journal' ? 'switched_journal' : 'switched_book');
    }
  }

  function applyLookup(src: LookupSource) {
    const found = fieldsFromLookup(src);
    const t = state.type;
    // what the previous lookup filled in belongs to the previous source
    for (const key of Array.from(state.filled)) {
      const [ft, fk] = key.split(':') as [PickerType, keyof CitationFields];
      if (ft === t && !(fk in found)) {
        delete state.values[ft][fk];
        state.filled.delete(key);
      }
    }
    for (const [k, v] of Object.entries(found) as Array<[keyof CitationFields, string]>) {
      if (!typeFields[t].some((spec) => spec.key === k)) continue;
      if (!state.values[t][k]?.trim() || state.filled.has(`${t}:${k}`)) {
        state.values[t][k] = v;
        state.filled.add(`${t}:${k}`);
      }
    }
  }

  // the value last looked up, while its lookup runs or once it succeeded: a paste then a blur
  // ("change") would otherwise look the same value up twice (review of 2026-12-14, #12)
  let lastLookup = '';
  async function runLookup(q: string) {
    if (q === lastLookup) return;
    lastLookup = q;
    const seq = ++lookupSeq;
    status.hidden = false;
    status.className = 'citation-lookup-status is-loading';
    status.textContent = `✦ ${citationText('reading_page')}`;
    const src = await lookup(q);
    if (seq !== lookupSeq || !dialog.isConnected) return;
    if (!src) {
      lastLookup = ''; // a failure may be retried
      status.className = 'citation-lookup-status is-failed';
      status.textContent = citationText('lookup_failed');
      return;
    }
    status.hidden = true;
    applyLookup(src);
    renderFields();
  }

  // switchFor: a DOI or an ISBN pasted in a website's link switches to Journal or Book
  function switchFor(value: string): boolean {
    const target: PickerType | null = normalizeDOI(value) ? 'journal' : normalizeISBN(value) ? 'book' : null;
    if (!target || state.type !== 'website') return false;
    const undoValues = {...state.values.website};
    state.notice = {to: target, undo: {type: 'website', values: undoValues}};
    delete state.values.website.url;
    state.values[target] = {...state.values[target], ...fieldsFromQuery(target, value)};
    state.type = target;
    renderPicker();
    renderFields();
    runLookup(value);
    return true;
  }

  function renderFields() {
    // a lookup may render the fields again while the writer types in one: keep the caret
    const active = document.activeElement instanceof HTMLInputElement && fieldsEl.contains(document.activeElement) ? document.activeElement : null;
    const activeKey = active?.closest<HTMLElement>('.citation-field')?.getAttribute('data-key');
    const caret = active?.selectionStart ?? null;
    fieldsEl.textContent = '';
    const required = new Set(requiredFields[state.type]);
    const specs = typeFields[state.type];
    const hasMore = specs.some((spec) => spec.more);
    let row: HTMLElement | null = null;
    for (const spec of specs) {
      if (spec.more && !state.more[state.type]) continue;
      const value = state.values[state.type][spec.key] ?? '';
      const placeholder = spec.placeholder?.startsWith('=') ? spec.placeholder.slice(1) : spec.placeholder ? citationText(spec.placeholder) : '';
      const mark = required.has(spec.key) ? ' *' : state.filled.has(`${state.type}:${spec.key}`) && value ? ' ✓' : '';
      const field = createElementFromHTML(html`
        <label class="citation-field" data-key="${spec.key}">
          <span class="citation-field-label">${citationText(spec.label)}${mark}</span>
          <span class="citation-field-box">${htmlRaw(spec.icon ? svg(spec.icon, 16, 'citation-field-icon') : '')}<input class="citation-field-input" type="${spec.type ?? 'text'}" placeholder="${placeholder}" value="${value}"></span>
          ${htmlRaw(spec.caption ? html`<span class="citation-field-caption">${citationText(spec.caption)}</span>` : '')}
        </label>
      `);
      const input = field.querySelector('input');
      input.addEventListener('input', () => {
        state.values[state.type][spec.key] = input.value;
        if (state.filled.delete(`${state.type}:${spec.key}`)) {
          field.querySelector('.citation-field-label').textContent = `${citationText(spec.label)}${required.has(spec.key) ? ' *' : ''}`;
        }
        update();
      });
      if (spec.lookup) {
        const go = () => {
          const v = input.value.trim();
          if (!v || switchFor(v)) return;
          const ok = spec.key === 'url' ? Boolean(parseHttpURL(v)) : spec.key === 'doi' ? Boolean(normalizeDOI(v) || parseHttpURL(v)) : Boolean(normalizeISBN(v));
          if (ok) runLookup(v);
        };
        input.addEventListener('change', go);
        // a pasted value goes on at once
        input.addEventListener('paste', () => setTimeout(() => {
          state.values[state.type][spec.key] = input.value;
          go();
        }, 0));
      }
      // two half fields share a row (Field row: gap 12)
      if (spec.half) {
        if (!row || row.childElementCount >= 2) {
          row = createElementFromHTML(html`<div class="citation-field-row"></div>`);
          fieldsEl.append(row);
        }
        row.append(field);
      } else {
        row = null;
        const single = createElementFromHTML(html`<div class="citation-field-row"></div>`);
        single.append(field);
        fieldsEl.append(single);
      }
    }
    if (hasMore) {
      const more = createElementFromHTML<HTMLButtonElement>(html`
        <button type="button" class="citation-more-fields" aria-expanded="${String(state.more[state.type])}">
          ${htmlRaw(svg(state.more[state.type] ? 'octicon-dash' : 'octicon-plus', 16))}<span>${citationText(state.more[state.type] ? 'fewer_fields' : 'more_fields')}</span>
        </button>
      `);
      more.addEventListener('click', () => {
        state.more[state.type] = !state.more[state.type];
        renderFields();
        fieldsEl.querySelector<HTMLButtonElement>('.citation-more-fields')?.focus();
      });
      fieldsEl.append(more);
    }
    update();
    const again = activeKey ? fieldsEl.querySelector<HTMLInputElement>(`.citation-field[data-key="${activeKey}"] input`) : null;
    if (again) {
      again.focus();
      try {
        if (caret !== null) again.setSelectionRange(caret, caret);
      } catch {
        // an input type="url" has no selection
      }
    }
  }

  const picker = dialog.querySelector('.citation-type-picker');
  function renderPicker() {
    picker.textContent = '';
    for (const t of pickerTypes) {
      const tab = createElementFromHTML<HTMLButtonElement>(html`
        <button type="button" class="citation-type-tab" role="radio" aria-checked="${t === state.type ? 'true' : 'false'}">
          ${htmlRaw(svg(typeIcons[t], 16))}<span>${citationText(`type_${t}`)}</span>
        </button>
      `);
      tab.addEventListener('click', () => {
        if (t === state.type) return;
        // carry what the writer already typed that the other type also has
        for (const [k, v] of Object.entries(state.values[state.type]) as Array<[keyof CitationFields, string]>) {
          if (v && typeFields[t].some((spec) => spec.key === k) && !state.values[t][k]) state.values[t][k] = v;
        }
        state.type = t;
        renderPicker();
        renderFields();
        // the tab was rendered again: give the focus to the new one
        picker.querySelector<HTMLButtonElement>('[aria-checked="true"]')?.focus();
      });
      picker.append(tab);
    }
  }

  notice.querySelector('.citation-dialog-notice-undo').addEventListener('click', () => {
    if (!state.notice) return;
    const {undo} = state.notice;
    state.notice = null;
    lookupSeq++; // a pending lookup is for the switched type
    lastLookup = '';
    status.hidden = true;
    state.values[undo.type] = undo.values;
    state.type = undo.type;
    renderPicker();
    renderFields();
  });

  const locationInput = dialog.querySelector<HTMLInputElement>('.citation-field-location input');
  locationInput.value = state.location;
  locationInput.addEventListener('input', () => {
    state.location = locationInput.value;
    update();
  });

  // what Save writes when nothing changed: then the footnote is left as it is, byte for byte
  // (a multi-line one keeps its lines, CI review #1)
  const initialText = editing ? citationMarkdown() : '';
  submit.addEventListener('click', () => {
    if (missingRequiredFields(state.type, currentFields()).length) return;
    const text = citationMarkdown();
    close();
    if (editing && text === initialText) return;
    if (!editing) {
      insertFootnote(editor, opts.from, opts.to, label, text);
      return;
    }
    const md = stripWidgetPlaceholders(editor.getMarkdown());
    setMarkdownKeepingUse(editor, replaceFootnoteDefinition(md, editing.label, text), editing.label, editing.index, opts.to);
  });

  dialog.querySelector('[data-action="remove"]')?.addEventListener('click', () => {
    close();
    const md = stripWidgetPlaceholders(editor.getMarkdown());
    setMarkdownKeepingUse(editor, removeFootnoteReference(md, editing.label, editing.index), null, 0, opts.from);
  });

  renderPicker();
  renderFields();
  document.body.append(dialog);
  // a query (the link tool's "Add citation") is looked up at once
  if (query && !editing) runLookup(query);
  dialog.querySelector<HTMLInputElement>('.citation-dialog-fields input')?.focus();
}

// openCiteTool is the toolbar's Cite button and its shortcut: the citation goes after the
// selection (or at the caret).
export function openCiteTool(editor: ToolsEditor, opts?: CiteOptions): void {
  if (!opts) {
    const {to} = currentView(editor).state.selection;
    opts = {from: to, to};
  }
  if (!opts.edit && isInCode(editor, opts.from)) {
    // "[^1]" in code is text: the citation would never render
    showErrorToast(citationText('in_code'));
    return;
  }
  openCiteDialog(editor, opts);
}

// countVisualReferencesBefore counts the uses of "[^label]" before pos in the Visual editor's
// document as the Markdown has them: the text of code blocks and of inline code (which has no
// backticks here) is left out, as removeFootnoteReference leaves it out (CI review #2).
function countVisualReferencesBefore(view: any, pos: number, label: string): number {
  let n = 0;
  view.state.doc.descendants((node: any, nodePos: number) => {
    if (nodePos >= pos || node.type.spec.code) return false;
    if (!node.isTextblock) return true;
    let text = '';
    let start = nodePos + 1;
    for (let i = 0; i < node.childCount && start < pos; i++) {
      const child = node.child(i);
      const t = child.isText ? child.text.slice(0, pos - start) : '￼';
      const code = (child.marks ?? []).some((m: any) => m.type.spec.code || m.type.name === 'code');
      text += code ? ' '.repeat(t.length) : t;
      start += child.nodeSize;
    }
    n += countReferencesBefore(text, label);
    return false;
  });
  return n;
}

// citationUseAt returns the "[^label]" use the document position pos is on, with its index
// among the label's uses, or null.
export function citationUseAt(editor: ToolsEditor, pos: number): {label: string, index: number, from: number, to: number} | null {
  const view = currentView(editor);
  const $pos = view.state.doc.resolve(pos);
  if ($pos.parent.type.spec.code || isInCode(editor, pos)) return null;
  const line = $pos.parent.textBetween(0, $pos.parent.content.size, undefined, '￼');
  const ref = referenceAt(line, $pos.parentOffset);
  if (!ref) return null;
  const from = pos - $pos.parentOffset + ref.start;
  const to = from + (ref.end - ref.start);
  if (editor.isMarkdownMode()) {
    // the use's index among the label's uses, counted as the Markdown counts them (CI review #2)
    return {label: ref.label, index: countReferencesBefore(textBefore(view, from), ref.label), from, to};
  }
  // The Visual text has no backslashes: "\[^1]" shows as "[^1]". While the writer has made no
  // Visual edit, the use is found in the source text, where an escaped one is no use (review
  // of 2026-12-14, #7); after one, the Visual document's own count is the best there is.
  const spliced = pristineOffsetOfVisual(editor, from);
  if (spliced) {
    const {source, offset} = spliced;
    let backslashes = 0;
    for (let i = offset - 1; i >= 0 && source[i] === '\\'; i--) backslashes++;
    if (source[offset] !== '[' || backslashes % 2 === 1) return null;
    return {label: ref.label, index: countReferencesBefore(source.slice(0, offset), ref.label), from, to};
  }
  return {label: ref.label, index: countVisualReferencesBefore(view, from, ref.label), from, to};
}

// installCitationEditing opens "Edit citation [n]" when the writer clicks a "[^n]" of a source
// the article defines (Figma note 7017:83541: "clicking [8] opens the same window").
export function installCitationEditing(editor: ToolsEditor, container: HTMLElement): void {
  container.addEventListener('click', (e) => {
    if (e.button !== 0 || e.shiftKey || e.ctrlKey || e.metaKey || e.altKey) return;
    const view = currentView(editor);
    if (!view.dom.contains(e.target as Node)) return;
    // after ProseMirror has put the caret where the click was
    setTimeout(() => {
      const {from, to} = view.state.selection;
      if (from !== to) return;
      const use = citationUseAt(editor, from);
      // only strictly inside: before or after it, the caret just goes there (review #9)
      if (!use || from <= use.from || from >= use.to) return;
      if (!footnoteDefinitions(stripWidgetPlaceholders(editor.getMarkdown())).has(use.label)) return;
      openCiteTool(editor, {from: use.from, to: use.to, edit: {label: use.label, index: use.index}});
    }, 0);
  });
}
