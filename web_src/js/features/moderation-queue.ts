import {POST} from '../modules/fetch.ts';
import {showErrorToast, showInfoToast} from '../modules/toast.ts';
import {t, tn} from './moderation-queue-i18n.ts';
import type {QueueMessageKey} from './moderation-queue-i18n.ts';

/* The moderation queue (#542, custom/templates/moderation/queue.tmpl): the greeting, the
   times of the rows, Take next / Assign to me / Unassign me (the #520 contract), its menus
   and the recent searches. */

// the phone layout of the moderation workspace (web_src/css/features/moderation.css)
const phoneQuery = '(max-width: 767.98px)';
const toastKey = 'moderation-queue-toast';
const maxRecent = 5;

type Translate = (key: QueueMessageKey, ...args: Array<string | number>) => string;

/* A compact duration, as the Waiting column shows it (8703:28316): minutes under an hour
   (at least 1), hours under 48 hours ("26h"), then days ("3d"). */
export function formatDuration(seconds: number, tr: Translate = t): string {
  if (seconds < 3600) return tr('moderation.queue.duration_minutes', Math.max(1, Math.floor(seconds / 60)));
  if (seconds < 48 * 3600) return tr('moderation.queue.duration_hours', Math.floor(seconds / 3600));
  return tr('moderation.queue.duration_days', Math.floor(seconds / 86400));
}

/* Whether a case has waited over 24 hours, the cards' "waiting > 24h" (red in the table). */
export function waitedOver24h(sinceUnix: number, nowUnix: number): boolean {
  return sinceUnix > 0 && nowUnix - sinceUnix > 24 * 3600;
}

/* "assigned 3h ago", or '' while the assignment time is unset (0). */
export function assignedText(takenUnix: number, nowUnix: number, tr: Translate = t): string {
  if (takenUnix <= 0) return '';
  return tr('moderation.queue.assigned_ago', formatDuration(Math.max(0, nowUnix - takenUnix), tr));
}

/* "Back to queue in 5h"; "Back to queue soon" once the time has passed (the hourly cron
   hasn't run yet: never a negative countdown); '' while it is unset (0). */
export function returnText(returnsAtUnix: number, nowUnix: number, tr: Translate = t): string {
  if (returnsAtUnix <= 0) return '';
  if (returnsAtUnix <= nowUnix) return tr('moderation.queue.back_to_queue_soon');
  return tr('moderation.queue.back_to_queue_in', formatDuration(returnsAtUnix - nowUnix, tr));
}

/* The greeting's key for the reader's local hour. */
export function greetingKey(hour: number): QueueMessageKey {
  if (hour >= 5 && hour < 12) return 'moderation.queue.greeting_morning';
  if (hour >= 12 && hour < 18) return 'moderation.queue.greeting_afternoon';
  return 'moderation.queue.greeting_evening';
}

export type ActionOutcome = {reload: boolean, error?: string, taken?: number};

/* What to do with an answer of take, assign or unassign: reload after a success (the page's
   render has the new order, cards and counts) and after a 409 (the state moved: the row
   shows who holds the case now), and show errorMessage on a refusal. An answer that isn't
   JSON (a 404 page, a 500) is a generic failure. */
export function actionOutcome(status: number, body: any, fallback: string): ActionOutcome {
  const json = body && typeof body === 'object' ? body : null;
  if (status >= 200 && status < 300 && json) {
    return {reload: true, taken: Array.isArray(json.taken) ? json.taken.length : 0};
  }
  const error = typeof json?.errorMessage === 'string' && json.errorMessage ? json.errorMessage : fallback;
  return {reload: status === 409, error};
}

/* The recent searches, newest first, without duplicates. */
export function addRecentSearch(list: string[], query: string): string[] {
  const q = query.trim();
  if (!q) return list;
  return [q, ...list.filter((item) => item !== q)].slice(0, maxRecent);
}

/* The queue's link with the current filters (`base`, a path with or without a query) and the
   search `query`. */
export function recentSearchLink(base: string, query: string): string {
  const url = new URL(base, 'http://localhost');
  url.searchParams.set('q', query);
  return `${url.pathname}${url.search}`;
}

/* The recent searches' storage key: per instance (its sub-URL) and per moderator. They live in
   sessionStorage, as Explore's do, so they don't outlive the tab or reach another account. */
export function recentKey(appSubUrl: string, userId: string): string {
  return `moderation-queue-recent-searches:${appSubUrl}:${userId}`;
}

function readRecent(key: string): string[] {
  try {
    const list = JSON.parse(sessionStorage.getItem(key) ?? '[]');
    return Array.isArray(list) ? list.filter((item) => typeof item === 'string') : [];
  } catch {
    return [];
  }
}

function writeRecent(key: string, list: string[]) {
  try {
    sessionStorage.setItem(key, JSON.stringify(list));
  } catch {}
}

// A toast to show after the reload: the page is drawn again, so it is kept for the next one.
// Returns false when it couldn't be kept (no storage): the caller shows it before reloading.
function toastAfterReload(kind: 'info' | 'error', text: string): boolean {
  try {
    sessionStorage.setItem(toastKey, JSON.stringify({kind, text}));
    return true;
  } catch {
    return false;
  }
}

function showPendingToast() {
  try {
    const raw = sessionStorage.getItem(toastKey);
    if (!raw) return;
    sessionStorage.removeItem(toastKey);
    const {kind, text} = JSON.parse(raw);
    if (typeof text !== 'string') return;
    if (kind === 'error') showErrorToast(text);
    else showInfoToast(text);
  } catch {}
}

const nowUnix = () => Math.floor(Date.now() / 1000);

function fillTimes(root: Element) {
  const now = nowUnix();
  for (const el of root.querySelectorAll<HTMLElement>('[data-since]')) {
    const since = Number(el.getAttribute('data-since'));
    if (!since) continue;
    const text = el.querySelector('.moderation-waiting-text');
    if (text) text.textContent = formatDuration(Math.max(0, now - since));
    el.classList.toggle('urgent', waitedOver24h(since, now));
  }
  for (const el of root.querySelectorAll<HTMLElement>('[data-taken]')) {
    el.textContent = assignedText(Number(el.getAttribute('data-taken')), now);
  }
  for (const el of root.querySelectorAll<HTMLElement>('[data-returns]')) {
    el.textContent = returnText(Number(el.getAttribute('data-returns')), now);
  }
}

// One action at a time on the page: a second one (Take 1, then Take N) would take more than
// meant, and its toast would replace the first's. Only cleared when the page isn't reloaded.
let busy = false;

async function runAction(btn: HTMLElement) {
  if (busy) return;
  busy = true;
  const url = btn.getAttribute('data-queue-action');
  const data = new URLSearchParams(); // form fields: the handlers don't read JSON
  const count = btn.getAttribute('data-count');
  if (count) data.set('count', count);
  btn.setAttribute('disabled', '');
  let status = 0;
  let body: any = null;
  try {
    const resp = await POST(url, {data});
    status = resp.status;
    if (resp.headers.get('content-type')?.includes('application/json')) body = await resp.json();
  } catch {}
  const outcome = actionOutcome(status, body, t('moderation.queue.action_failed'));
  if (outcome.reload) {
    let kept = true;
    if (outcome.error) kept = toastAfterReload('error', outcome.error);
    else if (count && outcome.taken) kept = toastAfterReload('info', tn(outcome.taken, 'moderation.queue.took_1', 'moderation.queue.took_n', outcome.taken));
    if (kept) {
      window.location.reload();
    } else {
      // without storage the toast can't survive the reload: show it, and reload once it's read
      if (outcome.error) showErrorToast(outcome.error);
      setTimeout(() => window.location.reload(), 3000);
    }
    return;
  }
  busy = false;
  btn.removeAttribute('disabled');
  // a take option failed: close its menu and give the focus back to the button
  const menu = btn.closest<HTMLDialogElement>('dialog');
  if (menu?.open) menu.close();
  showErrorToast(outcome.error);
}

/* Whether a click at (x, y) is outside the rectangle: on a modal dialog's backdrop, whose
   clicks have the dialog itself as their target, as do clicks on its padding. */
export function isOutside(rect: {left: number, right: number, top: number, bottom: number}, x: number, y: number): boolean {
  return x < rect.left || x > rect.right || y < rect.top || y > rect.bottom;
}

function initTakeMenu(page: Element) {
  const toggle = page.querySelector<HTMLButtonElement>('[data-take-menu-toggle]');
  const menu = page.querySelector<HTMLDialogElement>('#moderation-take-menu');
  if (!toggle || !menu) return;
  const close = () => {
    if (menu.open) menu.close();
  };
  // closing gives the focus back to the button when it was in the menu
  menu.addEventListener('close', () => {
    toggle.setAttribute('aria-expanded', 'false');
    if (!document.activeElement || document.activeElement === document.body || menu.contains(document.activeElement)) toggle.focus();
  });
  toggle.addEventListener('click', () => {
    if (menu.open) {
      close();
      return;
    }
    // a sheet on a phone (1.5a mobile 8703:30024), a menu under the button otherwise (8703:29721)
    if (window.matchMedia(phoneQuery).matches) menu.showModal();
    else menu.show();
    toggle.setAttribute('aria-expanded', 'true');
    menu.querySelector<HTMLElement>('.moderation-take-option')?.focus();
  });
  menu.querySelector('[data-take-menu-close]')?.addEventListener('click', close);
  // a press on the sheet's backdrop or outside the menu closes it; one on its padding doesn't
  document.addEventListener('click', (e) => {
    if (!menu.open) return;
    const target = e.target as Node;
    const onBackdrop = target === menu && isOutside(menu.getBoundingClientRect(), e.clientX, e.clientY);
    if (onBackdrop || (!menu.contains(target) && !toggle.contains(target))) close();
  });
  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape' && menu.open) {
      e.preventDefault(); // a modal dialog would close itself without the focus moving back
      close();
      toggle.focus();
    }
  });
}

function initMenus(page: Element) {
  // the <details> menus close on a click outside them and on Escape, as a dropdown does
  document.addEventListener('click', (e) => {
    for (const menu of page.querySelectorAll<HTMLDetailsElement>('details.moderation-menu[open]')) {
      if (!menu.contains(e.target as Node)) menu.open = false;
    }
  });
  document.addEventListener('keydown', (e) => {
    if (e.key !== 'Escape') return;
    for (const menu of page.querySelectorAll<HTMLDetailsElement>('details.moderation-menu[open]')) {
      menu.open = false;
      menu.querySelector('summary')?.focus();
    }
  });
}

function initSearch(page: Element) {
  const form = page.querySelector<HTMLFormElement>('.moderation-search');
  const input = form?.querySelector<HTMLInputElement>('input[name="q"]');
  if (!form || !input) return;
  const phone = window.matchMedia(phoneQuery);
  const placeholder = () => {
    input.placeholder = input.getAttribute(phone.matches ? 'data-placeholder-phone' : 'data-placeholder-wide') ?? '';
  };
  placeholder();
  phone.addEventListener('change', placeholder);
  const key = recentKey(window.config.appSubUrl, page.getAttribute('data-user-id') ?? '');
  form.addEventListener('submit', () => writeRecent(key, addRecentSearch(readRecent(key), input.value)));

  const options = page.querySelector<HTMLElement>('[data-recent-searches]');
  const recent = readRecent(key);
  if (!options || !recent.length) return;
  const base = options.getAttribute('data-base') ?? '';
  options.replaceChildren(...recent.map((query) => {
    const link = document.createElement('a');
    link.className = 'moderation-menu-option';
    link.href = recentSearchLink(base, query);
    link.textContent = query;
    return link;
  }));
}

export function initModerationQueue() {
  const page = document.querySelector('.moderation-queue-page');
  if (!page) return;
  showPendingToast();

  const hello = page.querySelector<HTMLElement>('[data-greeting-name]');
  if (hello) hello.textContent = t(greetingKey(new Date().getHours()), hello.getAttribute('data-greeting-name'));

  fillTimes(page);
  setInterval(() => fillTimes(page), 60 * 1000);

  page.addEventListener('click', (e) => {
    const btn = (e.target as Element).closest<HTMLElement>('[data-queue-action]');
    if (!btn || btn.hasAttribute('disabled')) return;
    e.preventDefault();
    runAction(btn);
  });

  initTakeMenu(page);
  initMenus(page);
  initSearch(page);
}
