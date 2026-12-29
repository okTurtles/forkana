/* The case page's script strings (#543), translated by the server:
   custom/templates/moderation/case.tmpl puts them, keyed by their locale key, as JSON in
   .moderation-case-page's data-i18n (modules/page-i18n.ts). The English below is the
   fallback; page-i18n.test.ts checks that it is custom en-US's text and that the template
   sends every key. */

import {pageMessages} from '../modules/page-i18n.ts';

export const caseMessages = {
  'moderation.case.moved': 'You moved this case from %[1]s to %[2]s. It’s the same case, with the same reporters.',
  'moderation.queue.whole_article': 'The whole article',
  'moderation.case.loading': 'Loading…',
  'moderation.case.load_failed': 'This couldn’t be loaded. Close it and try again.',
  'moderation.case.article_gone': 'The article can’t be read anymore.',
  'moderation.case.this_case': 'This case · %s',
  'moderation.case.change_n_of': 'Change %[1]d of %[2]d',
  'moderation.case.changes_1': '%d change',
  'moderation.case.changes_n': '%d changes',
  'moderation.case.changes_where': '%[1]d in the reported section · %[2]d elsewhere in the article',
  'moderation.case.compare_band': 'Reported section · %[1]s · case #%[2]d',
  'moderation.case.compare_none': 'Nothing changed in the article since the report.',
  'moderation.case.compare_unavailable': 'The article can’t be compared: the reported version is gone, or the README is missing or too large.',
  'moderation.case.missing_decision': 'Choose a decision.',
  'moderation.case.missing_deadline': 'Choose a deadline after today and at most %d days away.',
  'moderation.case.missing_passages': 'Tick at least one passage that needs a source.',
  'moderation.case.note_too_long': 'A note can be at most %d characters.',
  'moderation.case.closed_cases': 'The article’s other open cases closed with it:',
  'moderation.case.missing_reason': 'Write why the case is reopened.',
  'moderation.case.reason_too_long': 'The reason can be at most %d characters.',
  'moderation.case.missing_scope': 'Choose what to remove.',
  'moderation.case.missing_action': 'Choose the action on %s.',
  'moderation.case.missing_note_owner': 'Write a note to %s.',
  'moderation.case.missing_note_reporters': 'Explain the decision to the reporters.',
  'moderation.case.action_failed': 'Something went wrong. Try again.',
  'moderation.case.sources.marked': 'You marked a claim as sourced.',
  'moderation.case.sources.unmarked': 'You removed the sourced mark from a claim.',
  'moderation.case.sources.kept_waiting': 'The case is waiting for the owner’s sources again, until the same deadline.',
  'moderation.case.sources.closed': 'This case was closed in the meantime.',
  'moderation.case.sources.not_yours': 'This case isn’t assigned to you anymore.',
  'moderation.case.sources.cannot_act': 'You can’t act on this case anymore.',
  'moderation.case.sources.not_requested': 'Sources aren’t requested on this case anymore: it was decided or escalated in the meantime.',
  'moderation.case.sources.deadline_passed': 'The deadline for the sources has passed: decide the case instead of waiting.',
  'moderation.case.sources.bad_passages': 'That claim isn’t one of the flagged claims anymore.',
};

export type CaseMessageKey = keyof typeof caseMessages;

export const {t, tn} = pageMessages<CaseMessageKey>('.moderation-case-page', caseMessages);
