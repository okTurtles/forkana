import {placeSourceFlags} from './article-source-requests.ts';

const esc = (s: string) => s.replace(/&/g, '&amp;').replace(/"/g, '&quot;');
const flag = (range: string) => `<span class="article-source-flag" data-source-flag="${esc(range)}">Needs a source <a href="?mode=edit">Cite this</a></span>`;
const claim = (range: string, text: string) => `<li class="article-source-claim" data-source-claim="${esc(range)}" hidden><q>${text}</q></li>`;

function render(article: string, flags: string[], claims: string[] = []) {
  document.body.innerHTML = `<div id="root">
    <section class="article-source-note"><ul class="article-source-claims"${claims.length ? ' hidden' : ''}>${claims.join('')}</ul></section>
    <div class="file-view article-content markup">${article}</div>
    <div data-role="article-source-flags" hidden>${flags.join('')}</div>
  </div>`;
  return document.querySelector('#root');
}

test('placeSourceFlags wraps a flagged paragraph with its marker', () => {
  const root = render('<p data-source-range="0-5">Intro.</p><p data-source-range="7-20">Born in 1900.</p>', [flag('7-20')], [claim('7-20', 'Born in 1900.')]);
  expect(placeSourceFlags(root)).toBe(1);
  const box = root.querySelector('.article-source-flagged');
  expect(box.tagName).toBe('DIV');
  expect(box.firstElementChild.matches('[data-source-flag="7-20"]')).toBe(true);
  expect(box.querySelector('p').textContent).toBe('Born in 1900.');
  expect(root.querySelector('p[data-source-range="0-5"]').closest('.article-source-flagged')).toBeNull();
  // marked in the article: its item in the card stays hidden
  expect(root.querySelector<HTMLElement>('.article-source-claims').hidden).toBe(true);
  expect(root.querySelector<HTMLElement>('[data-source-claim="7-20"]').hidden).toBe(true);
});

test('placeSourceFlags puts the marker inside a list item, and wraps a whole table', () => {
  const root = render('<ul><li data-source-range="1-4">a</li></ul><table data-source-range="5-9"><tbody><tr><td>b</td></tr></tbody></table>', [flag('1-4'), flag('5-9')]);
  expect(placeSourceFlags(root)).toBe(2);
  const li = root.querySelector('.article-content li');
  expect(li.classList.contains('article-source-flagged')).toBe(true);
  expect(li.firstElementChild.matches('[data-source-flag]')).toBe(true);
  const box = root.querySelector('table').parentElement;
  expect(box.matches('div.article-source-flagged')).toBe(true);
  expect(box.firstElementChild.matches('[data-source-flag="5-9"]')).toBe(true);
});

test('placeSourceFlags skips a block flagged twice, a missing block and a bad range', () => {
  const bad = '1-4"] , p[x="';
  const root = render('<p data-source-range="1-4">a</p>', [flag('1-4'), flag('1-4'), flag('8-9'), flag(bad)], [claim(bad, 'Bad range.')]);
  expect(root.querySelector('[data-role="article-source-flags"]').lastElementChild.getAttribute('data-source-flag')).toBe(bad);
  expect(placeSourceFlags(root)).toBe(1);
  expect(root.querySelectorAll('.article-source-flagged [data-source-flag]')).toHaveLength(1);
  // the others stay hidden in their store, the bad one included
  const store = root.querySelector('[data-role="article-source-flags"]');
  expect(store.querySelectorAll('[data-source-flag]')).toHaveLength(3);
  expect(Array.from(store.querySelectorAll('[data-source-flag]'), (f) => f.getAttribute('data-source-flag'))).toContain(bad);
  // and the bad one's claim is shown in the card
  expect(root.querySelector<HTMLElement>('.article-source-claims [data-source-claim]').hidden).toBe(false);
  expect(root.querySelector<HTMLElement>('.article-source-claims').hidden).toBe(false);
});

test('placeSourceFlags marks a nested list item when its parent item is flagged too', () => {
  const root = render('<ul><li data-source-range="1-20">outer<ul><li data-source-range="8-14">inner</li></ul></li></ul>', [flag('1-20'), flag('8-14')]);
  expect(placeSourceFlags(root)).toBe(2);
  expect(root.querySelector('[data-source-range="8-14"]').classList.contains('article-source-flagged')).toBe(true);
  expect(root.querySelector('[data-source-range="8-14"]').firstElementChild.matches('[data-source-flag="8-14"]')).toBe(true);
});

test('placeSourceFlags shows a claim whose block isn’t on the page in the note card', () => {
  const root = render('<p data-source-range="1-4">a</p>', [flag('1-4'), flag('8-9')], [claim('1-4', 'a'), claim('8-9', 'Gone since.')]);
  expect(placeSourceFlags(root)).toBe(1);
  const shown = root.querySelector<HTMLElement>('[data-source-claim="8-9"]');
  expect(shown.hidden).toBe(false);
  expect(shown.getAttribute('data-role')).toBe('article-source-claim');
  expect(root.querySelector<HTMLElement>('.article-source-claims').hidden).toBe(false);
  expect(root.querySelector<HTMLElement>('[data-source-claim="1-4"]').hidden).toBe(true);
});

test('placeSourceFlags does nothing without the store or the article', () => {
  document.body.innerHTML = '<div id="root"><p data-source-range="1-4">a</p></div>';
  expect(placeSourceFlags(document.querySelector('#root'))).toBe(0);
});
