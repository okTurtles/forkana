import {GET} from '../modules/fetch.ts';
import {showGlobalErrorMessage} from '../bootstrap.ts';
import {fomanticQuery} from '../modules/fomantic/base.ts';
import {queryElems} from '../utils/dom.ts';
import {registerGlobalInitFunc, registerGlobalSelectorFunc} from '../modules/observer.ts';
import {initAvatarUploaderWithCropper} from './comp/Cropper.ts';
import {initCompSearchRepoBox} from './comp/SearchRepoBox.ts';

const {appUrl} = window.config;

// The viewer the most recently shown page was rendered for (its "forkana-viewer" meta: a
// user id, or empty when signed out).
const LAST_VIEWER_KEY = 'forkana:last-viewer';

/** Must a page restored from the back/forward cache be reloaded? When the viewer it was
   rendered for is not the one the latest page was rendered for (the user signed in or out
   since), or when that cannot be told (no meta, no storage). */
export function bfcacheRestoreNeedsReload(renderedFor: string | null, lastViewer: string | null): boolean {
  if (renderedFor === null || lastViewer === null) return true;
  return renderedFor !== lastViewer;
}

function readLastViewer(): string | null {
  try {
    return window.localStorage.getItem(LAST_VIEWER_KEY);
  } catch {
    return null;
  }
}

function writeLastViewer(viewer: string | null) {
  if (viewer === null) return;
  try {
    window.localStorage.setItem(LAST_VIEWER_KEY, viewer);
  } catch {
    // storage unavailable: every restored page is reloaded, as before
  }
}

export function initPageShowBfcacheReload() {
  // When navigating with the browser back/forward buttons, the page may be restored
  // from the back/forward cache (bfcache) instead of being re-requested from the server.
  // The server's "no-cache" Cache-Control headers do not apply to the bfcache, so a user
  // who signed out (or signed in) could still see a stale page rendered for the previous
  // auth state: such a page is reloaded. Any other one is shown exactly as it was left,
  // without loading it again (#431 item 1: Back returns to the same place on the page).
  // This relies on a rendered page following every change of viewer (the sign-in and
  // sign-out redirects do). A session that ends without one (expired on the server, a
  // sign-out answered with JSON) leaves the last viewer stale, so a page restored after
  // it is shown as it was rendered until the next page load records the new viewer.
  const renderedFor = document.querySelector<HTMLMetaElement>('meta[name="forkana-viewer"]')?.content ?? null;
  writeLastViewer(renderedFor);
  window.addEventListener('pageshow', (e: PageTransitionEvent) => {
    if (!e.persisted) return;
    if (bfcacheRestoreNeedsReload(renderedFor, readLastViewer())) {
      window.location.reload();
    } else {
      writeLastViewer(renderedFor);
    }
  });
}

// #538: signed in, the phone's ☰ opens the account drawer (#navbar-drawer) instead of
// unfolding the navbar. It closes on its ×, the overlay, Escape, and when the window grows
// past the phone width (the drawer is phone-only).
function initHeadNavbarDrawer(btn: HTMLElement, drawer: HTMLElement) {
  const phone = window.matchMedia('(max-width: 767.98px)');
  // on the document while the drawer is open: a tap on the panel's padding moves the focus
  // to <body>, and the keys must keep working from there
  const onKeydown = (e: KeyboardEvent) => {
    if (e.key === 'Escape') {
      close();
      return;
    }
    if (e.key !== 'Tab') return;
    // a modal dialog: Tab cycles through the drawer's own links and buttons
    const focusables = drawer.querySelectorAll<HTMLElement>('a[href], button');
    const first = focusables[0], last = focusables[focusables.length - 1];
    const inside = drawer.contains(document.activeElement);
    if (e.shiftKey && (!inside || document.activeElement === first)) {
      e.preventDefault();
      last.focus();
    } else if (!e.shiftKey && (!inside || document.activeElement === last)) {
      e.preventDefault();
      first.focus();
    }
  };
  function close() {
    if (drawer.hidden) return;
    drawer.hidden = true;
    document.removeEventListener('keydown', onKeydown);
    document.documentElement.classList.remove('navbar-drawer-open');
    btn.setAttribute('aria-expanded', 'false');
    btn.focus();
  }
  btn.addEventListener('click', () => {
    drawer.hidden = false;
    document.addEventListener('keydown', onKeydown);
    document.documentElement.classList.add('navbar-drawer-open');
    btn.setAttribute('aria-expanded', 'true');
    drawer.querySelector<HTMLElement>('.navbar-drawer-close').focus();
  });
  for (const el of drawer.querySelectorAll('[data-navbar-drawer-close]')) {
    el.addEventListener('click', close);
  }
  phone.addEventListener('change', () => {
    if (!phone.matches) close();
  });
}

export function initHeadNavbarContentToggle() {
  const navbar = document.querySelector('#navbar');
  const btn = document.querySelector<HTMLElement>('#navbar-expand-toggle');
  if (!navbar || !btn) return;

  const drawer = document.querySelector<HTMLElement>('#navbar-drawer');
  if (drawer) {
    initHeadNavbarDrawer(btn, drawer);
    return;
  }

  btn.addEventListener('click', () => {
    const isExpanded = btn.classList.contains('active');
    navbar.classList.toggle('navbar-menu-open', !isExpanded);
    btn.classList.toggle('active', !isExpanded);
  });
}

export function initFootLanguageMenu() {
  document.querySelector('.ui.dropdown .menu.language-menu')?.addEventListener('click', async (e) => {
    const item = (e.target as HTMLElement).closest('.item');
    if (!item) return;
    e.preventDefault();
    await GET(item.getAttribute('data-url'));
    window.location.reload();
  });
}

export function initGlobalDropdown() {
  // do not init "custom" dropdowns, "custom" dropdowns are managed by their own code.
  registerGlobalSelectorFunc('.ui.dropdown:not(.custom)', (el) => {
    const $dropdown = fomanticQuery(el);
    if ($dropdown.data('module-dropdown')) return; // do not re-init if other code has already initialized it.

    $dropdown.dropdown('setting', {hideDividers: 'empty'});

    if (el.classList.contains('jump')) {
      // The "jump" means this dropdown is mainly used for "menu" purpose,
      // clicking an item will jump to somewhere else or trigger an action/function.
      // When a dropdown is used for non-refresh actions with tippy,
      // it must have this "jump" class to hide the tippy when dropdown is closed.
      $dropdown.dropdown('setting', {
        action: 'hide',
        onShow() {
          // hide associated tooltip while dropdown is open
          this._tippy?.hide();
          this._tippy?.disable();
        },
        onHide() {
          this._tippy?.enable();
          // eslint-disable-next-line unicorn/no-this-assignment
          const elDropdown = this;

          // hide all tippy elements of items after a while. eg: use Enter to click "Copy Link" in the Issue Context Menu
          setTimeout(() => {
            const $dropdown = fomanticQuery(elDropdown);
            if ($dropdown.dropdown('is hidden')) {
              queryElems(elDropdown, '.menu > .item', (el) => el._tippy?.hide());
            }
          }, 2000);
        },
      });
    }

    // Special popup-directions, prevent Fomantic from guessing the popup direction.
    // With default "direction: auto", if the viewport height is small, Fomantic would show the popup upward,
    //   if the dropdown is at the beginning of the page, then the top part would be clipped by the window view.
    //   eg: Issue List "Sort" dropdown
    // But we can not set "direction: downward" for all dropdowns, because there is a bug in dropdown menu positioning when calculating the "left" position,
    //   which would make some dropdown popups slightly shift out of the right viewport edge in some cases.
    //   eg: the "Create New Repo" menu on the navbar.
    if (el.classList.contains('upward')) $dropdown.dropdown('setting', 'direction', 'upward');
    if (el.classList.contains('downward')) $dropdown.dropdown('setting', 'direction', 'downward');
  });
}

export function initGlobalComponent() {
  fomanticQuery('.ui.menu.tabular:not(.custom) .item').tab();
  registerGlobalInitFunc('initAvatarUploader', initAvatarUploaderWithCropper);
  registerGlobalInitFunc('initSearchRepoBox', initCompSearchRepoBox);
}

// for performance considerations, it only uses performant syntax
function attachInputDirAuto(el: Partial<HTMLInputElement | HTMLTextAreaElement>) {
  if (el.type !== 'hidden' &&
    el.type !== 'checkbox' &&
    el.type !== 'radio' &&
    el.type !== 'range' &&
    el.type !== 'color') {
    el.dir = 'auto';
  }
}

export function initGlobalInput() {
  registerGlobalSelectorFunc('input, textarea', attachInputDirAuto);
  registerGlobalInitFunc('initInputAutoFocusEnd', (el: HTMLInputElement) => {
    el.focus(); // expects only one such element on one page. If there are many, then the last one gets the focus.
    el.setSelectionRange(el.value.length, el.value.length);
  });
}

/**
 * Too many users set their ROOT_URL to wrong value, and it causes a lot of problems:
 *   * Cross-origin API request without correct cookie
 *   * Incorrect href in <a>
 *   * ...
 * So we check whether current URL starts with AppUrl(ROOT_URL).
 * If they don't match, show a warning to users.
 */
export function checkAppUrl() {
  const curUrl = window.location.href;
  // some users visit "https://domain/gitea" while appUrl is "https://domain/gitea/", there should be no warning
  if (curUrl.startsWith(appUrl) || `${curUrl}/` === appUrl) {
    return;
  }
  showGlobalErrorMessage(`Your ROOT_URL in app.ini is "${appUrl}", it's unlikely matching the site you are visiting.
Mismatched ROOT_URL config causes wrong URL links for web UI/mail content/webhook notification/OAuth2 sign-in.`, 'warning');
}

export function checkAppUrlScheme() {
  const curUrl = window.location.href;
  // some users visit "http://domain" while appUrl is "https://domain", COOKIE_SECURE makes it impossible to sign in
  if (curUrl.startsWith('http:') && appUrl.startsWith('https:')) {
    showGlobalErrorMessage(`This instance is configured to run under HTTPS (by ROOT_URL config), you are accessing by HTTP. Mismatched scheme might cause problems for sign-in/sign-up.`, 'warning');
  }
}
