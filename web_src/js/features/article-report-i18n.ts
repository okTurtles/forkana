/* The report form's strings (article-report.ts), translated by the server:
   custom/templates/shared/repo/report_dialog.tmpl puts them as JSON in the dialog's
   data-i18n (modules/page-i18n.ts). The English is the fallback; page-i18n.test.ts checks it
   against custom en-US and the template. */

import {pageMessages} from '../modules/page-i18n.ts';

export const reportMessages = {
  'moderation.report.part_placeholder': 'Choose a section',
  'moderation.report.part_intro': 'Introduction',
  'moderation.report.part_whole': 'The whole article',
  'moderation.report.explanation_label': 'Why you ticked “%s”',
  'moderation.report.explanation_missing': 'Tell us why you ticked “%s”.',
  'moderation.report.loading': 'Loading the report form…',
  'moderation.report.load_failed': 'The report form couldn’t be loaded. Close it and try again.',
  'moderation.report.submit_failed': 'Your report couldn’t be sent: %s',
  'moderation.report.done_repeated_1': 'You had already reported %s on this part, and it is still waiting for a decision, so only the other reasons were filed.',
  'moderation.report.done_repeated_n': 'You had already reported %s on this part, and they are still waiting for a decision, so only the other reasons were filed.',
  'moderation.report.done_all_repeated_1': 'You had already reported this on this part, and it is still waiting for a decision, so nothing new was filed.',
  'moderation.report.done_all_repeated_n': 'You had already reported these on this part, and they are still waiting for a decision, so nothing new was filed.',
  'moderation.report.done_counts': 'Your reports: %s · %s.',
  'moderation.report.done_filed_1': '%d filed',
  'moderation.report.done_filed_n': '%d filed',
  'moderation.report.done_upheld_1': '%d upheld',
  'moderation.report.done_upheld_n': '%d upheld',
  'help.report.group_harmful': 'Harmful or unsafe',
  'help.report.group_accuracy': 'Accuracy and quality',
  'moderation.report.reason.child_safety.caption': 'Sexualises, exploits or endangers minors. Reviewed first.',
  'moderation.report.reason.child_safety.caption_short': 'Endangers minors. Reviewed first.',
  'moderation.report.reason.child_safety.placeholder': 'What did you see, and where?',
  'moderation.report.reason.hate_or_harassment.caption': 'Attacks people for who they are, or targets a specific person.',
  'moderation.report.reason.hate_or_harassment.caption_short': 'Attacks people, or targets someone.',
  'moderation.report.reason.hate_or_harassment.placeholder': 'Who is attacked or targeted, and how?',
  'moderation.report.reason.doxxing.caption': 'Shares someone’s private details, like a home address or phone number.',
  'moderation.report.reason.doxxing.caption_short': 'Shares private details, like an address.',
  'moderation.report.reason.doxxing.placeholder': 'Which private details are shared?',
  'moderation.report.reason.graphic_violence.caption': 'Shows real gore or violence.',
  'moderation.report.reason.graphic_violence.placeholder': 'What is shown, and where?',
  'moderation.report.reason.adult_sexual_content.caption': 'Sexually explicit text or images.',
  'moderation.report.reason.adult_sexual_content.placeholder': 'What is explicit, and where?',
  'moderation.report.reason.illegal_in_region.caption': 'Breaks the law where you live. It may be hidden only there.',
  'moderation.report.reason.illegal_in_region.caption_short': 'Breaks the law where you live.',
  'moderation.report.reason.illegal_in_region.placeholder': 'Which law does it break, and where?',
  'moderation.report.reason.no_source.caption': 'A factual claim with no source, or with a source nobody can check.',
  'moderation.report.reason.no_source.caption_short': 'A claim nobody else could check.',
  'moderation.report.reason.no_source.placeholder': 'Which claim has no source?',
  'moderation.report.reason.plagiarism_or_copyright.caption': 'Copied from somewhere else without credit or permission.',
  'moderation.report.reason.plagiarism_or_copyright.caption_short': 'Copied without credit or permission.',
  'moderation.report.reason.plagiarism_or_copyright.placeholder': 'What was copied, and from where?',
  'moderation.report.reason.off_topic_or_spam.caption': 'Unrelated to the subject, advertising, or repeated content.',
  'moderation.report.reason.off_topic_or_spam.caption_short': 'Unrelated, ads, or repeated content.',
  'moderation.report.reason.off_topic_or_spam.placeholder': 'What is unrelated or repeated?',
  'moderation.report.reason.something_else.caption': 'Anything not listed above.',
  'moderation.report.reason.something_else.placeholder': 'What’s wrong with it?',
} as const;

export type ReportMessageKey = keyof typeof reportMessages;

export const {t, tn} = pageMessages<ReportMessageKey>('dialog[data-role="article-report"]', reportMessages);
