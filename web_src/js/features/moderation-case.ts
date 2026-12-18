import {GET, POST} from '../modules/fetch.ts';
import {showErrorToast} from '../modules/toast.ts';
import {t, tn} from './moderation-case-i18n.ts';
import type {CaseMessageKey} from './moderation-case-i18n.ts';
import {hunkInRange, renderSideBySide, renderUnified} from './moderation-diff.ts';
import type {DiffHunk} from './moderation-diff.ts';
import {parseSourceRange, sourceRangeAttr} from './moderation-passage.ts';
import {errorText, initDetailsMenus, isOutside, jsonBody, keepForReload, takeKept} from './moderation-ui.ts';

/* The case page (#543, custom/templates/moderation/case.tmpl): the changes since the report,
   "Show who and why", the two dialogs over the case (Show current article, Compare full
   article), Change part, and the decision. Assign to… and Unassign me are
   moderation-assign.ts's. The routes are the #521 contract's; the decision's is #522's. */

const keptKey = 'moderation-case-message';

type Translate = (key: CaseMessageKey, ...args: Array<string | number>) => string;

/* ── The changes ─────────────────────────────────────────────────────────────────────── */

/* The hunks of a [data-case-hunks] attribute, or [] when it isn't a list. */
export function parseHunks(json: string | null): DiffHunk[] {
  try {
    const hunks = JSON.parse(json ?? '[]');
    return Array.isArray(hunks) ? hunks : [];
  } catch {
    return [];
  }
}

// the two layouts of the same hunks: side by side, and the − / + list a phone shows instead
function drawChanges(container: HTMLElement, hunks: DiffHunk[], band: {text: string, before: number} | null = null) {
  const header = container.querySelector<HTMLTemplateElement>('template.moderation-diff-header-template');
  const wide = renderSideBySide(hunks, {header, band});
  wide.classList.add('moderation-wide-only');
  const phone = renderUnified(hunks);
  phone.classList.add('moderation-phone-only');
  container.append(wide, phone);
}

/* ── Dialogs ─────────────────────────────────────────────────────────────────────────── */

function initDialog(dialog: HTMLDialogElement) {
  dialog.addEventListener('click', (e) => {
    const target = e.target as Element;
    if (target.closest('[data-dialog-close]')) dialog.close();
    // a press on the backdrop closes it; one on its padding doesn't
    else if (target === dialog && isOutside(dialog.getBoundingClientRect(), e.clientX, e.clientY)) dialog.close();
  });
}

function setMessage(content: HTMLElement, text: string) {
  const p = document.createElement('p');
  p.className = 'moderation-case-note';
  p.textContent = text;
  content.replaceChildren(p);
}

/* The headings' levels, from h1 (1) to h6 (6); 0 for anything else. */
function headingLevel(el: Element): number {
  const m = /^H([1-6])$/.exec(el.tagName);
  return m ? Number(m[1]) : 0;
}

/* Wraps the case's part of a rendered article in a box marked "This case · <reason>" (1.6a
   8291:35715): from its heading to the next heading of its level or higher, or, for the
   introduction, what comes before the first heading. Returns the box, or null when the part
   isn't in this revision. */
export function markCasePart(root: Element, anchor: string, label: string): HTMLElement | null {
  const blocks = Array.from(root.children);
  let start = -1;
  let level = 0;
  if (anchor === ':intro') {
    start = blocks.findIndex((b) => !headingLevel(b));
    if (start < 0 || blocks.slice(0, start).some((b) => headingLevel(b))) return null;
  } else {
    start = blocks.findIndex((b) => b.id === anchor || b.querySelector(`[id="${CSS.escape(anchor)}"]`));
    if (start < 0) return null;
    level = headingLevel(blocks[start]);
  }
  let end = start + 1;
  while (end < blocks.length) {
    const l = headingLevel(blocks[end]);
    if (l && (anchor === ':intro' || l <= level)) break;
    end++;
  }
  const box = document.createElement('div');
  box.className = 'moderation-article-case';
  const tag = document.createElement('p');
  tag.className = 'moderation-article-case-label';
  tag.textContent = label;
  blocks[start].before(box);
  box.append(tag, ...blocks.slice(start, end));
  return box;
}

/* Marks the exact passages reported on the revision shown (the answer's highlights). */
export function markHighlights(root: Element, highlights: Array<{range: string}>) {
  for (const {range} of highlights ?? []) {
    if (!parseSourceRange(range)) continue;
    for (const block of root.querySelectorAll(`[${sourceRangeAttr}="${range}"]`)) block.classList.add('moderation-passage-highlight');
  }
}

async function fillArticle(dialog: HTMLDialogElement, link: string) {
  const content = dialog.querySelector<HTMLElement>('[data-dialog-content]');
  setMessage(content, t('moderation.case.loading'));
  let resp: Response;
  try {
    resp = await GET(`${link}/article`);
  } catch {
    setMessage(content, t('moderation.case.load_failed'));
    return false;
  }
  const body = await jsonBody(resp);
  if (resp.status === 404) {
    setMessage(content, t('moderation.case.article_gone'));
    return true;
  }
  if (!resp.ok || typeof body?.html !== 'string') {
    setMessage(content, t('moderation.case.load_failed'));
    return false;
  }
  // the article as the article page renders it: the server's sanitized Markdown rendering
  content.innerHTML = body.html;
  markHighlights(content, body.highlights);
  const anchor = dialog.getAttribute('data-section-anchor');
  if (anchor && dialog.getAttribute('data-part-whole') !== 'true') {
    const box = markCasePart(content, anchor, t('moderation.case.this_case', dialog.getAttribute('data-reason') ?? ''));
    box?.scrollIntoView({block: 'start'});
  }
  return true;
}

/* "N changes · X in the reported section · Y elsewhere", and the index of the first hunk in
   the reported part (where its band goes), from the compare answer's hunks. */
export function compareSummary(hunks: DiffHunk[], first: number, last: number, whole: boolean) {
  const inPart = whole ? hunks.map(() => true) : hunks.map((h) => hunkInRange(h, first, last));
  return {
    total: hunks.length,
    inPart: inPart.filter(Boolean).length,
    elsewhere: inPart.filter((x) => !x).length,
    bandBefore: whole ? -1 : inPart.indexOf(true),
  };
}

function compareNav(dialog: HTMLDialogElement, total: number) {
  const nav = dialog.querySelector<HTMLElement>('.moderation-change-nav');
  const count = nav.querySelector<HTMLElement>('.moderation-change-count');
  let current = 0;
  const go = (i: number) => {
    current = Math.max(0, Math.min(total - 1, i));
    count.textContent = t('moderation.case.change_n_of', current + 1, total);
    nav.querySelector<HTMLButtonElement>('[data-change-step="-1"]').disabled = current === 0;
    nav.querySelector<HTMLButtonElement>('[data-change-step="1"]').disabled = current === total - 1;
    for (const row of dialog.querySelectorAll('.moderation-diff-current')) row.classList.remove('moderation-diff-current');
    const rows = Array.from(dialog.querySelectorAll<HTMLElement>(`[data-hunk="${current}"]`));
    for (const row of rows) row.classList.add('moderation-diff-current');
    // the first row of the layout shown (side by side, or the − / + list)
    rows.find((row) => row.offsetParent)?.scrollIntoView({block: 'center'});
  };
  nav.hidden = total < 1;
  nav.addEventListener('click', (e) => {
    const step = (e.target as Element).closest('[data-change-step]');
    if (step) go(current + Number(step.getAttribute('data-change-step')));
  });
  return go;
}

async function fillCompare(dialog: HTMLDialogElement, link: string, caseIndex: number) {
  const content = dialog.querySelector<HTMLElement>('[data-dialog-content]');
  const header = content.querySelector('template');
  for (const note of content.querySelectorAll('.moderation-case-note')) note.remove(); // a retry
  const status = document.createElement('p');
  status.className = 'moderation-case-note';
  status.textContent = t('moderation.case.loading');
  content.append(status);
  let resp: Response;
  try {
    resp = await GET(`${link}/compare`);
  } catch {
    status.textContent = t('moderation.case.load_failed');
    return false;
  }
  const body = await jsonBody(resp);
  if (resp.status === 404) {
    status.textContent = t('moderation.case.article_gone');
    return true;
  }
  if (!resp.ok || !body) {
    status.textContent = t('moderation.case.load_failed');
    return false;
  }
  const hunks: DiffHunk[] = Array.isArray(body.hunks) ? body.hunks : [];
  if (body.unavailable || !hunks.length) {
    status.textContent = t(body.unavailable ? 'moderation.case.compare_unavailable' : 'moderation.case.compare_none');
    return true;
  }
  status.remove();
  const whole = dialog.getAttribute('data-part-whole') === 'true';
  const sum = compareSummary(hunks, Number(dialog.getAttribute('data-first-line') ?? 0), Number(dialog.getAttribute('data-last-line') ?? 0), whole);
  // Summary (8543:113710): the count Label, then where the changes are
  const summary = document.createElement('div');
  summary.className = 'moderation-compare-summary';
  const label = document.createElement('span');
  label.className = 'moderation-status-label';
  label.textContent = tn(sum.total, 'moderation.case.changes_1', 'moderation.case.changes_n', sum.total);
  summary.append(label);
  if (!whole) {
    const where = document.createElement('span');
    where.textContent = t('moderation.case.changes_where', sum.inPart, sum.elsewhere);
    summary.append(where);
  }
  content.append(summary);
  const band = sum.bandBefore >= 0 ? {text: t('moderation.case.compare_band', dialog.getAttribute('data-part-title') ?? '', caseIndex), before: sum.bandBefore} : null;
  if (header) content.append(header); // drawChanges looks for it in the container
  drawChanges(content, hunks, band);
  compareNav(dialog, hunks.length)(Math.max(0, sum.bandBefore));
  return true;
}

function initDialogs(page: HTMLElement) {
  const link = page.getAttribute('data-case-link');
  const index = Number(page.getAttribute('data-case-index'));
  const loaded = new Set<string>();
  for (const dialog of page.querySelectorAll<HTMLDialogElement>('dialog.moderation-dialog')) initDialog(dialog);
  page.addEventListener('click', async (e) => {
    const opener = (e.target as Element).closest('[data-case-dialog]');
    if (!opener) return;
    const name = opener.getAttribute('data-case-dialog');
    const dialog = page.querySelector<HTMLDialogElement>(`#moderation-${name}-dialog`);
    if (!dialog) return;
    dialog.showModal();
    if (loaded.has(name)) return;
    loaded.add(name);
    const ok = name === 'article' ? await fillArticle(dialog, link) : await fillCompare(dialog, link, index);
    if (!ok) loaded.delete(name); // a failure is tried again when the dialog opens next
  });
}

/* ── The page's own messages (Change part) ───────────────────────────────────────────── */

function showKept(page: HTMLElement) {
  const kept = takeKept<{text?: string, error?: string}>(keptKey);
  if (kept?.error) showErrorToast(kept.error);
  const template = document.querySelector<HTMLTemplateElement>('#moderation-assign-banner-template');
  const slot = page.querySelector('[data-assign-banner-slot]');
  if (!kept?.text || !template || !slot) return;
  const banner = template.content.firstElementChild.cloneNode(true) as HTMLElement;
  banner.querySelector('[data-banner-text]').textContent = kept.text;
  banner.querySelector('[data-banner-dismiss]').addEventListener('click', () => banner.remove());
  slot.append(banner);
}

/* ── Change part ─────────────────────────────────────────────────────────────────────── */

function initChangePart(page: HTMLElement) {
  const menu = page.querySelector('.moderation-part-menu');
  if (!menu) return;
  const link = page.getAttribute('data-case-link');
  let busy = false;
  menu.addEventListener('click', async (e) => {
    const option = (e.target as Element).closest<HTMLButtonElement>('[data-part-id]');
    if (!option || option.disabled || busy) return;
    busy = true;
    menu.removeAttribute('open');
    const current = menu.querySelector('[data-part-id][aria-current]');
    const from = current?.getAttribute('data-part-id') === '' ? t('moderation.case.remove_whole_article') : current?.getAttribute('data-part-name') ?? '';
    const to = option.getAttribute('data-part-id') === '' ? t('moderation.case.remove_whole_article') : option.getAttribute('data-part-name');
    let status = 0;
    let body: any = null;
    try {
      const resp = await POST(`${link}/part`, {data: new URLSearchParams({section: option.getAttribute('data-part-id')})});
      status = resp.status;
      body = await jsonBody(resp);
    } catch {}
    if (status === 200 && body?.case) {
      // merged: the case closed into the one its part already had (1.6r); moved: same case (1.6q)
      if (body.merged) {
        window.location.assign(body.case.link);
        return;
      }
      keepForReload(keptKey, {text: t('moderation.case.moved', from, to)});
      window.location.reload();
      return;
    }
    const error = errorText(body, t('moderation.case.action_failed'));
    if (status === 409 && keepForReload(keptKey, {error})) {
      window.location.reload();
      return;
    }
    busy = false;
    showErrorToast(error);
  });
}

/* ── Reported by ─────────────────────────────────────────────────────────────────────── */

function initReporters(page: HTMLElement) {
  const toggle = page.querySelector<HTMLButtonElement>('.moderation-disclosure[aria-controls]');
  if (!toggle) return;
  const list = page.querySelector<HTMLElement>(`#${toggle.getAttribute('aria-controls')}`);
  const label = toggle.querySelector<HTMLElement>('.moderation-disclosure-toggle');
  toggle.addEventListener('click', () => {
    const open = toggle.getAttribute('aria-expanded') !== 'true';
    toggle.setAttribute('aria-expanded', String(open));
    list.hidden = !open;
    label.textContent = label.getAttribute(open ? 'data-hide' : 'data-show');
  });
}

/* ── The decision ────────────────────────────────────────────────────────────────────── */

export type Decision = 'dismiss' | 'resolved' | 'sources' | 'remove' | 'escalate';
export type DecisionValues = {
  decision: string, deadline: string, scope: string, action: string,
  note_owner: string, note_admin: string, note_reporters: string, hasOwner: boolean,
};
export type DecisionError = {field: string, message: string};

/* Which notes a decision asks for, and whether the reporters' is required: the owner's for
   Request sources and Remove, the site admin's for Escalate, the reporters' with every verdict
   (required on a dismissal, optional on an upheld one), none for an escalation. */
export function decisionFields(decision: string): {owner: boolean, admin: boolean, reporters: 'required' | 'optional' | 'none'} {
  return {
    owner: decision === 'sources' || decision === 'remove',
    admin: decision === 'escalate',
    reporters: decision === 'dismiss' ? 'required' : decision === 'escalate' || !decision ? 'none' : 'optional',
  };
}

/* The local date `days` days after `from`, as an <input type="date"> value (yyyy-mm-dd). */
export function dateAfter(from: Date, days: number): string {
  const d = new Date(from.getFullYear(), from.getMonth(), from.getDate() + days);
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`;
}

/* The first thing the form misses, or null when it can be applied. `today` is yyyy-mm-dd. */
export function validateDecision(v: DecisionValues, today: string, owner: string, tr: Translate = t): DecisionError | null {
  if (!v.decision) return {field: 'decision', message: tr('moderation.case.missing_decision')};
  if (v.decision === 'sources' && (!/^\d{4}-\d{2}-\d{2}$/.test(v.deadline) || v.deadline <= today)) {
    return {field: 'deadline', message: tr('moderation.case.missing_deadline')};
  }
  if (v.decision === 'remove') {
    if (v.scope !== 'section' && v.scope !== 'article') return {field: 'scope', message: tr('moderation.case.missing_scope')};
    if (v.hasOwner && v.action !== 'none' && v.action !== 'warn') return {field: 'action', message: tr('moderation.case.missing_action', owner)};
  }
  const fields = decisionFields(v.decision);
  if (fields.owner && !v.note_owner.trim()) return {field: 'note_owner', message: tr('moderation.case.missing_note_owner', owner)};
  if (fields.admin && !v.note_admin.trim()) return {field: 'note_admin', message: tr('moderation.case.missing_note_admin')};
  if (fields.reporters === 'required' && !v.note_reporters.trim()) return {field: 'note_reporters', message: tr('moderation.case.missing_note_reporters')};
  return null;
}

/* The fields the decision sends: only those of the chosen decision. */
export function decisionPayload(v: DecisionValues): URLSearchParams {
  const data = new URLSearchParams({decision: v.decision});
  if (v.decision === 'sources') data.set('deadline', v.deadline);
  if (v.decision === 'remove') {
    data.set('scope', v.scope);
    if (v.hasOwner) data.set('action', v.action);
  }
  const fields = decisionFields(v.decision);
  if (fields.owner) data.set('note_owner', v.note_owner.trim());
  if (fields.admin) data.set('note_admin', v.note_admin.trim());
  if (fields.reporters !== 'none' && v.note_reporters.trim()) data.set('note_reporters', v.note_reporters.trim());
  return data;
}

function formValues(form: HTMLFormElement): DecisionValues {
  const data = new FormData(form);
  const value = (name: string) => String(data.get(name) ?? '');
  return {
    decision: value('decision'), deadline: value('deadline'), scope: value('scope'), action: value('action'),
    note_owner: value('note_owner'), note_admin: value('note_admin'), note_reporters: value('note_reporters'),
    hasOwner: Boolean(form.querySelector('input[name="action"]')),
  };
}

/* Applies the decision.
   TODO(#522): the decision endpoint isn't served yet. This posts the form's fields to the
   placeholder route below; replace the route and the answer's handling with #522's contract
   when it lands (until then the POST answers 404, shown as the failure toast). */
async function submitDecision(form: HTMLFormElement, button: HTMLButtonElement) {
  button.disabled = true;
  let status = 0;
  let body: any = null;
  try {
    const resp = await POST(form.getAttribute('data-decide-url'), {data: decisionPayload(formValues(form))});
    status = resp.status;
    body = await jsonBody(resp);
  } catch {}
  if (status >= 200 && status < 300) {
    window.location.reload();
    return;
  }
  button.disabled = false;
  showErrorToast(t('moderation.case.decide_failed', errorText(body, t('moderation.case.action_failed'))));
}

function initDecision(page: HTMLElement) {
  const form = page.querySelector<HTMLFormElement>('#moderation-decision');
  if (!form) return;
  const apply = page.querySelector<HTMLButtonElement>('.moderation-apply');
  const error = form.querySelector<HTMLElement>('.moderation-form-error');
  const confirm = page.querySelector<HTMLDialogElement>('#moderation-confirm-dialog');
  const owner = form.getAttribute('data-owner') ?? '';
  const field = (name: string) => form.querySelector<HTMLElement>(`[data-field="${name}"]`);

  // the deadline: 14 days from today by default, after today at the earliest
  const deadline = form.querySelector<HTMLInputElement>('input[name="deadline"]');
  if (deadline) {
    deadline.value = dateAfter(new Date(), Number(deadline.getAttribute('data-default-days') ?? 14));
    deadline.min = dateAfter(new Date(), 1);
  }

  const update = () => {
    const v = formValues(form);
    for (const option of form.querySelectorAll<HTMLElement>('.moderation-option')) {
      const chosen = option.getAttribute('data-option') === v.decision;
      option.classList.toggle('selected', chosen);
      const details = option.querySelector<HTMLElement>('.moderation-option-details');
      if (details) details.hidden = !chosen;
    }
    const fields = decisionFields(v.decision);
    field('note_owner').hidden = !fields.owner;
    const ownerNote = field('note_owner').querySelector('textarea');
    ownerNote.placeholder = ownerNote.getAttribute(v.decision === 'sources' ? 'data-placeholder-sources' : 'data-placeholder-remove') ?? '';
    field('note_admin').hidden = !fields.admin;
    field('note_reporters').hidden = fields.reporters === 'none';
    const reportersLabel = field('note_reporters').querySelector('label');
    reportersLabel.textContent = reportersLabel.getAttribute(fields.reporters === 'required' ? 'data-label-required' : 'data-label-optional');
    const hint = form.querySelector<HTMLElement>('.moderation-whole-hint');
    if (hint && form.querySelector('input[name="scope"][type="radio"]')) hint.hidden = v.scope !== 'article';
    for (const p of confirm?.querySelectorAll<HTMLElement>('[data-confirm-action]') ?? []) {
      p.hidden = p.getAttribute('data-confirm-action') !== (v.action === 'warn' ? 'warn' : 'none');
    }
    // Apply decision is unavailable until a decision is chosen
    apply.disabled = !v.decision;
    error.hidden = true;
  };
  form.addEventListener('change', update);
  form.addEventListener('input', () => { error.hidden = true });
  update();

  form.addEventListener('submit', (e) => {
    e.preventDefault();
    const v = formValues(form);
    const problem = validateDecision(v, dateAfter(new Date(), 0), owner);
    if (problem) {
      error.textContent = problem.message;
      error.hidden = false;
      const target = form.querySelector<HTMLElement>(`[name="${problem.field}"]:not([type="hidden"])`);
      target?.focus();
      return;
    }
    // the only decision that asks first: it affects the whole article (1.6g, 8627:3107)
    if (v.decision === 'remove' && v.scope === 'article' && confirm) {
      confirm.showModal();
      return;
    }
    submitDecision(form, apply);
  });
  confirm?.querySelector('[data-confirm-remove]').addEventListener('click', () => {
    confirm.close();
    submitDecision(form, apply);
  });
}

export function initModerationCase() {
  const page = document.querySelector<HTMLElement>('.moderation-case-page');
  if (!page) return;
  showKept(page);
  for (const container of page.querySelectorAll<HTMLElement>('.moderation-case-changes [data-case-hunks]')) {
    drawChanges(container, parseHunks(container.getAttribute('data-case-hunks')));
  }
  initDetailsMenus(page);
  initReporters(page);
  initDialogs(page);
  initChangePart(page);
  initDecision(page);
}
