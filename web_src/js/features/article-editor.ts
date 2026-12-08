import {createToastEditor} from './toast-editor.ts';
import {submitFormFetchAction} from './common-fetch-action.ts';
import {checkArticleSummary, initArticleSummary} from './article-summary.ts';
import {checkEvidenceAgreement, initArticleEvidenceAgreement} from './article-evidence.ts';
import {fomanticQuery} from '../modules/fomantic/base.ts';
import {createElementFromHTML} from '../utils/dom.ts';
import {svg} from '../svg.ts';
import {html, htmlRaw} from '../utils/html.ts';

// Convert markdown-style bold (**text**) to <strong> tags
function formatBoldText(text: string): string {
  // eslint-disable-next-line github/unescaped-html-literal
  return text.replace(/\*\*(.+?)\*\*/g, '<strong>$1</strong>');
}

// Create a confirmation modal with custom button text
function createForkConfirmModal(title: string, body: string, body2: string, confirmText: string, cancelText: string): HTMLElement {
  // Format bold text in body
  const formattedBody = formatBoldText(body);
  const formattedBody2 = formatBoldText(body2);

  return createElementFromHTML(html`
    <div class="ui g-modal-confirm modal fork-confirm-modal">
      <div class="header">
        ${htmlRaw(svg('octicon-alert', 24, 'fork-confirm-warning-icon'))}
        <span>${title}</span>
        <i class="close icon"></i>
      </div>
      <div class="content">
        <p class="fork-confirm-text">${htmlRaw(formattedBody)}</p>
        <p class="fork-confirm-text">${htmlRaw(formattedBody2)}</p>
      </div>
      <div class="actions">
        <button class="ui primary ok button">${htmlRaw(svg('octicon-check', 16))} ${confirmText}</button>
        <button class="ui cancel button">${htmlRaw(svg('octicon-x', 16))} ${cancelText}</button>
      </div>
    </div>
  `.trim());
}

// Show fork confirmation modal and return a promise that resolves to true if confirmed
function showForkConfirmModal(title: string, body: string, body2: string, confirmText: string, cancelText: string): Promise<boolean> {
  const modal = createForkConfirmModal(title, body, body2, confirmText, cancelText);
  return new Promise((resolve) => {
    let approved = false;
    const $modal = fomanticQuery(modal);
    $modal.modal({
      onApprove() {
        approved = true;
      },
      onHidden() {
        $modal.remove();
        resolve(approved);
      },
    }).modal('show');
  });
}

export function initArticleEditor() {
  const editForm = document.querySelector<HTMLFormElement>('#article-edit-form');
  if (!editForm) return;

  const textarea = document.querySelector<HTMLTextAreaElement>('#edit_area');
  if (!textarea) return;

  // Both the global DOM-ready init and the history view call this on page load. A second run
  // would mount another editor into the same container (detaching the first) and bind every
  // submit button twice; the stale editor's handler then submits first and the form's
  // is-loading guard drops the real one, committing the unchanged content. The history view
  // replaces the form when it loads the edit mode, so a fresh form is still initialized.
  if (editForm.hasAttribute('data-article-editor-initialized')) return;
  editForm.setAttribute('data-article-editor-initialized', '');

  // #475: the Summary is submitted with the article and required; every button below checks it
  initArticleSummary();
  initArticleEvidenceAgreement();

  // Initialize Toast UI Editor
  (async () => {
    const editor = await createToastEditor(textarea, {
      // #478: the editor is 1008px with the box's 1px top border ("Comment box" 7368:264944
      // in "Article view / Logged out - Edit" 7368:264887, and 7368:265054 in the phone frame
      // 7368:265013): the toolbar's 56px and a writing area that scrolls inside the rest,
      // as Form/Textarea 7368:264946 runs past the box there. The tip (Tip 7368:265012)
      // is under it, outside.
      height: '1007px',
      initialEditType: 'wysiwyg',
      // #469 (figma "Notes – Width system" 7368:275653): the Source editor is the 640px
      // column like the Visual one, with Write / Preview tabs instead of two panes
      previewStyle: 'tab',
      usageStatistics: false,
      hideModeSwitch: false,  // Allow mode switching
      // #469: opening the Edit tab must not scroll the page to the editor
      autofocus: false,
    });

    // Handle Fork Article button (fork and edit in user's own fork)
    const forkArticleButton = document.querySelector<HTMLButtonElement>('#fork-article-button');
    if (forkArticleButton && !forkArticleButton.classList.contains('disabled')) {
      forkArticleButton.addEventListener('click', async () => {
        if (!checkArticleSummary() || !checkEvidenceAgreement()) return;
        // Get confirmation modal content from data attributes
        const title = forkArticleButton.getAttribute('data-fork-confirm-title') || 'Confirm Fork';
        const body = forkArticleButton.getAttribute('data-fork-confirm-body') || 'Are you sure you want to fork this article?';
        const confirmText = forkArticleButton.getAttribute('data-fork-confirm-yes') || 'Yes, Fork';
        const cancelText = forkArticleButton.getAttribute('data-fork-confirm-cancel') || 'Cancel';
        const body2 = forkArticleButton.getAttribute('data-fork-confirm-body2') || '';

        // Show confirmation modal
        const confirmed = await showForkConfirmModal(title, body, body2, confirmText, cancelText);
        if (!confirmed) {
          return; // User cancelled, do nothing
        }

        // Set fork_and_edit to true, submit_change_request to false
        const forkAndEditField = document.querySelector<HTMLInputElement>('#fork_and_edit');
        const submitChangeRequestField = document.querySelector<HTMLInputElement>('#submit_change_request');
        if (forkAndEditField) forkAndEditField.value = 'true';
        if (submitChangeRequestField) submitChangeRequestField.value = 'false';

        // Update textarea with editor content before submission
        textarea.value = editor.getMarkdown();

        // Submit the form using fetch action to handle JSON redirect response
        await submitFormFetchAction(editForm);
      });
    }

    // Handle Pre-Submit Changes button (opens modal for title/description)
    const preSubmitChangesButton = document.querySelector<HTMLButtonElement>('#pre-submit-changes-button');
    const submitCRModal = document.querySelector<HTMLElement>('#submit-change-request-modal');

    if (preSubmitChangesButton && submitCRModal && !preSubmitChangesButton.classList.contains('disabled')) {
      const $modal = fomanticQuery(submitCRModal);
      const modalTitleInput = submitCRModal.querySelector<HTMLInputElement>('#modal-cr-title');
      const modalDescriptionInput = submitCRModal.querySelector<HTMLTextAreaElement>('#modal-cr-description');

      preSubmitChangesButton.addEventListener('click', () => {
        if (!checkArticleSummary() || !checkEvidenceAgreement()) return;
        // Clear previous values when opening modal
        if (modalTitleInput) modalTitleInput.value = '';
        if (modalDescriptionInput) modalDescriptionInput.value = '';

        // Show the modal
        $modal.modal({
          closable: true,
          onApprove: () => {
            // Validate title is not empty
            const title = modalTitleInput?.value.trim() || '';
            if (!title) {
              // Show validation error - add error class to field
              modalTitleInput?.closest('.field')?.classList.add('error');
              return false; // Prevent modal from closing
            }

            // Get values from modal
            const description = modalDescriptionInput?.value.trim() || '';

            // Set form hidden fields
            const forkAndEditField = document.querySelector<HTMLInputElement>('#fork_and_edit');
            const submitChangeRequestField = document.querySelector<HTMLInputElement>('#submit_change_request');
            const changeRequestTitleField = document.querySelector<HTMLInputElement>('#change_request_title');
            const changeRequestDescriptionField = document.querySelector<HTMLInputElement>('#change_request_description');

            if (forkAndEditField) forkAndEditField.value = 'false';
            if (submitChangeRequestField) submitChangeRequestField.value = 'true';
            if (changeRequestTitleField) changeRequestTitleField.value = title;
            if (changeRequestDescriptionField) changeRequestDescriptionField.value = description;

            // Update textarea with editor content before submission
            textarea.value = editor.getMarkdown();

            // Submit the form using fetch action to handle JSON redirect response
            submitFormFetchAction(editForm);

            return true; // Allow modal to close
          },
          onHidden: () => {
            // Clear error state when modal is closed
            modalTitleInput?.closest('.field')?.classList.remove('error');
          },
        }).modal('show');
      });

      // Clear error state when user starts typing in title field
      modalTitleInput?.addEventListener('input', () => {
        modalTitleInput.closest('.field')?.classList.remove('error');
      });
    }

    // Handle direct Submit Changes button (for repo owners - no modal needed)
    const submitChangesButton = document.querySelector<HTMLButtonElement>('#submit-changes-button');
    if (submitChangesButton && !submitChangesButton.classList.contains('disabled')) {
      submitChangesButton.addEventListener('click', async () => {
        if (!checkArticleSummary() || !checkEvidenceAgreement()) return;
        // Update textarea with editor content before submission
        textarea.value = editor.getMarkdown();

        // Submit the form using fetch action to handle JSON redirect response
        await submitFormFetchAction(editForm);
      });
    }
  })();
}
