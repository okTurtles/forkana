/* The moderation queue's script strings (#542), translated by the server:
   custom/templates/moderation/queue.tmpl puts them, keyed by their locale key, as JSON in
   .moderation-queue-page's data-i18n (modules/page-i18n.ts). The English below is the
   fallback; page-i18n.test.ts checks that it is custom en-US's text and that the template
   sends every key. */

import {pageMessages} from '../modules/page-i18n.ts';

export const queueMessages = {
  'moderation.queue.greeting_morning': 'Good morning, %s',
  'moderation.queue.greeting_afternoon': 'Good afternoon, %s',
  'moderation.queue.greeting_evening': 'Good evening, %s',
  'moderation.queue.duration_minutes': '%dm',
  'moderation.queue.duration_hours': '%dh',
  'moderation.queue.duration_days': '%dd',
  'moderation.queue.assigned_ago': 'assigned %s ago',
  'moderation.queue.back_to_queue_in': 'Back to queue in %s',
  'moderation.queue.back_to_queue_soon': 'Back to queue soon',
  'moderation.queue.took_1': 'Took %d case',
  'moderation.queue.took_n': 'Took %d cases',
  'moderation.queue.action_failed': 'Something went wrong. Try again.',
};

export type QueueMessageKey = keyof typeof queueMessages;

const messages = pageMessages<QueueMessageKey>('.moderation-queue-page', queueMessages);
export const {t, tn, reset: resetQueueMessages} = messages;
