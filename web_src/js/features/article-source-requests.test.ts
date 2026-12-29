import {placeSourceFlags} from './article-source-requests.ts';

const flag = (range: string) => `<span class="article-source-flag" data-source-flag="${range}">Needs a source <a href="?mode=edit">Cite this</a></span>`;

function render(article: string, flags: string[]) {
  document.body.innerHTML = `<div id="root">
    <div class="file-view article-content markup">${article}</div>
    <div data-role="article-source-flags" hidden>${flags.join('')}</div>
  </div>`;
  return document.querySelector('#root');
}

test('placeSourceFlags wraps a flagged paragraph with its marker', () => {
  const root = render('<p data-source-range="0-5">Intro.</p><p data-source-range="7-20">Born in 1900.</p>', [flag('7-20')]);
  expect(placeSourceFlags(root)).toBe(1);
  const box = root.querySelector('.article-source-flagged');
  expect(box.tagName).toBe('DIV');
  expect(box.firstElementChild.matches('[data-source-flag="7-20"]')).toBe(true);
  expect(box.querySelector('p').textContent).toBe('Born in 1900.');
  expect(root.querySelector('p[data-source-range="0-5"]').closest('.article-source-flagged')).toBeNull();
});

test('placeSourceFlags puts the marker inside a list item or a table cell', () => {
  const root = render('<ul><li data-source-range="1-4">a</li></ul><table><tbody><tr><td data-source-range="5-9">b</td></tr></tbody></table>', [flag('1-4'), flag('5-9')]);
  expect(placeSourceFlags(root)).toBe(2);
  const li = root.querySelector('li');
  expect(li.classList.contains('article-source-flagged')).toBe(true);
  expect(li.firstElementChild.matches('[data-source-flag]')).toBe(true);
  expect(root.querySelector('td').firstElementChild.matches('[data-source-flag="5-9"]')).toBe(true);
});

test('placeSourceFlags skips a block flagged twice, a missing block and a bad range', () => {
  const root = render('<p data-source-range="1-4">a</p>', [flag('1-4'), flag('1-4'), flag('8-9'), flag('1-4"] , p[x="')]);
  expect(placeSourceFlags(root)).toBe(1);
  expect(root.querySelectorAll('.article-source-flagged [data-source-flag]')).toHaveLength(1);
  // the others stay hidden in their store
  expect(root.querySelectorAll('[data-role="article-source-flags"] [data-source-flag]')).toHaveLength(3);
});

test('placeSourceFlags does nothing without the store or the article', () => {
  document.body.innerHTML = '<div id="root"><p data-source-range="1-4">a</p></div>';
  expect(placeSourceFlags(document.querySelector('#root'))).toBe(0);
});
