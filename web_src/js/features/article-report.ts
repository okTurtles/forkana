import {registerGlobalEventFunc} from '../modules/observer.ts';
import {GET, POST} from '../modules/fetch.ts';
import {reportMessages, t, tn, type ReportMessageKey} from './article-report-i18n.ts';

/* #539: the report form of an article (custom/templates/shared/repo/report_dialog.tmpl),
   opened by the "…" menu's Report. When it opens it reads the article's parts and the
   reasons from GET {article}/-/report/form (routers/web/moderation/report.go), and it posts
   the report to POST {article}/-/report. On a phone (the Article view's phone layout) the
   dialog is a bottom sheet, and its "Which part?" list replaces the form in the sheet. */

// an explanation's length limit (MaxExplanationLength, services/moderation/report.go), in
// characters; maxlength counts UTF-16 units, which is at least as strict
export const maxExplanationLength = 2000;

// one choice of "Which part?" (moderation_service.ArticlePart)
export type ArticlePart = {id: string, kind: 'intro' | 'section' | 'whole', title: string};

// one reason, its name and description in the reader's language (ReportFormReason)
export type ReportReason = {key: string, group: string, name: string, description: string};

// GET {article}/-/report/form (ReportFormResponse)
export type ReportFormData = {commit_sha: string, parts: ArticlePart[], reasons: ReportReason[]};

// POST {article}/-/report (ReportResponse)
export type ReportResponse = {
  status: 'filed' | 'existing' | 'already_reported',
  submission_id?: number,
  part: ArticlePart,
  filed: string[] | null,
  repeated: string[] | null,
  opened: string[] | null,
  joined: string[] | null,
  // the reader's reports so far, this one included (left out when the server couldn't count)
  counts?: ReportCounts | null,
};

export type ReportCounts = {filed: number, upheld: number};

// countsLine is the start of the confirmation's closing line, "Your reports: N filed · M
// upheld." (8159:1288), or '' without counts.
export function countsLine(counts?: ReportCounts | null): string {
  if (!counts) return '';
  return t('moderation.report.done_counts',
    tn(counts.filed, 'moderation.report.done_filed_1', 'moderation.report.done_filed_n', counts.filed),
    tn(counts.upheld, 'moderation.report.done_upheld_1', 'moderation.report.done_upheld_n', counts.upheld));
}

// what the reader filled in: the part chosen, and each ticked reason with its explanation
export type ReportDraft = {part: ArticlePart | null, reasons: Array<{key: string, explanation: string}>};

// partLabel is the text of a part in "Which part?": a section's heading, or the name of the
// introduction or of the whole article.
export function partLabel(part: ArticlePart): string {
  if (part.kind === 'intro') return t('moderation.report.part_intro');
  if (part.kind === 'whole') return t('moderation.report.part_whole');
  return part.title;
}

// reasonMessage is the form's own text of a reason (its captions and placeholder,
// moderation.report.reason.<key>.*), or '' for a reason the form has none for.
export function reasonMessage(reason: string, kind: 'caption' | 'caption_short' | 'placeholder'): string {
  const key = `moderation.report.reason.${reason.replaceAll('-', '_')}.${kind}`;
  return hasMessage(key) ? t(key) : '';
}

function hasMessage(key: string): key is ReportMessageKey {
  return Object.hasOwn(reportMessages, key);
}

// validateDraft says what is missing before the report can be sent: the part, and the
// ticked reasons without an explanation (blank counts as none, as the server trims it).
export function validateDraft(draft: ReportDraft): {partMissing: boolean, explanationMissing: string[]} {
  return {
    partMissing: !draft.part,
    explanationMissing: draft.reasons.filter((r) => !r.explanation.trim()).map((r) => r.key),
  };
}

// reportBody is the request of POST {article}/-/report for a complete draft: the whole
// article, or a part ("section": a heading id or ":intro") at the commit its parts were
// read from.
export function reportBody(draft: ReportDraft, commitSha: string, clientToken: string): Record<string, unknown> {
  const reasons = draft.reasons.map((r) => ({reason: r.key, explanation: r.explanation.trim()}));
  if (!draft.part || draft.part.kind === 'whole') {
    return {client_token: clientToken, anchor: 'whole', reasons};
  }
  return {client_token: clientToken, anchor: 'section', section: draft.part.id, commit_sha: commitSha, reasons};
}

// reportedPart is how the confirmation names the part reported: a section by its heading, in
// quotes, the introduction and the whole article by their names.
export function reportedPart(part: ArticlePart): string {
  return part.kind === 'section' ? `“${part.title}”` : partLabel(part);
}

// reportedReasons are every reason the reader ticked, filed or not, in the form's order.
export function reportedReasons(result: ReportResponse, order: string[]): string[] {
  const keys = new Set([...(result.filed ?? []), ...(result.repeated ?? [])]);
  return [...order.filter((k) => keys.has(k)), ...Array.from(keys).filter((k) => !order.includes(k))];
}

// repeatNote says which reasons were not filed again, because the reader had already
// reported them on the part and they are still waiting; '' when every reason was filed.
// name gives a reason's name.
export function repeatNote(result: ReportResponse, name: (key: string) => string): string {
  const repeated = result.repeated ?? [];
  if (!repeated.length) return '';
  if (!(result.filed ?? []).length) {
    return tn(repeated.length, 'moderation.report.done_all_repeated_1', 'moderation.report.done_all_repeated_n');
  }
  const names = repeated.map((key) => `“${name(key)}”`);
  let list = names.join(', ');
  try {
    list = new Intl.ListFormat(document.documentElement.lang || 'en', {type: 'conjunction'}).format(names);
  } catch {}
  return tn(repeated.length, 'moderation.report.done_repeated_1', 'moderation.report.done_repeated_n', list);
}

// newClientToken returns a random UUID (version 4): the report's idempotency key, so a
// report sent twice (a retry after a network error) is filed once.
export function newClientToken(): string {
  if (typeof crypto.randomUUID === 'function') return crypto.randomUUID();
  // (randomUUID needs a secure context; an instance served over plain http has none)
  const bytes = crypto.getRandomValues(new Uint8Array(16));
  bytes[6] = (bytes[6] & 0x0f) | 0x40;
  bytes[8] = (bytes[8] & 0x3f) | 0x80;
  const hex = Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('');
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
}

function role<T extends HTMLElement>(root: ParentNode, name: string): T {
  return root.querySelector<T>(`[data-role="${name}"]`);
}

let idCounter = 0;

class ReportDialog {
  dialog: HTMLDialogElement;
  form: HTMLFormElement;
  select: HTMLButtonElement;
  selectText: HTMLElement;
  partsList: HTMLUListElement;
  partError: HTMLElement;
  sendError: HTMLElement;
  reasonsBox: HTMLElement;
  submit: HTMLButtonElement;
  data: ReportFormData | null = null;
  loading: Promise<void> | null = null;
  part: ArticlePart | null = null;
  clientToken = '';
  sending = false;
  // counts the openings of the form: an answer to a report sent from an earlier one is ignored
  generation = 0;

  constructor(dialog: HTMLDialogElement) {
    this.dialog = dialog;
    this.form = role(dialog, 'article-report-form');
    this.select = role(dialog, 'article-report-select');
    this.selectText = role(dialog, 'article-report-select-text');
    this.partsList = role(dialog, 'article-report-part-list');
    this.partError = role(dialog, 'article-report-part-error');
    this.sendError = role(dialog, 'article-report-send-error');
    this.reasonsBox = role(dialog, 'article-report-reasons');
    this.submit = role(dialog, 'article-report-submit');
    this.bind();
  }

  bind() {
    role(this.dialog, 'article-report-close').addEventListener('click', () => this.close());
    role(this.dialog, 'article-report-cancel').addEventListener('click', () => this.close());
    role(this.dialog, 'article-report-done-close').addEventListener('click', () => this.dialog.close());
    role(this.dialog, 'article-report-back').addEventListener('click', () => this.dialog.close());
    role(this.dialog, 'article-report-watch').addEventListener('click', () => this.watch());
    // the article's Watch control answers with a new control: follow its state, and after a
    // failed request (no new control) make the button usable again
    for (const event of ['htmx:afterSettle', 'htmx:afterRequest']) {
      document.addEventListener(event, () => {
        if (!role(this.dialog, 'article-report-done').hidden) this.updateWatch();
      });
    }
    role(this.dialog, 'article-report-part-back').addEventListener('click', () => this.closeParts(true));
    this.select.addEventListener('click', () => {
      if (this.partsList.hidden) this.openParts();
      else this.closeParts(true);
    });
    this.select.addEventListener('keydown', (e) => {
      if (e.key !== 'ArrowDown' && e.key !== 'ArrowUp') return;
      e.preventDefault();
      this.openParts();
    });
    this.partsList.addEventListener('click', (e) => {
      const option = (e.target as Element).closest<HTMLElement>('[role="option"]');
      if (option) this.choosePart(Number(option.getAttribute('data-index')));
    });
    this.partsList.addEventListener('keydown', (e) => this.onPartsKeydown(e));
    // a press outside the field closes its menu
    this.dialog.addEventListener('click', (e) => {
      if (!this.partsList.hidden && !(e.target as Element).closest('[data-role="article-report-part"]')) this.closeParts(false);
    });
    // Escape closes the menu first, then the form, but not while the report is being sent
    this.dialog.addEventListener('cancel', (e) => {
      if (this.sending) {
        e.preventDefault();
        return;
      }
      if (this.partsList.hidden) return;
      e.preventDefault();
      this.closeParts(true);
    });
    this.reasonsBox.addEventListener('change', (e) => {
      const box = e.target as HTMLInputElement;
      if (!box.matches('.article-report-checkbox')) return;
      const reason = box.closest<HTMLElement>('.article-report-reason');
      const explanation = reason.querySelector<HTMLElement>('.article-report-explanation');
      explanation.hidden = !box.checked;
      if (!box.checked) this.showExplanationError(reason, false);
      this.updateSubmit();
    });
    this.reasonsBox.addEventListener('input', (e) => {
      const area = e.target as HTMLTextAreaElement;
      if (area.matches('.article-report-textarea') && area.value.trim()) {
        this.showExplanationError(area.closest('.article-report-reason'), false);
      }
    });
    this.form.addEventListener('submit', (e) => {
      e.preventDefault();
      this.send();
    });
  }

  async open() {
    if (this.dialog.open) return;
    this.reset();
    this.dialog.showModal();
    this.lockPage();
    // the form starts on its first field, once it is available (the parts are loaded)
    const start = document.activeElement;
    await this.load();
    if (this.dialog.open && !this.select.disabled && (document.activeElement === start || !this.dialog.contains(document.activeElement))) {
      this.select.focus();
    }
  }

  // lockPage keeps the page behind the dialog from scrolling (as Fomantic's modals do, with
  // the same class), and fits a phone's sheet to the visible part of the screen, above the
  // keyboard, until the dialog closes, however it closes (close, Cancel, Escape, Back to
  // article, after the report is sent)
  lockPage() {
    for (const el of [document.documentElement, document.body]) el.classList.add('tw-overflow-hidden');
    const viewport = window.visualViewport;
    const fit = () => {
      if (!viewport) return;
      this.dialog.style.setProperty('--article-report-viewport', `${viewport.height}px`);
      const bottom = Math.max(0, window.innerHeight - viewport.height - viewport.offsetTop);
      this.dialog.style.setProperty('--article-report-bottom', `${bottom}px`);
    };
    fit();
    // (the visual viewport has no observer: its own events are the only way to follow it)
    // eslint-disable-next-line github/prefer-observers
    viewport?.addEventListener('resize', fit);
    // eslint-disable-next-line github/prefer-observers
    viewport?.addEventListener('scroll', fit);
    this.dialog.addEventListener('close', () => {
      viewport?.removeEventListener('resize', fit);
      viewport?.removeEventListener('scroll', fit);
      this.dialog.style.removeProperty('--article-report-viewport');
      this.dialog.style.removeProperty('--article-report-bottom');
      for (const el of [document.documentElement, document.body]) el.classList.remove('tw-overflow-hidden');
    }, {once: true});
  }

  // close closes the form, unless the report is being sent: it stays open until the answer
  // comes, so the same report can't be sent twice with two client tokens
  close() {
    if (!this.sending) this.dialog.close();
  }

  reset() {
    this.generation++;
    this.showDone(false);
    this.clientToken = newClientToken();
    this.sending = false;
    this.part = null;
    this.selectText.textContent = t('moderation.report.part_placeholder');
    this.selectText.setAttribute('data-empty', 'true');
    this.showPartError(false);
    this.showSendError('');
    this.closeParts(false);
    for (const reason of this.reasonsBox.querySelectorAll<HTMLElement>('.article-report-reason')) {
      reason.querySelector<HTMLInputElement>('.article-report-checkbox').checked = false;
      reason.querySelector<HTMLTextAreaElement>('.article-report-textarea').value = '';
      reason.querySelector<HTMLElement>('.article-report-explanation').hidden = true;
      this.showExplanationError(reason, false);
    }
    this.updateSubmit();
    this.renderParts();
    this.select.disabled = !this.data;
    this.form.scrollTop = 0;
    role(this.dialog, 'article-report-body').scrollTop = 0;
  }

  load(): Promise<void> {
    if (this.data) return Promise.resolve();
    this.loading ??= (async () => {
      const status = role(this.dialog, 'article-report-status');
      if (status) status.textContent = t('moderation.report.loading');
      try {
        const resp = await GET(this.dialog.getAttribute('data-form-url'));
        if (!resp.ok) throw new Error(resp.statusText);
        this.data = await resp.json();
        this.renderReasons();
        this.renderParts();
        this.select.disabled = false;
      } catch {
        if (status) status.textContent = t('moderation.report.load_failed');
      } finally {
        this.loading = null;
      }
    })();
    return this.loading;
  }

  renderReasons() {
    const template = role<HTMLTemplateElement>(this.dialog, 'article-report-reason-template');
    const nodes: HTMLElement[] = [];
    let group = '';
    for (const reason of this.data.reasons) {
      if (reason.group !== group) {
        group = reason.group;
        const heading = document.createElement('div');
        heading.className = 'article-report-group';
        const key = `help.report.group_${group}`;
        heading.textContent = hasMessage(key) ? t(key) : group;
        nodes.push(heading);
      }
      const row = (template.content.firstElementChild as HTMLElement).cloneNode(true) as HTMLElement;
      const id = `article-report-reason-${++idCounter}`;
      row.setAttribute('data-reason', reason.key);
      const box = row.querySelector<HTMLInputElement>('.article-report-checkbox');
      box.value = reason.key;
      box.id = id;
      box.setAttribute('aria-describedby', `${id}-caption ${id}-caption-short`);
      row.querySelector('.article-report-reason-name').textContent = reason.name;
      const caption = row.querySelector<HTMLElement>('.article-report-reason-caption');
      caption.id = `${id}-caption`;
      // (/form's description, the help page's longer text, only shows for a reason added on
      // the server before the form has its own caption for it)
      caption.textContent = reasonMessage(reason.key, 'caption') || reason.description;
      const short = row.querySelector<HTMLElement>('.article-report-reason-caption-short');
      short.id = `${id}-caption-short`;
      short.textContent = reasonMessage(reason.key, 'caption_short') || caption.textContent;
      const area = row.querySelector<HTMLTextAreaElement>('.article-report-textarea');
      area.maxLength = maxExplanationLength;
      area.placeholder = reasonMessage(reason.key, 'placeholder');
      area.setAttribute('aria-label', t('moderation.report.explanation_label', reason.name));
      const hint = row.querySelector<HTMLElement>('.article-report-explanation-caption');
      hint.id = `${id}-hint`;
      const error = row.querySelector<HTMLElement>('.article-report-validation');
      error.id = `${id}-error`;
      error.querySelector('span').textContent = t('moderation.report.explanation_missing', reason.name);
      area.setAttribute('aria-describedby', hint.id);
      nodes.push(row);
    }
    this.reasonsBox.replaceChildren(...nodes);
  }

  renderParts() {
    const parts = this.data?.parts ?? [];
    const items: HTMLElement[] = [];
    for (const [index, part] of parts.entries()) {
      if (part.kind === 'whole' && index > 0) {
        const divider = document.createElement('li');
        divider.className = 'article-report-part-list-divider';
        divider.setAttribute('role', 'presentation');
        divider.setAttribute('aria-hidden', 'true');
        items.push(divider);
      }
      const item = document.createElement('li');
      item.className = 'article-report-part-list-item';
      item.id = `article-report-part-${index}`;
      item.setAttribute('role', 'option');
      item.setAttribute('data-index', String(index));
      item.setAttribute('aria-selected', String(this.part?.id === part.id && this.part?.kind === part.kind));
      item.tabIndex = -1;
      item.textContent = partLabel(part);
      items.push(item);
    }
    this.partsList.replaceChildren(...items);
  }

  options(): HTMLElement[] {
    return Array.from(this.partsList.querySelectorAll<HTMLElement>('[role="option"]'));
  }

  openParts() {
    if (!this.data) return;
    this.renderParts();
    this.partsList.hidden = false;
    this.select.setAttribute('aria-expanded', 'true');
    this.dialog.classList.add('is-choosing-part');
    const options = this.options();
    (options.find((o) => o.getAttribute('aria-selected') === 'true') ?? options[0])?.focus();
  }

  closeParts(refocus: boolean) {
    if (this.partsList.hidden) return;
    this.partsList.hidden = true;
    this.select.setAttribute('aria-expanded', 'false');
    this.dialog.classList.remove('is-choosing-part');
    if (refocus) this.select.focus();
  }

  onPartsKeydown(e: KeyboardEvent) {
    const options = this.options();
    const current = options.indexOf(document.activeElement as HTMLElement);
    let next = -1;
    switch (e.key) {
      case 'ArrowDown': next = Math.min(current + 1, options.length - 1); break;
      case 'ArrowUp': next = Math.max(current - 1, 0); break;
      case 'Home': next = 0; break;
      case 'End': next = options.length - 1; break;
      case 'Enter':
      case ' ':
        e.preventDefault();
        if (current >= 0) this.choosePart(Number(options[current].getAttribute('data-index')));
        return;
      case 'Escape':
        e.preventDefault();
        e.stopPropagation();
        this.closeParts(true);
        return;
      case 'Tab':
        // (from the field, so that Tab and Shift+Tab go on from there)
        this.closeParts(true);
        return;
      default:
        return;
    }
    e.preventDefault();
    options[next]?.focus();
  }

  choosePart(index: number) {
    const part = this.data?.parts[index];
    if (!part) return;
    this.part = part;
    this.selectText.textContent = partLabel(part);
    this.selectText.removeAttribute('data-empty');
    this.showPartError(false);
    this.closeParts(true);
  }

  showPartError(show: boolean) {
    this.partError.hidden = !show;
    this.select.classList.toggle('is-invalid', show);
    this.select.setAttribute('aria-invalid', String(show));
    if (show) this.select.setAttribute('aria-describedby', 'article-report-part-error');
    else this.select.removeAttribute('aria-describedby');
  }

  // showSendError says why the report couldn't be sent ('' hides it)
  showSendError(message: string) {
    this.sendError.hidden = !message;
    this.sendError.querySelector('span').textContent = message;
  }

  showExplanationError(reason: HTMLElement, show: boolean) {
    const error = reason.querySelector<HTMLElement>('.article-report-validation');
    const hint = reason.querySelector<HTMLElement>('.article-report-explanation-caption');
    const area = reason.querySelector<HTMLTextAreaElement>('.article-report-textarea');
    error.hidden = !show;
    hint.hidden = show;
    area.classList.toggle('is-invalid', show);
    area.setAttribute('aria-invalid', String(show));
    area.setAttribute('aria-describedby', show ? error.id : hint.id);
  }

  tickedReasons(): HTMLElement[] {
    return Array.from(this.reasonsBox.querySelectorAll<HTMLElement>('.article-report-reason'))
      .filter((r) => r.querySelector<HTMLInputElement>('.article-report-checkbox').checked);
  }

  draft(): ReportDraft {
    return {
      part: this.part,
      reasons: this.tickedReasons().map((r) => ({
        key: r.getAttribute('data-reason'),
        explanation: r.querySelector<HTMLTextAreaElement>('.article-report-textarea').value,
      })),
    };
  }

  updateSubmit() {
    const ticked = this.tickedReasons().length > 0;
    this.dialog.classList.toggle('has-reason', ticked);
    this.submit.disabled = !ticked || this.sending;
    role<HTMLButtonElement>(this.dialog, 'article-report-cancel').disabled = this.sending;
    role<HTMLButtonElement>(this.dialog, 'article-report-close').disabled = this.sending;
  }

  async send() {
    if (this.sending || !this.data) return;
    const draft = this.draft();
    if (!draft.reasons.length) return;
    const {partMissing, explanationMissing} = validateDraft(draft);
    this.showPartError(partMissing);
    let firstInvalid: HTMLElement | null = partMissing ? this.select : null;
    for (const reason of this.tickedReasons()) {
      const missing = explanationMissing.includes(reason.getAttribute('data-reason'));
      this.showExplanationError(reason, missing);
      if (missing) firstInvalid ??= reason.querySelector('.article-report-textarea');
    }
    if (firstInvalid) {
      firstInvalid.focus();
      return;
    }

    const generation = this.generation;
    this.showSendError('');
    this.sending = true;
    this.updateSubmit();
    this.submit.setAttribute('aria-busy', 'true');
    try {
      const resp = await POST(this.dialog.getAttribute('data-report-url'), {
        data: reportBody(draft, this.data.commit_sha, this.clientToken),
      });
      if (generation !== this.generation) return;
      if (!resp.ok) {
        let message = resp.statusText || String(resp.status);
        try {
          message = (await resp.json()).errorMessage || message;
        } catch {}
        this.showSendError(t('moderation.report.submit_failed', message));
        return;
      }
      const result: ReportResponse = await resp.json();
      if (generation !== this.generation) return;
      this.sending = false;
      this.done(result);
    } catch (err) {
      // a network error: the same client token is sent again on the next try
      if (generation !== this.generation) return;
      this.showSendError(t('moderation.report.submit_failed', err instanceof Error ? err.message : String(err)));
    } finally {
      // (an answer to an earlier opening leaves the form of this one alone)
      if (generation === this.generation) {
        this.sending = false;
        this.submit.removeAttribute('aria-busy');
        this.updateSubmit();
      }
    }
  }

  // done shows the confirmation (#540) with the server's answer: the report was filed, was
  // already (a retry), or every reason was a repeat.
  done(result: ReportResponse) {
    const names = new Map(this.data.reasons.map((r) => [r.key, r.name]));
    const name = (key: string) => names.get(key) ?? key;
    const chips = reportedReasons(result, this.data.reasons.map((r) => r.key)).map((key) => {
      const chip = document.createElement('span');
      chip.className = 'article-report-chip';
      chip.textContent = name(key);
      return chip;
    });
    role(this.dialog, 'article-report-done-reasons').replaceChildren(...chips);
    role(this.dialog, 'article-report-done-part').textContent = reportedPart(result.part ?? this.part);
    const counts = role(this.dialog, 'article-report-done-counts');
    const line = countsLine(result.counts);
    counts.hidden = !line;
    counts.textContent = line ? `${line} ` : '';
    const note = role(this.dialog, 'article-report-done-repeated');
    const text = repeatNote(result, name);
    note.hidden = !text;
    note.querySelector('span').textContent = text;
    this.updateWatch();
    this.showDone(true);
    this.dialog.querySelector<HTMLElement>('#article-report-done-title').focus();
  }

  showDone(show: boolean) {
    role(this.dialog, 'article-report-done').hidden = !show;
    this.dialog.querySelector<HTMLElement>('.article-report-header').hidden = show;
    this.form.hidden = show;
    this.dialog.classList.toggle('is-done', show);
    this.dialog.setAttribute('aria-labelledby', show ? 'article-report-done-title' : 'article-report-title');
  }

  // the article's own Watch control (repo/watch_button.tmpl), in the row of tabs
  watchControl(): {form: HTMLFormElement, watching: boolean} | null {
    const button = document.querySelector<HTMLElement>('#article-tabs .article-watch-control [data-role="article-watch"]');
    const form = button?.closest<HTMLFormElement>('form.article-watch-form');
    return form ? {form, watching: button.getAttribute('data-watching') === 'true'} : null;
  }

  // Watch this article: "Watching this article", unavailable, once the article is watched
  updateWatch() {
    const button = role<HTMLButtonElement>(this.dialog, 'article-report-watch');
    const control = this.watchControl();
    button.hidden = !control;
    if (!control) return;
    button.disabled = control.watching;
    button.querySelector('span').textContent = button.getAttribute(control.watching ? 'data-label-watching' : 'data-label-watch');
  }

  // watch posts the Watch control's own form, so the control and the confirmation agree
  watch() {
    const control = this.watchControl();
    if (!control || control.watching) return;
    role<HTMLButtonElement>(this.dialog, 'article-report-watch').disabled = true;
    control.form.requestSubmit();
  }
}

const dialogs = new WeakMap<HTMLDialogElement, ReportDialog>();

export function initArticleReport() {
  registerGlobalEventFunc('click', 'onArticleReportOpen', (item: HTMLElement) => {
    const dialog = item.closest('.article-tabs-trailing')?.querySelector<HTMLDialogElement>('dialog[data-role="article-report"]');
    if (!dialog) return;
    let report = dialogs.get(dialog);
    if (!report) {
      report = new ReportDialog(dialog);
      dialogs.set(dialog, report);
    }
    report.open();
  });
}
