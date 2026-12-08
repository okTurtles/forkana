// Citations of external sources (issue #399).
//
// A citation is a Markdown footnote: "[^1]" in the text, and its definition "[^1]: …" whose
// text is the citation in a readable, Wikipedia-like form that the Cite dialog writes:
//
//   website  Author, First (23 August 2023). ["Title"](https://…). *Website*. Retrieved 1 October 2026.
//   news     the same, with the publication
//   journal  Team (1970). "Article title". *Science*. 167 (3918): 449–458. doi:[10.1126/…](https://doi.org/10.1126/…).
//   book     Chaikin, Andrew (1994). *A Man on the Moon* (1st ed.). Viking. ISBN 978-0-670-81446-6.
//   other    the citation as written, and its link if any
//
// Nothing else is stored: the type of a source shown to readers is read back from that text
// (classifyCitation) with the same rules the Cite dialog uses to guess it from what is pasted
// (detectSourceType): a DOI means Journal, an ISBN means Book, a known news site means News,
// any other link means Website.

import newsHosts from '../../../../services/citation/news_hosts.json' with {type: 'json'};

export type SourceType = 'website' | 'news' | 'journal' | 'book' | 'other';
export const sourceTypes: SourceType[] = ['website', 'news', 'journal', 'book', 'other'];

// The types the citation dialog offers (#158, "Type of source" 7036:62858): News is a website
// with its publication there; readers still see news sites as News (classifyCitation).
export type PickerType = 'website' | 'journal' | 'book' | 'other';
export const pickerTypes: PickerType[] = ['website', 'journal', 'book', 'other'];

export function pickerTypeOf(type: SourceType): PickerType {
  return type === 'news' ? 'website' : type;
}

const newsHostSet = new Set<string>(newsHosts);

// isNewsHost reports whether the host (or one of its parent domains) is a known news site.
export function isNewsHost(host: string): boolean {
  let h = host.toLowerCase();
  while (h) {
    if (newsHostSet.has(h)) return true;
    const dot = h.indexOf('.');
    if (dot < 0) break;
    h = h.slice(dot + 1);
  }
  return false;
}

const doiRe = /\b(10\.\d{4,9}\/[^\s"<>]+)/;

// normalizeDOI returns the DOI of a bare DOI, "doi:…" or a doi.org URL, or "".
export function normalizeDOI(s: string): string {
  let v = s.trim();
  const m = /^https?:\/\/(?:dx\.)?doi\.org\/(.+)$/i.exec(v);
  if (m) {
    try {
      v = decodeURIComponent(m[1]);
    } catch {
      v = m[1];
    }
  }
  v = v.replace(/^doi:\s*/i, '');
  const d = doiRe.exec(v);
  if (!d || d.index !== 0) return '';
  return d[1].replace(/[.,;]+$/, '');
}

// normalizeISBN returns the ISBN-10 or ISBN-13 of s without separators if its check digit is
// valid, or "" (the same rule as services/citation.NormalizeISBN).
export function normalizeISBN(s: string): string {
  const m = /^(?:isbn(?:-1[03])?:?\s*)?([0-9][0-9\- ]{8,15}[0-9X])$/i.exec(s.trim());
  if (!m) return '';
  const isbn = m[1].replace(/[- ]/g, '').toUpperCase();
  if (isbn.length === 10) {
    let sum = 0;
    for (let i = 0; i < 10; i++) {
      const c = isbn[i];
      if (c === 'X' && i !== 9) return '';
      sum += (10 - i) * (c === 'X' ? 10 : Number(c));
    }
    return sum % 11 === 0 ? isbn : '';
  }
  if (isbn.length === 13 && !isbn.includes('X')) {
    let sum = 0;
    for (let i = 0; i < 13; i++) sum += (i % 2 ? 3 : 1) * Number(isbn[i]);
    return sum % 10 === 0 ? isbn : '';
  }
  return '';
}

export function parseHttpURL(s: string): URL | null {
  try {
    const u = new URL(s.trim());
    return (u.protocol === 'http:' || u.protocol === 'https:') && u.host ? u : null;
  } catch {
    return null;
  }
}

// detectSourceType guesses the type of the source a writer pasted: a DOI means Journal, an
// ISBN means Book, a known news site means News, and any other URL is Website. It is null
// for anything else.
export function detectSourceType(query: string): SourceType | null {
  if (normalizeDOI(query)) return 'journal';
  if (normalizeISBN(query)) return 'book';
  const u = parseHttpURL(query);
  if (!u) return null;
  return isNewsHost(u.hostname) ? 'news' : 'website';
}

// The fields of the Add citation dialog; all are plain text.
export type CitationFields = {
  url?: string,
  title?: string,
  site?: string, // the website, or the news publication
  authors?: string, // "Last, First; Last, First"
  published?: string, // a date: "2023-08-23", "23 August 2023", "1970"…
  journal?: string,
  volumeIssue?: string, // "167 / 3918"
  pages?: string,
  doi?: string,
  isbn?: string,
  publisher?: string,
  edition?: string,
  link?: string,
  citation?: string, // "other": the citation as written
  location?: string, // where in the source: "p. 42"
  retrieved?: string, // a website's "Retrieved" date; today when empty
};

// requiredFields are the fields marked "*" in the dialog: only what a reader needs to find
// the source.
export const requiredFields: Record<SourceType, Array<keyof CitationFields>> = {
  website: ['url'],
  news: ['url', 'site'],
  journal: ['doi'],
  book: ['title', 'authors'],
  other: ['citation'],
};

export function missingRequiredFields(type: SourceType, fields: CitationFields): Array<keyof CitationFields> {
  return requiredFields[type].filter((f) => !fields[f]?.trim());
}

const months = ['January', 'February', 'March', 'April', 'May', 'June', 'July', 'August', 'September', 'October', 'November', 'December'];

// formatCitationDate writes an ISO date the way a citation does ("23 August 2023",
// "August 2023", "2023"); any other text is kept as written.
export function formatCitationDate(s: string): string {
  const v = s.trim();
  let m = /^(\d{4})-(\d{2})-(\d{2})(?:T.*)?$/.exec(v);
  if (m) return `${Number(m[3])} ${months[Number(m[2]) - 1] ?? m[2]} ${m[1]}`;
  m = /^(\d{4})-(\d{2})$/.exec(v);
  if (m) return `${months[Number(m[2]) - 1] ?? m[2]} ${m[1]}`;
  return v;
}

export function todayCitationDate(now: Date = new Date()): string {
  return `${now.getDate()} ${months[now.getMonth()]} ${now.getFullYear()}`;
}

// yearOf returns the year of a date written in any of the forms above.
export function yearOf(s: string): string {
  return /\b(1[5-9]\d\d|2\d\d\d)\b/.exec(s)?.[1] ?? s.trim();
}

// escapeMarkdownText escapes the characters that would turn plain text into Markdown, and
// keeps the citation on one line (a footnote definition is one line).
export function escapeMarkdownText(s: string): string {
  // "$" is inline math, "~" strikethrough and "&" starts an entity
  return s.replace(/\s+/g, ' ').trim().replace(/([\\`*_[\]<>|$~&])/g, '\\$1');
}

// markdownDestination writes a URL as a link destination.
export function markdownDestination(url: string): string {
  const u = url.trim();
  return /[\s()<>]/.test(u) ? `<${u.replace(/[<>]/g, encodeURIComponent)}>` : u;
}

function authorsText(authors: string | undefined): string {
  return (authors ?? '').split(';').map((a) => a.trim()).filter(Boolean).join('; ');
}

function sentence(s: string): string {
  const t = s.trim();
  return !t || /[.!?]$/.test(t) ? t : `${t}.`;
}

// formatCitation returns the Markdown text of a citation, the text of its footnote definition.
export function formatCitation(type: SourceType, f: CitationFields, today: string = todayCitationDate()): string {
  const authors = escapeMarkdownText(authorsText(f.authors));
  const parts: string[] = [];
  switch (type) {
    case 'website':
    case 'news': {
      const url = (f.url ?? '').trim();
      const titleText = escapeMarkdownText(f.title?.trim() || url);
      const title = url ? `["${titleText}"](${markdownDestination(url)})` : `"${titleText}"`;
      const date = f.published?.trim() ? escapeMarkdownText(formatCitationDate(f.published)) : '';
      if (authors) parts.push(date ? `${authors} (${date}).` : sentence(authors));
      parts.push(`${title}.`);
      if (f.site?.trim()) parts.push(`*${escapeMarkdownText(f.site)}*.`);
      if (!authors && date) parts.push(`${date}.`);
      parts.push(`Retrieved ${f.retrieved?.trim() ? escapeMarkdownText(formatCitationDate(f.retrieved)) : today}.`);
      break;
    }
    case 'journal': {
      const doi = normalizeDOI(f.doi ?? '') || '';
      const url = (f.url ?? '').trim() || (doi ? '' : parseHttpURL(f.doi ?? '')?.href ?? '');
      const year = f.published?.trim() ? escapeMarkdownText(yearOf(f.published)) : '';
      if (authors) parts.push(year ? `${authors} (${year}).` : sentence(authors));
      const titleText = escapeMarkdownText(f.title ?? '');
      if (titleText) parts.push(url ? `["${titleText}"](${markdownDestination(url)}).` : `"${titleText}".`);
      if (f.journal?.trim()) parts.push(`*${escapeMarkdownText(f.journal)}*.`);
      const [volume, issue] = (f.volumeIssue ?? '').split('/').map((s) => escapeMarkdownText(s));
      let where = volume ?? '';
      if (issue) where += ` (${issue})`;
      if (f.pages?.trim()) where += `${where ? ': ' : ''}${escapeMarkdownText(f.pages).replace(/-/g, '–')}`;
      if (where.trim()) parts.push(`${where.trim()}.`);
      if (!authors && year) parts.push(`${year}.`);
      if (doi) parts.push(`doi:[${escapeMarkdownText(doi)}](${markdownDestination(`https://doi.org/${doi}`)}).`);
      break;
    }
    case 'book': {
      const year = f.published?.trim() ? escapeMarkdownText(yearOf(f.published)) : '';
      if (authors) parts.push(year ? `${authors} (${year}).` : sentence(authors));
      const link = (f.link ?? '').trim();
      const titleText = `*${escapeMarkdownText(f.title ?? '')}*`;
      let title = link ? `[${titleText}](${markdownDestination(link)})` : titleText;
      // "2nd ed.", "2nd edition" → "2nd"; "Revised" stays
      const edition = escapeMarkdownText(f.edition ?? '').replace(/\s*\b(?:ed\.?|edition)$/i, '');
      if (edition) title += ` (${edition} ed.)`;
      parts.push(`${title}.`);
      if (f.publisher?.trim()) parts.push(sentence(escapeMarkdownText(f.publisher)));
      if (!authors && year) parts.push(`${year}.`);
      const isbn = (f.isbn ?? '').trim().replace(/^isbn(?:-1[03])?:?\s*/i, '');
      if (isbn) parts.push(`ISBN ${escapeMarkdownText(isbn)}.`);
      break;
    }
    default: {
      parts.push(sentence(escapeMarkdownText(f.citation ?? '')));
      const link = (f.link ?? '').trim();
      if (parseHttpURL(link)) parts.push(`<${link.replace(/[<>\s]/g, encodeURIComponent)}>`);
    }
  }
  if (f.location?.trim()) parts.push(sentence(escapeMarkdownText(f.location)));
  return escapeBlockStart(parts.filter(Boolean).join(' '));
}

// escapeBlockStart escapes what would make the start of a footnote definition, which is block
// content, a list or a heading: "1984. Letters", "- Notes", "# 12 Report".
function escapeBlockStart(s: string): string {
  return s.replace(/^(\d+)([.)])(?=\s|$)/, '$1\\$2').replace(/^([-+#=])/, '\\$1');
}

// ---------- reading a citation back (#158: "Edit citation [n]") ----------

const unescapeMarkdown = (s: string) => s.replace(/\\(.)/g, '$1');
const destination = (s: string) => (s.startsWith('<') && s.endsWith('>') ? s.slice(1, -1) : s);
// a sentence's text without the period formatCitation added
const withoutPeriod = (s: string) => s.replace(/\.$/, '');

// a quoted title may hold quotes (escapeMarkdownText leaves them): linked, it ends at '"](';
// plain, at the first '"' that ends the sentence (review #8)
const LINKED_QUOTED = String.raw`"((?:[^\]\\]|\\.)*)"`;
const PLAIN_QUOTED = String.raw`"(.*?)"`;
const DEST = String.raw`(<[^>]*>|[^)\s]*)`;
const EMPH = String.raw`\*((?:[^*\\]|\\.)+)\*`;
// "Authors (date). " or "Authors. " before a title (which starts with ", [ or *)
const authorsDateRe = /^([^"[*]+?) \(([^()]*)\)\. /;
const authorsRe = /^([^"[*(]+?)\. (?=["[*])/;
const quotedTitleRe = new RegExp(String.raw`^(?:\[${LINKED_QUOTED}\]\(${DEST}\)|${PLAIN_QUOTED})\.(?: |$)`);
const emphRe = new RegExp(String.raw`^${EMPH}\.(?: |$)`);
const bookTitleRe = new RegExp(String.raw`^(?:\[${EMPH}\]\(${DEST}\)|${EMPH})(?: \(([^)]*?) ed\.\))?\.(?: |$)`);

// what "Where in the source" usually starts with: a page, a chapter, a section, a timestamp…
// It tells a location from the free text before it (a publisher, an Other citation), which the
// output alone can't (CI review #8).
const LOCATOR_ALTS = String.raw`pp?\.|§|ch(?:ap(?:ter)?)?\.? |sec(?:tion)?\.? |para(?:graph)?\.? |vol\.|fig(?:ure)?\.? |col\.|loc\.|line |l\. |n\. |\d{1,2}:\d{2}`;
const LOCATOR = `(?:${LOCATOR_ALTS})`;
const locatorRe = new RegExp(`^${LOCATOR}`, 'i');
// a date's text: a period is part of it after a month's abbreviation ("6 Feb. 2008", CI review #11)
const DATE_CHAR = String.raw`(?:[^.]|(?<=\b[A-Z][a-z]{2,3})\.(?= \d))`;

type Cursor = {rest: string, fields: CitationFields};

function takeAuthors(c: Cursor): boolean {
  let m = authorsDateRe.exec(c.rest);
  if (m) {
    c.fields.authors = unescapeMarkdown(m[1]);
    c.fields.published = unescapeMarkdown(m[2]);
    c.rest = c.rest.slice(m[0].length);
    return true;
  }
  m = authorsRe.exec(c.rest);
  if (m) {
    c.fields.authors = unescapeMarkdown(m[1]);
    c.rest = c.rest.slice(m[0].length);
    return true;
  }
  return false;
}

function take(c: Cursor, re: RegExp): RegExpExecArray | null {
  const m = re.exec(c.rest);
  if (m) c.rest = c.rest.slice(m[0].length);
  return m;
}

function parseWebsite(text: string): CitationFields | null {
  const c: Cursor = {rest: text, fields: {}};
  const hasAuthors = takeAuthors(c);
  const t = take(c, quotedTitleRe);
  if (!t) return null;
  if (t[2] !== undefined) {
    c.fields.url = destination(t[2]);
    const title = unescapeMarkdown(t[1]);
    if (title !== c.fields.url) c.fields.title = title;
  } else {
    c.fields.title = unescapeMarkdown(t[3]);
  }
  const site = take(c, emphRe);
  if (site) c.fields.site = unescapeMarkdown(site[1]);
  if (!hasAuthors) {
    const date = take(c, new RegExp(String.raw`^((?:(?!Retrieved )${DATE_CHAR})+)\. `));
    if (date) c.fields.published = unescapeMarkdown(date[1]);
  }
  const retrieved = take(c, new RegExp(String.raw`^Retrieved (${DATE_CHAR}+)\.(?: |$)`));
  if (!retrieved) return null;
  c.fields.retrieved = unescapeMarkdown(retrieved[1]);
  if (c.rest) c.fields.location = unescapeMarkdown(withoutPeriod(c.rest));
  return c.fields;
}

function parseJournal(text: string): CitationFields | null {
  const c: Cursor = {rest: text, fields: {}};
  const hasAuthors = takeAuthors(c);
  if (hasAuthors && c.fields.published) c.fields.published = yearOf(c.fields.published);
  const t = take(c, quotedTitleRe);
  if (t) {
    c.fields.title = unescapeMarkdown(t[1] ?? t[3]);
    if (t[2] !== undefined) c.fields.url = destination(t[2]);
  }
  const journal = take(c, emphRe);
  if (journal) c.fields.journal = unescapeMarkdown(journal[1]);
  // "167 (3918): 449–458", then the year when there are no authors
  if (!c.rest.startsWith('doi:') && !(!hasAuthors && /^\d{4}\.(?: |$)/.test(c.rest))) {
    const where = take(c, /^([^.]*)\.(?: |$)/);
    if (where) {
      const text = unescapeMarkdown(where[1]);
      const w = /^([^\s(:]*)(?: ?\(([^)]*)\))?:? ?(.*)$/.exec(text);
      if (/^[^\s(:]*[–,-]/.test(text) && !w?.[2]) {
        // pages only ("449–458"): a volume is one number (CI review #8)
        c.fields.pages = text;
      } else if (w) {
        if (w[1] || w[2]) c.fields.volumeIssue = w[2] ? `${w[1]} / ${w[2]}` : w[1];
        if (w[3]) c.fields.pages = w[3];
      }
    }
  }
  if (!hasAuthors) {
    const year = take(c, /^(\d{4})\.(?: |$)/);
    if (year) c.fields.published = year[1];
  }
  const doi = take(c, /^doi:\[((?:[^\]\\]|\\.)*)\]\((?:<[^>]*>|[^)\s]*)\)\.(?: |$)/);
  if (doi) {
    c.fields.doi = unescapeMarkdown(doi[1]);
  } else if (c.fields.url && c.fields.journal) {
    // a journal article cited by its link: the dialog's "DOI or link" holds it (CI review #9)
    c.fields.doi = c.fields.url;
    delete c.fields.url;
  } else {
    return null;
  }
  if (c.rest) c.fields.location = unescapeMarkdown(withoutPeriod(c.rest));
  return c.fields;
}

function parseBook(text: string): CitationFields | null {
  const c: Cursor = {rest: text, fields: {}};
  const hasAuthors = takeAuthors(c);
  if (hasAuthors && c.fields.published) c.fields.published = yearOf(c.fields.published);
  const t = take(c, bookTitleRe);
  if (!t) return null;
  c.fields.title = unescapeMarkdown(t[1] ?? t[3]);
  if (t[2] !== undefined) c.fields.link = destination(t[2]);
  if (t[4]) c.fields.edition = unescapeMarkdown(t[4]);
  // the publisher: up to the year (without authors), the ISBN, where in the source or the end
  if (c.rest && !c.rest.startsWith('ISBN ') && !locatorRe.test(c.rest) && !(!hasAuthors && /^\d{4}\./.test(c.rest))) {
    const publisher = take(c, new RegExp(String.raw`^(.*?)\.(?: |$)(?=ISBN |\d{4}\.|${LOCATOR_ALTS}|$)`, 'i'));
    if (publisher) c.fields.publisher = unescapeMarkdown(publisher[1]);
  }
  if (!hasAuthors) {
    const year = take(c, /^(\d{4})\.(?: |$)/);
    if (year) c.fields.published = year[1];
  }
  // an ISBN may be written with spaces (CI review #10)
  const isbn = take(c, /^ISBN (.+?)\.(?: |$)/);
  if (isbn) c.fields.isbn = unescapeMarkdown(isbn[1]);
  if (c.rest) c.fields.location = unescapeMarkdown(withoutPeriod(c.rest));
  return c.fields;
}

// decodeAutolink undoes only what formatCitation encodes in "<link>": "<", ">" and white space.
// Any other "%" is the link's own (decodeURIComponent would throw on "50%off", review #1).
function decodeAutolink(link: string): string {
  return link.replace(/%(?:3C|3E|20|09|0A|0B|0C|0D)/gi, (e) => decodeURIComponent(e));
}

function parseOther(text: string): CitationFields {
  const m = /^(.*?) <(https?:[^>\s]+)>(?: (.*))?$/.exec(text);
  if (m) {
    const f: CitationFields = {citation: unescapeMarkdown(withoutPeriod(m[1])), link: decodeAutolink(m[2])};
    if (m[3]) f.location = unescapeMarkdown(withoutPeriod(m[3]));
    return f;
  }
  // without a link, a last sentence that reads as a location is one (CI review #8)
  const l = new RegExp(String.raw`^(.*\.) (${LOCATOR}.*)$`, 'i').exec(text);
  if (l) return {citation: unescapeMarkdown(withoutPeriod(l[1])), location: unescapeMarkdown(withoutPeriod(l[2]))};
  return {citation: unescapeMarkdown(withoutPeriod(text))};
}

export type ParsedCitation = {
  type: PickerType,
  fields: CitationFields,
  // the fields write the citation back as it is: Save without changes leaves it unchanged
  exact: boolean,
};

// parseCitation reads the fields of a citation (the text of its footnote definition) back from
// the forms formatCitation writes. A citation in another form opens as Other, with its
// Markdown as the citation: exact is then false, and formatHandWrittenCitation writes it back.
export function parseCitation(markdown: string): ParsedCitation {
  const text = markdown.trim();
  const attempts: Array<[PickerType, (s: string) => CitationFields | null]> = [];
  // a journal has its DOI, or a linked title and its journal without one (CI review #9)
  if (/\bdoi:\[/.test(text) || !/\bRetrieved /.test(text)) attempts.push(['journal', parseJournal]);
  if (/\bRetrieved [^.]+\./.test(text)) attempts.push(['website', parseWebsite]);
  attempts.push(['book', parseBook], ['other', parseOther]);
  for (const [type, parse] of attempts) {
    const fields = parse(text);
    if (!fields) continue;
    if (formatCitation(type, fields, '') === text) return {type, fields, exact: true};
  }
  return {type: 'other', fields: {citation: text}, exact: false};
}

// formatHandWrittenCitation writes back an Other citation parseCitation could not read: its
// text stays the writer's Markdown (links, emphasis), and the link and where in the source
// are added as formatCitation adds them (review #7). Unchanged, it is the text as it was.
export function formatHandWrittenCitation(f: CitationFields): string {
  // as written: only trimmed (two spaces in inline code are content, CI review #1)
  const parts = [(f.citation ?? '').trim()];
  const link = (f.link ?? '').trim();
  if (parseHttpURL(link)) parts.push(`<${link.replace(/[<>\s]/g, encodeURIComponent)}>`);
  if (f.location?.trim()) parts.push(sentence(escapeMarkdownText(f.location)));
  return parts.filter(Boolean).join(' ');
}

// A citation as readers see it, read from its rendered HTML.
export type CitationInfo = {
  type: SourceType,
  publisher: string, // "" when it cannot be told
  sourceURL: string, // the first link leaving Forkana, "" if none
  archived: boolean,
};

function firstExternalLink(el: Element): HTMLAnchorElement | null {
  for (const a of el.querySelectorAll<HTMLAnchorElement>('a[href]')) {
    if (a.classList.contains('footnote-backref')) continue;
    const u = parseHttpURL(a.href);
    if (u && u.origin !== window.location.origin) return a;
  }
  return null;
}

// bookPublisher reads the publisher of a rendered book citation, "Author (1994). *Title*
// (1st ed.). Publisher. ISBN …" or, without authors, "*Title*. Publisher. 1994. ISBN …": what
// follows the title (in italics, maybe linked) and its edition, up to the ISBN and without the
// year. "" when there is none.
function bookPublisher(el: Element): string {
  const em = el.querySelector('em');
  if (!em) return '';
  const link = em.closest('a');
  const title = link && el.contains(link) ? link : em;
  const range = document.createRange();
  range.setStartAfter(title);
  range.setEnd(el, el.childNodes.length);
  const after = range.toString().split(/\bISBN\b/)[0];
  return after
    .replace(/^\s*\([^)]*\)/, '') // the edition
    .replace(/^\s*\.\s*/, '')
    .trim()
    .replace(/\.$/, '')
    .replace(/(?:^|\.\s+)\d{4}$/, '') // the year, when there are no authors
    .trim();
}

// classifyCitation reads the type, publisher and source link of a rendered citation (the
// content of a reference, without its back-links).
export function classifyCitation(el: Element): CitationInfo {
  const text = el.textContent ?? '';
  const link = firstExternalLink(el);
  const linkURL = link ? parseHttpURL(link.href) : null;
  let type: SourceType = 'other';
  const doiLink = Array.from(el.querySelectorAll<HTMLAnchorElement>('a[href]')).some((a) => /^https?:\/\/(dx\.)?doi\.org\//i.test(a.href));
  if (doiLink || /\bdoi:\s*10\./i.test(text)) type = 'journal';
  else if (/\bISBN[\s:]/.test(text)) type = 'book';
  else if (linkURL && isNewsHost(linkURL.hostname)) type = 'news';
  else if (linkURL) type = 'website';

  let publisher = '';
  if (type === 'book') {
    publisher = bookPublisher(el);
  } else {
    for (const em of el.querySelectorAll('em')) {
      if (em.closest('a')) continue; // a linked title, not the publisher
      publisher = em.textContent?.trim() ?? '';
      if (publisher) break;
    }
  }
  if (!publisher && linkURL && type !== 'other') publisher = linkURL.hostname.replace(/^www\./, '');

  return {
    type,
    publisher,
    sourceURL: link?.href ?? '',
    archived: /\barchived\b/i.test(text),
  };
}
