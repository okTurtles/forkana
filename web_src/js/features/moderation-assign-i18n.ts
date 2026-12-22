/* The script strings of Assign to… (#543), translated by the server:
   custom/templates/moderation/assign_picker.tmpl puts them, keyed by their locale key, as JSON
   in the picker's data-i18n (modules/page-i18n.ts). The English below is the fallback;
   page-i18n.test.ts checks that it is custom en-US's text and that the template sends every
   key. */

import {pageMessages} from '../modules/page-i18n.ts';

export const assignMessages = {
  'moderation.assign.you': 'You',
  'moderation.assign.at_limit': 'at the limit',
  'moderation.assign.not_admin': 'not a site admin',
  'moderation.assign.owner': 'owns the article',
  'moderation.assign.no_match': 'No moderator matches.',
  'moderation.assign.loading': 'Loading the moderators…',
  'moderation.assign.load_failed': 'The moderators couldn’t be loaded. Try again.',
  'moderation.assign.now_yours': '%s is now assigned to you.',
  'moderation.assign.now_theirs': '%[1]s is now assigned to %[2]s.',
  'moderation.assign.unassigned_done': '%s is no longer assigned to you. It’s back in the Queue.',
  'moderation.assign.unassigned_theirs': '%s is no longer assigned to anyone. It’s back in the Queue.',
  'moderation.assign.failed': 'Something went wrong. Try again.',
};

export type AssignMessageKey = keyof typeof assignMessages;

export const {t} = pageMessages<AssignMessageKey>('#moderation-assign-picker', assignMessages);
