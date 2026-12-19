import {confirmationText, filterModerators, orderModerators, unassignedKept} from './moderation-assign.ts';
import type {Moderator} from './moderation-assign.ts';

const mod = (id: number, name: string): Moderator => ({id, name, avatar: '', mine: 0, at_limit: false, is_admin: false});
const sarah = {id: 1, name: 'sarahp', avatar: ''};
const sophia = {id: 2, name: 'sophiab', avatar: ''};

test('confirmationText: the green message after Assign to… and Unassign me', () => {
  expect(confirmationText('Moon Landing', sophia, sarah, 1)).toBe('Moon Landing is now assigned to sophiab.');
  expect(confirmationText('Moon Landing', sarah, null, 1)).toBe('Moon Landing is now assigned to you.');
  expect(confirmationText('Moon Landing', null, sarah, 1)).toBe('Moon Landing is no longer assigned to you. It’s back in the Queue.');
  expect(confirmationText('Moon Landing', null, sophia, 1)).toBe('Moon Landing is no longer assigned to anyone. It’s back in the Queue.');
});

test('orderModerators puts the doer first, the others as sorted', () => {
  expect(orderModerators([mod(3, 'anna'), mod(1, 'sarahp'), mod(2, 'zed')], 1).map((m) => m.id)).toEqual([1, 3, 2]);
});

test('filterModerators matches the name, ignoring case', () => {
  const list = [mod(3, 'Anna'), mod(2, 'sophiab')];
  expect(filterModerators(list, 'SOPH').map((m) => m.id)).toEqual([2]);
  expect(filterModerators(list, '  ')).toHaveLength(2);
});

test('unassignedKept: the message, and Undo gives the case back to the doer', () => {
  expect(unassignedKept('/-/moderation/cases/7', 'Moon Landing', 1)).toEqual({
    text: 'Moon Landing is no longer assigned to you. It’s back in the Queue.',
    undo: {link: '/-/moderation/cases/7', assignee: 1},
  });
});
