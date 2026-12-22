import {parseSourceRange} from './moderation-passage.ts';

test('parseSourceRange', () => {
  expect(parseSourceRange('12-40')).toEqual({start: 12, end: 40});
  expect(parseSourceRange('0-1')).toEqual({start: 0, end: 1});
  for (const bad of [null, '', '12', '12-', '-4', '40-12', '12-12', '012-40', '12-40x', ' 12-40', '1e3-2000']) {
    expect(parseSourceRange(bad)).toBeNull();
  }
});
