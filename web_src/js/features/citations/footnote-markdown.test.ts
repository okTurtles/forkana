import {
  appendFootnoteDefinition,
  countReferencesBefore,
  footnoteDefinitionText,
  referenceAt,
  removeFootnoteReference,
  replaceFootnoteDefinition,
  footnoteDefinitions,
  footnoteSources,
  nextFootnoteLabel,
  plainCitationSummary,
  referenceNumberAt,
  referencedLabels,
} from './footnote-markdown.ts';

const article = [
  'Luna 2 reached the Moon first.[^luna] Apollo 11 landed in 1969.[^1]',
  '',
  'Apollo 11 again.[^1] Inline `[^code]` is not a reference.',
  '',
  '```',
  '[^fenced]: not a definition, nor [^fenced] a reference',
  '```',
  '',
  '[^1]: ["Manned Space Chronology: Apollo_11"](https://spaceline.org/x). *spaceline.org*. Retrieved 6 February 2008.',
  '[^luna]: "Luna 2". *NASA–NSSDC*.',
  '[^unused]: never cited',
].join('\n');

test('footnoteDefinitions and referencedLabels', () => {
  expect(Array.from(footnoteDefinitions(article).keys())).toEqual(['1', 'luna', 'unused']);
  expect(referencedLabels(article)).toEqual(['luna', '1']);
});

test('footnoteSources are numbered by first use', () => {
  expect(footnoteSources(article).map((s) => [s.label, s.number])).toEqual([['luna', 1], ['1', 2]]);
});

test('nextFootnoteLabel', () => {
  expect(nextFootnoteLabel(article)).toBe('2');
  expect(nextFootnoteLabel('')).toBe('1');
  expect(nextFootnoteLabel('a[^3] b[^7]\n\n[^3]: x\n[^7]: y')).toBe('8');
});

test('referenceNumberAt', () => {
  const defined = new Set(['luna', '1']);
  expect(referenceNumberAt('Luna 2[^luna] and', 'new', defined)).toBe(2);
  expect(referenceNumberAt('Luna 2[^luna] and Apollo[^1] and', 'luna', defined)).toBe(1);
  expect(referenceNumberAt('', 'new', defined)).toBe(1);
  // a reference without a definition gets no number when rendered (review 2 #4)
  expect(referenceNumberAt('A[^todo] b[^1] c', '2', defined)).toBe(2);
});

test('a "[^1]:" in running text is a reference (review 2 #22)', () => {
  expect(referencedLabels('See[^1]: details.\n\n[^2]: not a reference')).toEqual(['1']);
});

test('appendFootnoteDefinition', () => {
  expect(appendFootnoteDefinition('Text.', '1', 'A.')).toBe('Text.\n\n[^1]: A.\n');
  expect(appendFootnoteDefinition('Text.\n\n[^1]: A.\n', '2', 'B.')).toBe('Text.\n\n[^1]: A.\n[^2]: B.\n');
  expect(appendFootnoteDefinition('', '1', 'A.')).toBe('[^1]: A.\n');
  // a code block left open is closed first (review 2 #21)
  expect(appendFootnoteDefinition('Text\n```js\ncode', '1', 'A.')).toBe('Text\n```js\ncode\n```\n\n[^1]: A.\n');
  expect(appendFootnoteDefinition('Text\n~~~~\ncode\n', '1', 'A.')).toBe('Text\n~~~~\ncode\n~~~~\n\n[^1]: A.\n');
});

test('plainCitationSummary', () => {
  expect(plainCitationSummary('"Luna 2". *NASA–NSSDC*.')).toEqual({title: '"Luna 2"', publisher: 'NASA–NSSDC'});
  expect(plainCitationSummary('["Manned Space Chronology: Apollo\\_11"](https://x). *spaceline.org*.'))
    .toEqual({title: '"Manned Space Chronology: Apollo_11"', publisher: 'spaceline.org'});
  expect(plainCitationSummary('Chaikin, Andrew (1994). *A Man on the Moon* (1st ed.). Viking.'))
    .toEqual({title: 'A Man on the Moon', publisher: ''});
  // quotes in a title, escaped markers in the text (review 2 #23)
  expect(plainCitationSummary('["The "Moon" hoax"](https://x). *Site*.')).toEqual({title: '"The "Moon" hoax"', publisher: 'Site'});
  expect(plainCitationSummary('"The "Moon" hoax". Retrieved 1 October 2026.').title).toBe('"The "Moon" hoax"');
  expect(plainCitationSummary('Notes on 5\\*3 and a\\_b.').title).toBe('Notes on 5*3 and a_b.');
});

test('editing a citation (#158): replace, count, remove', () => {
  const md = 'A.[^1] B.[^2] C.[^1]\n\n`[^1]` code\n\n[^1]: One.\n[^2]: Two.\n';
  expect(replaceFootnoteDefinition(md, '2', 'Deux.')).toBe('A.[^1] B.[^2] C.[^1]\n\n`[^1]` code\n\n[^1]: One.\n[^2]: Deux.\n');
  expect(countReferencesBefore('A.[^1] B.[^2] C.', '1')).toBe(1);
  expect(countReferencesBefore('A.', '1')).toBe(0);
  // the second use of [^1] goes, the source stays
  expect(removeFootnoteReference(md, '1', 1)).toBe('A.[^1] B.[^2] C.\n\n`[^1]` code\n\n[^1]: One.\n[^2]: Two.\n');
  // the only use of [^2] goes with its definition
  expect(removeFootnoteReference(md, '2', 0)).toBe('A.[^1] B. C.[^1]\n\n`[^1]` code\n\n[^1]: One.\n');
  expect(removeFootnoteReference('A.[^1]\n\n[^1]: One.\n', '1', 0)).toBe('A.\n');
  expect(referenceAt('Landed.[^12] Then', 9)).toEqual({label: '12', start: 7, end: 12});
  expect(referenceAt('[^12]: definition', 2)).toBeNull();
  expect(referenceAt('no reference', 3)).toBeNull();
});

test('a footnote continued on indented lines is edited and removed whole (review #6)', () => {
  const md = 'A.[^1] B.[^2]\n\n[^1]: Smith (2001). *Title*.\n    Archived copy at x.\n\n    More notes.\n[^2]: Other.\n';
  expect(footnoteDefinitionText(md, '1')).toBe('Smith (2001). *Title*. Archived copy at x. More notes.');
  expect(footnoteDefinitionText(md, '2')).toBe('Other.');
  // Save: the dialog edited the whole text, so its continuation lines go too
  expect(replaceFootnoteDefinition(md, '1', 'New.')).toBe('A.[^1] B.[^2]\n\n[^1]: New.\n[^2]: Other.\n');
  // Remove: no indented line is left to join [^2] or turn into code
  expect(removeFootnoteReference(md, '1', 0)).toBe('A. B.[^2]\n\n[^2]: Other.\n');
});

test('an escaped "[^n]" is text, "\\\\[^n]" a reference (CI review #3)', () => {
  expect(referenceAt('Literal \\[^1] here', 11)).toBeNull();
  expect(referenceAt('Cited \\\\[^1] here', 10)).toEqual({label: '1', start: 8, end: 12});
  const md = 'A \\[^1] B.[^1]\n\n[^1]: One.\n';
  expect(referencedLabels(md)).toEqual(['1']);
  expect(countReferencesBefore('A \\[^1] B.', '1')).toBe(0);
  // Remove drops the real use, not the literal text
  expect(removeFootnoteReference(md, '1', 0)).toBe('A \\[^1] B.\n');
});

test('a reference followed by ":" in running text is a use; a definition line is not (CI review #17)', () => {
  expect(referenceAt('See[^1]: details.', 5)).toEqual({label: '1', start: 3, end: 7});
  expect(referenceAt('[^1]: definition', 2)).toBeNull();
});

test('Remove keeps a source another footnote cites (review of 2026-12-14, #8)', () => {
  const md = 'A.[^1] B.[^2]\n\n[^1]: One.\n[^2]: See also [^1].\n';
  expect(removeFootnoteReference(md, '1', 0)).toBe('A. B.[^2]\n\n[^1]: One.\n[^2]: See also [^1].\n');
});

test('a definition continued on an unindented line is the whole definition (review of 2026-12-14, #9)', () => {
  const md = 'A.[^1]\n\n[^1]: Smith, John.\n*A Book*. 2001.\n- a list item\n';
  expect(footnoteDefinitionText(md, '1')).toBe('Smith, John. *A Book*. 2001.');
  expect(replaceFootnoteDefinition(md, '1', 'New.')).toBe('A.[^1]\n\n[^1]: New.\n- a list item\n');
});

test('Remove trims the trailing blank lines only when the definition ended the document (review of 2026-12-14, #10)', () => {
  expect(removeFootnoteReference('A.[^1]\n\n[^1]: One.\n\nMore text.\n\n\n', '1', 0)).toBe('A.\n\n\nMore text.\n\n\n');
  expect(removeFootnoteReference('A.[^1]\n\n[^1]: One.\n\n', '1', 0)).toBe('A.\n');
});
