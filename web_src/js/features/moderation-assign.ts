import {GET} from '../modules/fetch.ts';
import {showErrorToast, showInfoToast} from '../modules/toast.ts';
import {t} from './moderation-assign-i18n.ts';
import type {AssignMessageKey} from './moderation-assign-i18n.ts';
import {endAction, errorText, isOutside, isPhone, jsonBody, keepForReload, postForm, startAction, takeKept} from './moderation-ui.ts';

/* Assign to… and Unassign me (#543), on the case page's Actions ▾ and the queue's "You ▾":
   the list of custom/templates/moderation/assign_picker.tmpl, POST
   /-/moderation/cases/{index}/assign-to (the #521 contract: `assignee`, 0 for Unassigned), and
   the green message after the reload, whose Undo sends Assign to… back to the previous holder.
   Unassign me posts /unassign, which refuses a doer who no longer holds the case; its Undo
   gives the case back to the doer. */

type Translate = (key: AssignMessageKey, ...args: Array<string | number>) => string;

export type UserRef = {id: number, name: string, avatar: string} | null;
export type Moderator = {id: number, name: string, avatar: string, mine: number, at_limit: boolean, is_admin: boolean};

const keptKey = 'moderation-assign-message';
export type Kept = {text?: string, error?: string, undo?: {link: string, assignee: number}};

/* The green message after Assign to… or Unassign me, from the answer's new and previous holder. */
export function confirmationText(title: string, assignee: UserRef, previous: UserRef, doerId: number, tr: Translate = t): string {
  if (!assignee) return tr(previous?.id === doerId ? 'moderation.assign.unassigned_done' : 'moderation.assign.unassigned_theirs', title);
  if (assignee.id === doerId) return tr('moderation.assign.now_yours', title);
  return tr('moderation.assign.now_theirs', title, assignee.name);
}

/* The list's order: the doer first ("You"), then the others as the server sorts them, by name. */
export function orderModerators(list: Moderator[], doerId: number): Moderator[] {
  const you = list.filter((m) => m.id === doerId);
  return [...you, ...list.filter((m) => m.id !== doerId)];
}

/* The moderators whose name contains the filter, ignoring case. */
export function filterModerators(list: Moderator[], query: string): Moderator[] {
  const q = query.trim().toLowerCase();
  return q ? list.filter((m) => m.name.toLowerCase().includes(q)) : list;
}

const doerId = () => Number(document.querySelector('[data-user-id]')?.getAttribute('data-user-id') ?? 0);

/* The refusals that mean the case itself moved meanwhile (it closed, it's now someone's own
   case or escalated, or one already holds it): the page reloads to show it. The others are
   about the chosen moderator (target_holds, target_at_limit, target_own_case…): only their
   message is shown. */
const staleCodes = ['closed', 'cannot_act', 'already_assigned', 'not_yours'];

/* Posts an assignment action, then reloads with what `confirm` makes of the answer (the green
   message and its Undo). A stale refusal reloads too, with its message, so the page shows who
   holds the case now; another refusal is only shown. */
async function postAssignment(url: string, data: URLSearchParams, confirm: (body: any) => Kept) {
  if (!startAction()) return;
  const {status, body} = await postForm(url, data);
  if (status === 200 && body) {
    const kept = confirm(body);
    if (!keepForReload(keptKey, kept) && kept.text) {
      // without storage the message can't survive the reload: show it, and reload once it's read
      showInfoToast(kept.text);
      setTimeout(() => window.location.reload(), 3000);
      return;
    }
    window.location.reload();
    return;
  }
  const error = errorText(body, t('moderation.assign.failed'));
  if (status === 409 && staleCodes.includes(body?.code) && keepForReload(keptKey, {error})) {
    window.location.reload();
    return;
  }
  endAction();
  showErrorToast(error);
}

/* Gives the case to `assignee` (0: Unassigned), from Assign to…. Undo gives it back to the
   holder the answer names. */
export function assignCase(link: string, assignee: number, title: string) {
  return postAssignment(`${link}/assign-to`, new URLSearchParams({assignee: String(assignee)}), (body) => {
    const previous: UserRef = body.previous_assignee ?? null;
    const now: UserRef = body.assignee ?? null;
    const kept: Kept = {text: confirmationText(title, now, previous, doerId())};
    if ((previous?.id ?? 0) !== (now?.id ?? 0)) kept.undo = {link, assignee: previous?.id ?? 0};
    return kept;
  });
}

/* What Unassign me keeps for the reloaded page: the green message, and Undo, which gives the
   case back to the doer (who held it: /unassign refuses anyone else). */
export function unassignedKept(link: string, title: string, doer: number, tr: Translate = t): Kept {
  return {text: tr('moderation.assign.unassigned_done', title), undo: {link, assignee: doer}};
}

/* Unassign me: POST /unassign, which answers not_yours when the doer no longer holds the case
   (a stale page), where Assign to… Unassigned would take it from its new holder. */
export function unassignMe(link: string, title: string) {
  return postAssignment(`${link}/unassign`, new URLSearchParams(), () => unassignedKept(link, title, doerId()));
}

/* The request Undo sends. Giving the case back to oneself is Assign to me (/assign), which
   refuses once someone else holds it, so a late Undo after Unassign me can't take it from a
   new holder. Giving it back to another moderator (or to nobody) is Assign to…, which gives
   the case whoever holds it now: a moderator who took it between the change and the Undo
   loses it. The contract has no "expected holder" to refuse that; the banner shows only on
   the reloaded page, so the window is short. */
export function undoRequest(undo: {link: string, assignee: number}, doer: number): [string, URLSearchParams] {
  if (undo.assignee && undo.assignee === doer) return [`${undo.link}/assign`, new URLSearchParams()];
  return [`${undo.link}/assign-to`, new URLSearchParams({assignee: String(undo.assignee)})];
}

async function undo(kept: Kept, banner: HTMLElement) {
  if (!kept.undo || !startAction()) return;
  const {status, body} = await postForm(...undoRequest(kept.undo, doerId()));
  if (status === 200) {
    window.location.reload();
    return;
  }
  showErrorToast(errorText(body, t('moderation.assign.failed')));
  endAction();
  banner.remove();
}

/* The message kept by assignCase, shown in the page's [data-assign-banner-slot]. */
function showKept() {
  const kept = takeKept<Kept>(keptKey);
  if (!kept) return;
  if (kept.error) {
    showErrorToast(kept.error);
    return;
  }
  const slot = document.querySelector('[data-assign-banner-slot]');
  const template = document.querySelector<HTMLTemplateElement>('#moderation-assign-banner-template');
  if (!slot || !template || !kept.text) return;
  const banner = template.content.firstElementChild.cloneNode(true) as HTMLElement;
  banner.querySelector('[data-banner-text]').textContent = kept.text;
  const undoButton = banner.querySelector<HTMLButtonElement>('[data-banner-undo]');
  if (kept.undo) {
    undoButton.hidden = false;
    undoButton.addEventListener('click', () => undo(kept, banner));
  }
  banner.querySelector('[data-banner-dismiss]').addEventListener('click', () => banner.remove());
  slot.append(banner);
}

type PickerState = {link: string, title: string, current: number, escalated: boolean, owner: number, trigger: HTMLElement};
let state: PickerState | null = null;
let moderators: Promise<Moderator[]> | null = null;

async function fetchModerators(): Promise<Moderator[]> {
  try {
    const resp = await GET(`${window.config.appSubUrl}/-/moderation/moderators`);
    const list = resp.ok ? await jsonBody(resp) : null;
    if (!Array.isArray(list)) throw new Error('moderators');
    return list as Moderator[];
  } catch (err) {
    moderators = null; // a failure is tried again next time
    throw err;
  }
}

// fetched once per page, when the list first opens
function loadModerators(): Promise<Moderator[]> {
  moderators ??= fetchModerators();
  return moderators;
}

/* Why a moderator can't be given the case, as the server would refuse it, or '': at the limit
   (except the one who holds it already), not a site admin on an escalated case, or the
   article's owner. The server also refuses a case about the moderator or one they reported,
   which the page doesn't know: that refusal is shown after the pick. */
export function unavailableReason(m: Moderator, s: {current: number, escalated: boolean, owner: number}, tr: Translate = t): string {
  if (m.id === s.current) return '';
  if (s.escalated && !m.is_admin) return tr('moderation.assign.not_admin');
  if (s.owner && m.id === s.owner) return tr('moderation.assign.owner');
  if (m.at_limit) return tr('moderation.assign.at_limit');
  return '';
}

function optionFor(m: Moderator, s: PickerState): HTMLButtonElement {
  const you = m.id === doerId();
  const button = document.createElement('button');
  button.type = 'button';
  button.className = 'moderation-assign-option';
  button.setAttribute('data-assignee', String(m.id));
  button.setAttribute('aria-current', String(m.id === s.current));
  const why = unavailableReason(m, s);
  if (why) {
    button.disabled = true;
    button.setAttribute('aria-disabled', 'true');
  }
  // the check icon, from Unassigned's row
  const check = document.querySelector('#moderation-assign-picker [data-assignee="0"] .moderation-assign-check').cloneNode(true);
  const avatar = document.createElement('img');
  avatar.className = 'moderation-assign-avatar';
  avatar.src = m.avatar;
  avatar.alt = '';
  avatar.width = 20;
  avatar.height = 20;
  const name = document.createElement('span');
  name.className = 'moderation-assign-name';
  const strong = document.createElement('strong');
  strong.textContent = you ? t('moderation.assign.you') : m.name;
  const login = document.createElement('span');
  login.className = 'moderation-assign-login';
  login.textContent = `@${m.name}${why ? ` · ${why}` : ''}`;
  name.append(strong, ' ', login);
  button.append(check, avatar, name);
  return button;
}

function renderList(picker: HTMLDialogElement, list: Moderator[] | null, message?: string) {
  const container = picker.querySelector('.moderation-assign-list');
  if (!list) {
    const p = document.createElement('p');
    p.className = 'moderation-assign-empty';
    p.textContent = message;
    container.replaceChildren(p);
    return;
  }
  const filter = picker.querySelector<HTMLInputElement>('.moderation-assign-filter').value;
  const shown = filterModerators(orderModerators(list, doerId()), filter);
  if (!shown.length) {
    renderList(picker, null, t('moderation.assign.no_match'));
    return;
  }
  container.replaceChildren(...shown.map((m) => optionFor(m, state)));
}

function place(picker: HTMLDialogElement, trigger: HTMLElement) {
  if (isPhone()) {
    picker.style.removeProperty('top');
    picker.style.removeProperty('left');
    return;
  }
  const rect = trigger.getBoundingClientRect();
  const width = picker.offsetWidth || 360;
  const left = Math.max(8, Math.min(rect.left, window.innerWidth - width - 8));
  let top = rect.bottom + 4;
  const height = picker.offsetHeight;
  if (top + height > window.innerHeight - 8 && rect.top - height - 4 > 8) top = rect.top - height - 4;
  picker.style.left = `${left}px`;
  picker.style.top = `${top}px`;
}

function closePicker(picker: HTMLDialogElement) {
  if (!picker.open) return;
  picker.close();
}

async function openPicker(trigger: HTMLElement) {
  const picker = document.querySelector<HTMLDialogElement>('#moderation-assign-picker');
  if (!picker) return;
  trigger.closest<HTMLDetailsElement>('details.moderation-menu')?.removeAttribute('open');
  const holder = trigger.closest('details.moderation-menu')?.querySelector<HTMLElement>('summary') ?? trigger;
  state = {
    link: trigger.getAttribute('data-case-link'),
    title: trigger.getAttribute('data-case-title'),
    current: Number(trigger.getAttribute('data-assignee-id') ?? 0),
    escalated: trigger.hasAttribute('data-escalated'),
    owner: Number(trigger.getAttribute('data-owner-id') ?? 0),
    trigger: holder,
  };
  picker.querySelector<HTMLInputElement>('.moderation-assign-filter').value = '';
  picker.querySelector('[data-assignee="0"]').setAttribute('aria-current', String(state.current === 0));
  renderList(picker, null, t('moderation.assign.loading'));
  if (isPhone()) picker.showModal();
  else picker.show();
  place(picker, holder);
  picker.querySelector<HTMLInputElement>('.moderation-assign-filter').focus();
  try {
    renderList(picker, await loadModerators());
  } catch {
    renderList(picker, null, t('moderation.assign.load_failed'));
  }
  if (picker.open) place(picker, holder);
}

function initPicker(picker: HTMLDialogElement) {
  picker.querySelector('.moderation-assign-filter').addEventListener('input', async () => {
    try {
      renderList(picker, await loadModerators());
    } catch {}
  });
  picker.addEventListener('click', (e) => {
    const target = e.target as Element;
    if (target.closest('[data-assign-close]')) {
      closePicker(picker);
      return;
    }
    // a press on the sheet's backdrop closes it
    if (target === picker && isOutside(picker.getBoundingClientRect(), (e as MouseEvent).clientX, (e as MouseEvent).clientY)) {
      closePicker(picker);
      return;
    }
    const option = target.closest<HTMLButtonElement>('[data-assignee]');
    if (!option || option.disabled || !state) return;
    const assignee = Number(option.getAttribute('data-assignee'));
    closePicker(picker);
    if (assignee === state.current) return;
    assignCase(state.link, assignee, state.title);
  });
  picker.addEventListener('close', () => {
    if (!document.activeElement || document.activeElement === document.body || picker.contains(document.activeElement)) state?.trigger.focus();
  });
  // a click outside the (non-modal) list closes it
  document.addEventListener('click', (e) => {
    if (!picker.open || picker.contains(e.target as Node)) return;
    if ((e.target as Element).closest?.('[data-assign-picker]')) return;
    closePicker(picker);
  });
  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape' && picker.open) {
      e.preventDefault();
      closePicker(picker);
    }
  });
  // the desktop list is fixed under its trigger: it follows it on a resize and a scroll
  const follow = () => {
    if (picker.open && state && !isPhone()) place(picker, state.trigger);
  };
  new ResizeObserver(follow).observe(document.documentElement);
  // an observer can't tell that the trigger moved under a fixed list: the scroll can
  // eslint-disable-next-line github/prefer-observers
  window.addEventListener('scroll', follow);
}

export function initModerationAssign() {
  const picker = document.querySelector<HTMLDialogElement>('#moderation-assign-picker');
  if (!picker) return;
  showKept();
  initPicker(picker);
  document.addEventListener('click', (e) => {
    const target = e.target as Element;
    const open = target.closest<HTMLElement>('[data-assign-picker]');
    if (open) {
      e.preventDefault();
      openPicker(open);
      return;
    }
    const unassign = target.closest<HTMLElement>('[data-unassign-me]');
    if (unassign) {
      e.preventDefault();
      unassign.closest<HTMLDetailsElement>('details.moderation-menu')?.removeAttribute('open');
      unassignMe(unassign.getAttribute('data-case-link'), unassign.getAttribute('data-case-title'));
    }
  });
}
