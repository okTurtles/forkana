import {markdownLinkAt, parseSubjectURL} from './link-card.ts';

test('parseSubjectURL (#158)', () => {
  expect(parseSubjectURL('subject/Apollo 11/Tom66#crew')).toEqual({subject: 'Apollo 11', owner: 'Tom66'});
  expect(parseSubjectURL('subject/Operation %22Desert Storm%22')).toEqual({subject: 'Operation "Desert Storm"', owner: ''});
  expect(parseSubjectURL('https://example.org')).toBeNull();
});

test('markdownLinkAt finds the internal link around the caret (#158)', () => {
  const line = 'See [Mercury](subject/Mercury (planet)) and [x](https://e.org).';
  expect(markdownLinkAt(line, 6)).toEqual({start: 4, end: 39, label: 'Mercury', url: 'subject/Mercury (planet)'});
  expect(markdownLinkAt(line, 20)?.label).toBe('Mercury');
  expect(markdownLinkAt(line, 2)).toBeNull();
  expect(markdownLinkAt(line, 45)).toBeNull(); // not an internal link
});

test('markdownLinkAt: "\\\\[" opens a link, "\\[" doesn\'t, an image is no link (review of 2026-12-14, #14)', () => {
  expect(markdownLinkAt('a \\\\[X](subject/X) b', 5)).toEqual({start: 4, end: 18, label: 'X', url: 'subject/X'});
  expect(markdownLinkAt('a \\[X](subject/X) b', 5)).toBeNull();
  expect(markdownLinkAt('a ![X](subject/X) b', 5)).toBeNull();
  expect(markdownLinkAt('a \\![X](subject/X) b', 6)?.label).toBe('X');
});
