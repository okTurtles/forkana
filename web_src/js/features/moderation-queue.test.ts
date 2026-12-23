import {actionOutcome, addRecentSearch, assignedText, formatDuration, greetingKey, recentKey, recentSearchLink, returnText, waitedOver24h} from './moderation-queue.ts';
import {isOutside} from './moderation-ui.ts';

const now = 1_765_400_000;

test('formatDuration is compact: minutes, hours under 48, then days', () => {
  expect(formatDuration(0)).toBe('1m');
  expect(formatDuration(10 * 60)).toBe('10m');
  expect(formatDuration(3600)).toBe('1h');
  expect(formatDuration(26 * 3600)).toBe('26h');
  expect(formatDuration(48 * 3600 - 1)).toBe('47h');
  expect(formatDuration(3 * 86400 + 5)).toBe('3d');
});

test('waitedOver24h', () => {
  expect(waitedOver24h(now - 24 * 3600, now)).toBe(false);
  expect(waitedOver24h(now - 24 * 3600 - 1, now)).toBe(true);
  expect(waitedOver24h(0, now)).toBe(false);
});

test('assignedText hides an unset time', () => {
  expect(assignedText(0, now)).toBe('');
  expect(assignedText(now - 3 * 3600, now)).toBe('assigned 3h ago');
});

test('returnText counts down, then says soon, never negative', () => {
  expect(returnText(0, now)).toBe('');
  expect(returnText(now + 5 * 3600, now)).toBe('Back to queue in 5h');
  expect(returnText(now + 30, now)).toBe('Back to queue in 1m');
  expect(returnText(now, now)).toBe('Back to queue soon');
  expect(returnText(now - 600, now)).toBe('Back to queue soon');
});

test('greetingKey follows the hour', () => {
  expect(greetingKey(6)).toBe('moderation.queue.greeting_morning');
  expect(greetingKey(11)).toBe('moderation.queue.greeting_morning');
  expect(greetingKey(12)).toBe('moderation.queue.greeting_afternoon');
  expect(greetingKey(18)).toBe('moderation.queue.greeting_evening');
  expect(greetingKey(2)).toBe('moderation.queue.greeting_evening');
});

test('actionOutcome reloads after a success and a 409, shows errorMessage', () => {
  expect(actionOutcome(200, {taken: [{index: 1}, {index: 2}], mine: 2, room_left: 8}, 'x')).toEqual({reload: true, taken: 2});
  expect(actionOutcome(200, {taken: [], mine: 1, room_left: 9}, 'x')).toEqual({reload: true, taken: 0});
  expect(actionOutcome(409, {code: 'already_assigned', errorMessage: 'This case is already assigned.'}, 'x'))
    .toEqual({reload: true, error: 'This case is already assigned.'});
  expect(actionOutcome(422, {code: 'bad_count', errorMessage: 'Bad count'}, 'x')).toEqual({reload: false, error: 'Bad count'});
  expect(actionOutcome(404, {errorMessage: 'Not found'}, 'x')).toEqual({reload: false, error: 'Not found'});
  // not JSON: a 404 page, a 500, a network failure
  expect(actionOutcome(500, null, 'Something went wrong.')).toEqual({reload: false, error: 'Something went wrong.'});
  expect(actionOutcome(0, null, 'Something went wrong.')).toEqual({reload: false, error: 'Something went wrong.'});
  expect(actionOutcome(200, null, 'Something went wrong.')).toEqual({reload: false, error: 'Something went wrong.'});
});

test('recentSearchLink keeps the filters and sets q', () => {
  expect(recentSearchLink('/-/moderation', 'foo bar')).toBe('/-/moderation?q=foo+bar');
  expect(recentSearchLink('/sub/-/moderation?tab=forks&q=old', 'new')).toBe('/sub/-/moderation?tab=forks&q=new');
});

test('recentKey is per sub-URL and per moderator', () => {
  expect(recentKey('', '1')).not.toBe(recentKey('', '2'));
  expect(recentKey('/a', '1')).not.toBe(recentKey('/b', '1'));
});

test('isOutside: the backdrop, not the padding', () => {
  const rect = {left: 0, right: 375, top: 572, bottom: 812};
  expect(isOutside(rect, 100, 300)).toBe(true);
  expect(isOutside(rect, 4, 805)).toBe(false);
});

test('addRecentSearch keeps the five newest, without duplicates', () => {
  expect(addRecentSearch([], '  ')).toEqual([]);
  expect(addRecentSearch(['a', 'b'], ' b ')).toEqual(['b', 'a']);
  expect(addRecentSearch(['1', '2', '3', '4', '5'], '6')).toEqual(['6', '1', '2', '3', '4']);
});
