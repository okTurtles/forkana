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
    opener.closest<HTMLDetailsElement>('details.moderation-menu')?.removeAttribute('open');
    dialog.showModal();
    // the reopen dialog is a form of the page; the two others are filled when first opened
    if (name !== 'article' && name !== 'compare') {
      dialog.querySelector<HTMLElement>('textarea')?.focus();
      return;
    }
    if (loaded.has(name)) return;
    loaded.add(name);
    const ok = name === 'article' ? await fillArticle(dialog, link) : await fillCompare(dialog, link, index);
    if (!ok) loaded.delete(name); // a failure is tried again when the dialog opens next
  });
}

/* ── The page's own messages (Change part, a decision) ───────────────────────────────── */

type Kept = {text?: string, error?: string, closedCases?: Array<{index: number, link: string}>};

function showKept(page: HTMLElement) {
  const kept = takeKept<Kept>(keptKey);
  if (kept?.error) showErrorToast(kept.error);
  const template = document.querySelector<HTMLTemplateElement>('#moderation-assign-banner-template');
  const slot = page.querySelector('[data-assign-banner-slot]');
  if (!(kept?.text || kept?.closedCases?.length) || !template || !slot) return;
  const banner = template.content.firstElementChild.cloneNode(true) as HTMLElement;
  const text = banner.querySelector('[data-banner-text]');
  if (kept.text) {
    text.textContent = kept.text;
  } else {
    // a whole-article removal: the other cases it closed, as links
    text.textContent = t('moderation.case.closed_cases');
    for (const c of kept.closedCases) {
      const a = document.createElement('a');
      a.className = 'forkana-link';
      a.href = c.link;
      a.textContent = `#${c.index}`;
      text.append(' ', a);
    }
  }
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

/* ── The decision (the #522 contract: POST {case}/decide) ────────────────────────────── */

export const noteMaxLength = 2000;
export const deadlineMaxDays = 90;
export const reasonMaxLength = 255;

export type Decision = 'dismissed' | 'resolved' | 'sources-requested' | 'removed' | 'escalated';
export type DecisionValues = {
  decision: string, deadline: string, remove_scope: string, owner_action: string,
  owner_note: string, admin_note: string, reporter_note: string, passages: string[],
  hasPassages: boolean, // Request sources lists passages: at least one is needed
  hasAction: boolean, // Remove asks for the action on the owner
};
export type DecisionError = {field: string, message: string};

/* Which notes a decision takes, as the server reads them: the owner's with every decision but
   Escalate (required), the reporters' with every one but Escalate (required on a dismissal),
   Escalate's optional note to the site admin. */
export function decisionFields(decision: string): {owner: boolean, admin: boolean, reporters: 'required' | 'optional' | 'none'} {
  const chosen = Boolean(decision);
  const escalated = decision === 'escalated';
  return {
    owner: chosen && !escalated,
    admin: escalated,
    reporters: decision === 'dismissed' ? 'required' : !chosen || escalated ? 'none' : 'optional',
  };
}

/* The local date `days` days after `from`, as an <input type="date"> value (yyyy-mm-dd). */
export function dateAfter(from: Date, days: number): string {
  const d = new Date(from.getFullYear(), from.getMonth(), from.getDate() + days);
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`;
}

/* The first thing the form misses, or null when it can be applied, by the server's rules (the
   server checks again). `today` and `latest` (today + 90 days) are yyyy-mm-dd. */
export function validateDecision(v: DecisionValues, today: string, latest: string, owner: string, tr: Translate = t): DecisionError | null {
  if (!v.decision) return {field: 'decision', message: tr('moderation.case.missing_decision')};
  if (v.decision === 'sources-requested') {
    if (v.hasPassages && !v.passages.length) return {field: 'passages', message: tr('moderation.case.missing_passages')};
    // empty is the default deadline
    if (v.deadline && (!/^\d{4}-\d{2}-\d{2}$/.test(v.deadline) || v.deadline <= today || v.deadline > latest)) {
      return {field: 'deadline', message: tr('moderation.case.missing_deadline', deadlineMaxDays)};
    }
  }
  if (v.decision === 'removed') {
    if (v.remove_scope !== 'section' && v.remove_scope !== 'article') return {field: 'remove_scope', message: tr('moderation.case.missing_scope')};
    if (v.hasAction && v.owner_action !== 'none' && v.owner_action !== 'warn') return {field: 'owner_action', message: tr('moderation.case.missing_action', owner)};
  }
  const fields = decisionFields(v.decision);
  if (fields.owner && !v.owner_note.trim()) return {field: 'owner_note', message: tr('moderation.case.missing_note_owner', owner)};
  if (fields.reporters === 'required' && !v.reporter_note.trim()) return {field: 'reporter_note', message: tr('moderation.case.missing_note_reporters')};
  const sent: Array<[string, string, boolean]> = [['owner_note', v.owner_note, fields.owner], ['reporter_note', v.reporter_note, fields.reporters !== 'none'], ['admin_note', v.admin_note, fields.admin]];
  for (const [name, text, shown] of sent) {
    if (shown && Array.from(text.trim()).length > noteMaxLength) return {field: name, message: tr('moderation.case.note_too_long', noteMaxLength)};
  }
  return null;
}

/* The fields the decision sends: only those of the chosen decision (an owner_action outside
   Remove is refused, even "none"). */
export function decisionPayload(v: DecisionValues): URLSearchParams {
  const data = new URLSearchParams({decision: v.decision});
  const fields = decisionFields(v.decision);
  if (fields.owner) data.set('owner_note', v.owner_note.trim());
  if (fields.reporters !== 'none' && v.reporter_note.trim()) data.set('reporter_note', v.reporter_note.trim());
  if (fields.admin && v.admin_note.trim()) data.set('admin_note', v.admin_note.trim());
  if (v.decision === 'sources-requested') {
    for (const id of v.passages) data.append('passages', id);
    if (v.deadline) data.set('deadline', v.deadline);
  }
  if (v.decision === 'removed') {
    data.set('remove_scope', v.remove_scope);
    if (v.hasAction) data.set('owner_action', v.owner_action || 'none');
  }
  return data;
}

function formValues(form: HTMLFormElement): DecisionValues {
  const data = new FormData(form);
  const value = (name: string) => String(data.get(name) ?? '');
  return {
    decision: value('decision'), deadline: value('deadline'), remove_scope: value('remove_scope'), owner_action: value('owner_action'),
    owner_note: value('owner_note'), admin_note: value('admin_note'), reporter_note: value('reporter_note'),
    passages: data.getAll('passages').map(String),
    hasPassages: Boolean(form.querySelector('input[name="passages"]')),
    hasAction: Boolean(form.querySelector('input[name="owner_action"]')),
  };
}

/* What a refusal of /decide says: its translated errorMessage, and for Remove this section
   the alternative the contract names when the section is gone (too_large's and stale's
   messages already say what to do). */
export function decideError(body: any, fallback: string, tr: Translate = t): string {
  const message = errorText(body, fallback);
  return body?.code === 'section_gone' ? `${message} ${tr('moderation.case.section_gone_hint')}` : message;
}

type CaseRef = {index: number, link: string};

/* Applies the decision. A decision that closes the case, Request sources and Escalate all
   reload the page, which then shows the case closed or waiting; a whole-article removal
   lists the other cases it closed. A refusal shows its message in the form; one that means the
   case moved meanwhile (closed, not yours, can't act) reloads the page with it. */
// a decision is being sent: Apply stays unavailable whatever the form does meanwhile
let deciding = false;

async function submitDecision(form: HTMLFormElement, button: HTMLButtonElement, error: HTMLElement) {
  if (deciding) return;
  deciding = true;
  button.disabled = true;
  let status = 0;
  let body: any = null;
  try {
    const resp = await POST(form.getAttribute('data-decide-url'), {data: decisionPayload(formValues(form))});
    status = resp.status;
    body = await jsonBody(resp);
  } catch {}
  if (status === 200 && body) {
    const closedCases: CaseRef[] = Array.isArray(body.closed_cases) ? body.closed_cases : [];
    if (closedCases.length) keepForReload(keptKey, {closedCases});
    window.location.reload();
    return;
  }
  const message = decideError(body, t('moderation.case.action_failed'));
  if (['closed', 'not_yours', 'cannot_act'].includes(body?.code) && keepForReload(keptKey, {error: message})) {
    window.location.reload();
    return;
  }
  deciding = false;
  button.disabled = false;
  error.textContent = message;
  error.hidden = false;
}

function initDecision(page: HTMLElement) {
  const form = page.querySelector<HTMLFormElement>('#moderation-decision');
  if (!form) return;
  const apply = page.querySelector<HTMLButtonElement>('.moderation-apply');
  const error = form.querySelector<HTMLElement>('.moderation-form-error');
  const confirm = page.querySelector<HTMLDialogElement>('#moderation-confirm-dialog');
  const owner = form.getAttribute('data-owner') ?? '';
  const field = (name: string) => form.querySelector<HTMLElement>(`[data-field="${name}"]`);

  // the deadline: the server's default (today + 14 days), after today, at most 90 days away
  const deadline = form.querySelector<HTMLInputElement>('input[name="deadline"]');
  if (deadline) {
    deadline.min = dateAfter(new Date(), 1);
    deadline.max = dateAfter(new Date(), deadlineMaxDays);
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
    field('owner_note').hidden = !fields.owner;
    const ownerNote = field('owner_note').querySelector('textarea');
    ownerNote.placeholder = ownerNote.getAttribute(v.decision === 'sources-requested' ? 'data-placeholder-sources' : 'data-placeholder-default') ?? '';
    field('admin_note').hidden = !fields.admin;
    field('reporter_note').hidden = fields.reporters === 'none';
    const reportersLabel = field('reporter_note').querySelector('label');
    reportersLabel.textContent = reportersLabel.getAttribute(fields.reporters === 'required' ? 'data-label-required' : 'data-label-optional');
    const hint = form.querySelector<HTMLElement>('.moderation-whole-hint');
    if (hint && form.querySelector('input[name="remove_scope"][type="radio"]')) hint.hidden = v.remove_scope !== 'article';
    for (const p of confirm?.querySelectorAll<HTMLElement>('[data-confirm-action]') ?? []) {
      p.hidden = p.getAttribute('data-confirm-action') !== (v.owner_action === 'warn' ? 'warn' : 'none');
    }
    // Apply decision is unavailable until a decision is chosen
    apply.disabled = deciding || !v.decision;
    error.hidden = true;
  };
  form.addEventListener('change', update);
  form.addEventListener('input', () => { error.hidden = true });
  update();

  form.addEventListener('submit', (e) => {
    e.preventDefault();
    const v = formValues(form);
    const now = new Date();
    const problem = validateDecision(v, dateAfter(now, 0), dateAfter(now, deadlineMaxDays), owner);
    if (problem) {
      error.textContent = problem.message;
      error.hidden = false;
      form.querySelector<HTMLElement>(`[name="${problem.field}"]:not([type="hidden"])`)?.focus();
      return;
    }
    // the only decision that asks first: it affects the whole article (1.6g, 8627:3107)
    if (v.decision === 'removed' && v.remove_scope === 'article' && confirm) {
      confirm.showModal();
      return;
    }
    submitDecision(form, apply, error);
  });
  confirm?.querySelector('[data-confirm-remove]').addEventListener('click', () => {
    confirm.close();
    submitDecision(form, apply, error);
  });
}

/* ── Reopen (POST {case}/reopen) ──────────────────────────────────────────────────────── */

/* The reason's problem, or null: 1 to 255 characters once trimmed. */
export function reasonError(reason: string, tr: Translate = t): string | null {
  const trimmed = reason.trim();
  if (!trimmed) return tr('moderation.case.missing_reason');
  if (Array.from(trimmed).length > reasonMaxLength) return tr('moderation.case.reason_too_long', reasonMaxLength);
  return null;
}

function initReopen(page: HTMLElement) {
  const form = page.querySelector<HTMLFormElement>('.moderation-reopen-form');
  if (!form) return;
  const error = form.querySelector<HTMLElement>('.moderation-form-error');
  const reason = form.querySelector<HTMLTextAreaElement>('textarea[name="reason"]');
  const submit = form.querySelector<HTMLButtonElement>('button[type="submit"]');
  reason.addEventListener('input', () => { error.hidden = true });
  form.addEventListener('submit', async (e) => {
    e.preventDefault();
    const problem = reasonError(reason.value);
    if (problem) {
      error.textContent = problem;
      error.hidden = false;
      reason.focus();
      return;
    }
    submit.disabled = true;
    let status = 0;
    let body: any = null;
    try {
      const resp = await POST(form.getAttribute('data-reopen-url'), {data: new URLSearchParams({reason: reason.value.trim()})});
      status = resp.status;
      body = await jsonBody(resp);
    } catch {}
    if (status === 200 && body?.case?.link) {
      window.location.assign(body.case.link);
      return;
    }
    // not_closed, merged, open_case_exists, article_removed, bad_reason…: their own message
    submit.disabled = false;
    error.textContent = errorText(body, t('moderation.case.action_failed'));
    error.hidden = false;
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
  initReopen(page);
}
