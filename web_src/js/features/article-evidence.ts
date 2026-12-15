// The evidence agreement under the article editor (#158, shared/repo/evidence_agreement.tmpl):
// the writer must tick it to publish. The checkbox is "required", which the browser checks on
// a native submit (the first-article editor); the Edit tab and the change request editor,
// whose buttons submit the form by script, ask checkEvidenceAgreement() first. Either way an
// unticked box is not a silently disabled button: the page scrolls to the box and it turns
// red until it is ticked (Figma 7017:67157, note 7017:66410).

const boxSelector = '[data-role="evidence-agreement"]';

// markMissing shows the unticked agreement's state, which stays until the box is ticked
function markMissing(box: HTMLElement) {
  box.classList.add('is-missing');
  box.scrollIntoView({block: 'center', behavior: window.matchMedia('(prefers-reduced-motion: reduce)').matches ? 'auto' : 'smooth'});
}

function updateValidity(input: HTMLInputElement) {
  input.setCustomValidity(input.checked ? '' : (input.getAttribute('data-required-message') || ''));
  if (input.checked) input.closest(boxSelector)?.classList.remove('is-missing');
}

export function initArticleEvidenceAgreement() {
  for (const box of document.querySelectorAll<HTMLElement>(boxSelector)) {
    const input = box.querySelector<HTMLInputElement>('input[type="checkbox"]');
    if (!input || input.hasAttribute('data-evidence-initialized')) continue;
    input.setAttribute('data-evidence-initialized', '');
    updateValidity(input);
    input.addEventListener('change', () => updateValidity(input));
    // a native submit that the browser blocks
    input.addEventListener('invalid', () => markMissing(box));
  }
}

// checkEvidenceAgreement reports whether the agreement is ticked. When it is not, the box is
// brought into view, turns red and the browser says why. Without the box there is nothing to
// check.
export function checkEvidenceAgreement(): boolean {
  const box = document.querySelector<HTMLElement>(boxSelector);
  const input = box?.querySelector<HTMLInputElement>('input[type="checkbox"]');
  if (!input) return true;
  updateValidity(input);
  if (input.checked) return true;
  markMissing(box);
  input.focus({preventScroll: true});
  input.reportValidity();
  return false;
}
