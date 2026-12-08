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
