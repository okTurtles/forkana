import {compareSummary, dateAfter, decisionFields, decisionPayload, markCasePart, markHighlights, parseHunks, validateDecision} from './moderation-case.ts';
import type {DecisionValues} from './moderation-case.ts';
import type {DiffHunk} from './moderation-diff.ts';

const values = (v: Partial<DecisionValues>): DecisionValues => ({
  decision: '', deadline: '', scope: '', action: '', note_owner: '', note_admin: '', note_reporters: '', hasOwner: true, ...v,
});
const today = '2026-12-18';

test('dateAfter counts local days', () => {
  expect(dateAfter(new Date(2026, 11, 18, 23, 30), 14)).toBe('2027-01-01');
  expect(dateAfter(new Date(2026, 1, 28), 1)).toBe('2026-03-01');
});

test('decisionFields: which notes each decision asks for', () => {
  expect(decisionFields('dismiss')).toEqual({owner: false, admin: false, reporters: 'required'});
  expect(decisionFields('resolved')).toEqual({owner: false, admin: false, reporters: 'optional'});
  expect(decisionFields('sources')).toEqual({owner: true, admin: false, reporters: 'optional'});
  expect(decisionFields('remove')).toEqual({owner: true, admin: false, reporters: 'optional'});
  expect(decisionFields('escalate')).toEqual({owner: false, admin: true, reporters: 'none'});
  expect(decisionFields('')).toEqual({owner: false, admin: false, reporters: 'none'});
});

test('validateDecision: the first missing field', () => {
  expect(validateDecision(values({}), today, 'JaneZ')?.field).toBe('decision');
  // a dismissal needs an explanation for the reporters
  expect(validateDecision(values({decision: 'dismiss'}), today, 'JaneZ')).toEqual({field: 'note_reporters', message: 'Explain the decision to the reporters.'});
  expect(validateDecision(values({decision: 'dismiss', note_reporters: 'Sourced.'}), today, 'JaneZ')).toBeNull();
  // an upheld verdict doesn't
  expect(validateDecision(values({decision: 'resolved'}), today, 'JaneZ')).toBeNull();
  // Request sources: a date after today, and a note to the owner
  expect(validateDecision(values({decision: 'sources', deadline: today, note_owner: 'x'}), today, 'JaneZ')?.field).toBe('deadline');
  expect(validateDecision(values({decision: 'sources', deadline: '2027-01-01'}), today, 'JaneZ')).toEqual({field: 'note_owner', message: 'Write a note to JaneZ.'});
  expect(validateDecision(values({decision: 'sources', deadline: '2027-01-01', note_owner: 'x'}), today, 'JaneZ')).toBeNull();
  // Remove: what, the action on the owner (nothing chosen for the moderator), and the note
  expect(validateDecision(values({decision: 'remove'}), today, 'JaneZ')?.field).toBe('scope');
  expect(validateDecision(values({decision: 'remove', scope: 'section'}), today, 'JaneZ')).toEqual({field: 'action', message: 'Choose the action on JaneZ.'});
  expect(validateDecision(values({decision: 'remove', scope: 'section', action: 'suspend', note_owner: 'x'}), today, 'JaneZ')?.field).toBe('action');
  expect(validateDecision(values({decision: 'remove', scope: 'article', action: 'warn', note_owner: '  '}), today, 'JaneZ')?.field).toBe('note_owner');
  expect(validateDecision(values({decision: 'remove', scope: 'article', action: 'none', note_owner: 'x'}), today, 'JaneZ')).toBeNull();
  expect(validateDecision(values({decision: 'remove', scope: 'article', hasOwner: false, note_owner: 'x'}), today, 'JaneZ')).toBeNull();
  // Escalate: a note to the site admin
  expect(validateDecision(values({decision: 'escalate'}), today, 'JaneZ')?.field).toBe('note_admin');
});

test('decisionPayload sends only the chosen decision’s fields', () => {
  const v = values({decision: 'remove', scope: 'section', action: 'warn', note_owner: ' Fix it ', note_reporters: '', deadline: '2027-01-01', note_admin: 'no'});
  expect(Object.fromEntries(decisionPayload(v))).toEqual({decision: 'remove', scope: 'section', action: 'warn', note_owner: 'Fix it'});
  expect(Object.fromEntries(decisionPayload(values({decision: 'dismiss', note_reporters: 'ok', note_owner: 'x'})))).toEqual({decision: 'dismiss', note_reporters: 'ok'});
  expect(Object.fromEntries(decisionPayload(values({decision: 'sources', deadline: '2027-01-01', note_owner: 'x'})))).toEqual({decision: 'sources', deadline: '2027-01-01', note_owner: 'x'});
});

test('parseHunks', () => {
  expect(parseHunks('[{"old_start":1,"lines":[]}]')).toHaveLength(1);
  expect(parseHunks('null')).toEqual([]);
  expect(parseHunks('{')).toEqual([]);
  expect(parseHunks(null)).toEqual([]);
});

test('compareSummary: in the reported part, elsewhere, and where the band goes', () => {
  const hunk = (old: number): DiffHunk => ({old_start: old, old_lines: 1, new_start: old, new_lines: 1, lines: [{op: '-', old, new: 0, text: 'a'}, {op: '+', old: 0, new: old, text: 'b'}]});
  expect(compareSummary([hunk(2), hunk(9), hunk(30)], 7, 11, false)).toEqual({total: 3, inPart: 1, elsewhere: 2, bandBefore: 1});
  expect(compareSummary([hunk(2)], 7, 11, true)).toEqual({total: 1, inPart: 1, elsewhere: 0, bandBefore: -1});
});

test('markCasePart boxes a section up to the next heading of its level', () => {
  document.body.innerHTML = `<div id="a"><p>intro</p><h2 id="user-content-career">Career</h2><p>one</p><h3 id="sub">Sub</h3><p>two</p><h2 id="next">Next</h2><p>three</p></div>`;
  const root = document.querySelector('#a');
  const box = markCasePart(root, 'user-content-career', 'This case · No source');
  expect(box.querySelector('.moderation-article-case-label').textContent).toBe('This case · No source');
  expect(Array.from(box.children).slice(1).map((e) => e.textContent)).toEqual(['Career', 'one', 'Sub', 'two']);
  expect(root.lastElementChild.textContent).toBe('three');
  expect(markCasePart(root, 'gone', 'x')).toBeNull();

  document.body.innerHTML = `<div id="b"><p>intro</p><p>more</p><h2 id="x">X</h2></div>`;
  const intro = markCasePart(document.querySelector('#b'), ':intro', 'This case');
  expect(Array.from(intro.children).slice(1).map((e) => e.textContent)).toEqual(['intro', 'more']);
});

test('markHighlights marks every block of a valid range only', () => {
  document.body.innerHTML = `<div id="c"><p data-source-range="1-5">a</p><p data-source-range="6-9">b</p></div>`;
  const root = document.querySelector('#c');
  markHighlights(root, [{range: '1-5'}, {range: 'bad"]'}]);
  expect(root.querySelectorAll('.moderation-passage-highlight')).toHaveLength(1);
  expect(root.querySelector('.moderation-passage-highlight').textContent).toBe('a');
});
