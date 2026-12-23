import {POST} from '../modules/fetch.ts';

/* What the moderation workspace's pages share (#542, #543): the phone breakpoint, the
   <details> menus, the clicks outside a dialog, and what a page keeps across its reload. */

// the phone layout of the moderation workspace (web_src/css/features/moderation.css)
export const phoneQuery = '(max-width: 767.98px)';

export const isPhone = () => window.matchMedia(phoneQuery).matches;

/* Whether a click at (x, y) is outside the rectangle: on a modal dialog's backdrop, whose
   clicks have the dialog itself as their target, as do clicks on its padding. */
export function isOutside(rect: {left: number, right: number, top: number, bottom: number}, x: number, y: number): boolean {
  return x < rect.left || x > rect.right || y < rect.top || y > rect.bottom;
}

/* The <details> menus close on a click outside them and on Escape, as a dropdown does, and
   only one is open at a time. */
export function initDetailsMenus(root: Element) {
  const openMenus = () => root.querySelectorAll<HTMLDetailsElement>('details.moderation-menu[open]');
  // a tap on a phone sheet's scrim (the <details>' ::before) targets the <details> itself
  document.addEventListener('click', (e) => {
    for (const menu of openMenus()) {
      if (e.target === menu || !menu.contains(e.target as Node)) menu.open = false;
    }
  });
  document.addEventListener('keydown', (e) => {
    if (e.key !== 'Escape') return;
    for (const menu of openMenus()) {
      menu.open = false;
      menu.querySelector('summary')?.focus();
    }
  });
  root.addEventListener('toggle', (e) => {
    const opened = e.target as HTMLDetailsElement;
    if (!opened.matches?.('details.moderation-menu') || !opened.open) return;
    for (const menu of openMenus()) {
      if (menu !== opened && !menu.contains(opened)) menu.open = false;
    }
  }, true);
}

/* Something to show after the page is drawn again: a page reloads after an action, so what
   confirms it is kept for the next load, under the key. Returns false when it couldn't be
   kept (no storage): the caller shows it before reloading. */
export function keepForReload(key: string, value: unknown): boolean {
  try {
    sessionStorage.setItem(key, JSON.stringify(value));
    return true;
  } catch {
    return false;
  }
}

/* What keepForReload kept under the key, once: it is removed as it is read. */
export function takeKept<T>(key: string): T | null {
  try {
    const raw = sessionStorage.getItem(key);
    if (!raw) return null;
    sessionStorage.removeItem(key);
    return JSON.parse(raw) as T;
  } catch {
    return null;
  }
}

/* The JSON body of an answer, or null when it isn't JSON (a 404 page, a 500). */
export async function jsonBody(resp: Response): Promise<any> {
  if (!resp.headers.get('content-type')?.includes('application/json')) return null;
  try {
    return await resp.json();
  } catch {
    return null;
  }
}

/* A refusal's translated errorMessage, or the fallback. */
export function errorText(body: any, fallback: string): string {
  return typeof body?.errorMessage === 'string' && body.errorMessage ? body.errorMessage : fallback;
}

/* POSTs form fields (the handlers don't read JSON): the status (0 when the request failed)
   and the JSON body, or null. */
export async function postForm(url: string, data: URLSearchParams): Promise<{status: number, body: any}> {
  try {
    const resp = await POST(url, {data});
    return {status: resp.status, body: await jsonBody(resp)};
  } catch {
    return {status: 0, body: null};
  }
}

/* One action at a time on the page, whichever script starts it (the queue's Take and Assign
   to…, the case page's decision and Assign to…): a second one would act on a page about to be
   drawn again. startAction returns false while one runs; endAction is called only when the
   page isn't reloaded. */
let acting = false;

export function startAction(): boolean {
  if (acting) return false;
  acting = true;
  return true;
}

export function endAction() {
  acting = false;
}

export const isActing = () => acting;
