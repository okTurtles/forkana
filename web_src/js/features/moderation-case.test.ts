import {compareSummary, decisionFields, decisionPayload, markCasePart, markHighlights, markSourcedPayload, parseHunks, reasonError, sourcesRefusal, validateDecision} from './moderation-case.ts';
import type {DecisionValues} from './moderation-case.ts';
import type {DiffHunk} from './moderation-diff.ts';

const values = (v: Partial<DecisionValues>): DecisionValues => ({
  decision: '', deadline: '', deadlineIncomplete: false, remove_scope: '', owner_action: '', owner_note: '', admin_note: '', reporter_note: '',
  passages: [], hasPassages: false, hasAction: true, ...v,
});
const today = '2026-12-18';
// the server's MinDeadline and MaxDeadline: tomorrow and today + 90 days
const first = '2026-12-19';
const latest = '2027-03-18';
const check = (v: Partial<DecisionValues>) => validateDecision(values(v), {first, latest, maxDays: 90}, 'JaneZ');

test('decisionFields: which notes each decision takes (the #522 contract)', () => {
  expect(decisionFields('dismissed')).toEqual({owner: true, admin: false, reporters: 'required'});
  expect(decisionFields('resolved')).toEqual({owner: true, admin: false, reporters: 'optional'});
  expect(decisionFields('sources-requested')).toEqual({owner: true, admin: false, reporters: 'optional'});
  expect(decisionFields('removed')).toEqual({owner: true, admin: false, reporters: 'optional'});
  expect(decisionFields('escalated')).toEqual({owner: false, admin: true, reporters: 'none'});
  expect(decisionFields('')).toEqual({owner: false, admin: false, reporters: 'none'});
});

test('validateDecision: the first missing field, by the server’s rules', () => {
  expect(check({})?.field).toBe('decision');
  // every decision but Escalate needs the owner note; a dismissal also the reporters'
  expect(check({decision: 'dismissed'})).toEqual({field: 'owner_note', message: 'Write a note to JaneZ.'});
  expect(check({decision: 'dismissed', owner_note: 'Fine.'})).toEqual({field: 'reporter_note', message: 'Explain the decision to the reporters.'});
  expect(check({decision: 'dismissed', owner_note: 'Fine.', reporter_note: 'Sourced.'})).toBeNull();
  expect(check({decision: 'resolved', owner_note: 'Thanks.'})).toBeNull();
  // Escalate: nothing required, the admin note is optional
  expect(check({decision: 'escalated'})).toBeNull();
  // Request sources: a passage when there are some; a deadline after today, within 90 days
  expect(check({decision: 'sources-requested', hasPassages: true, owner_note: 'x'})?.field).toBe('passages');
  expect(check({decision: 'sources-requested', hasPassages: true, passages: ['12'], owner_note: 'x'})).toBeNull();
  expect(check({decision: 'sources-requested', deadline: today, owner_note: 'x'})).toEqual({field: 'deadline', message: 'Choose a deadline after today and at most 90 days away.'});
  expect(check({decision: 'sources-requested', deadline: '2027-03-19', owner_note: 'x'})?.field).toBe('deadline');
  expect(check({decision: 'sources-requested', deadline: first, owner_note: 'x'})).toBeNull();
  expect(check({decision: 'sources-requested', deadline: latest, owner_note: 'x'})).toBeNull();
  expect(check({decision: 'sources-requested', owner_note: 'x'})).toBeNull(); // empty: the default
  // a half-typed date reads as empty, but isn't the default
  expect(check({decision: 'sources-requested', deadlineIncomplete: true, owner_note: 'x'})?.field).toBe('deadline');
  expect(check({decision: 'dismissed', deadlineIncomplete: true, owner_note: 'x', reporter_note: 'y'})).toBeNull();
  // Remove: the scope, the action (when asked), the note
  expect(check({decision: 'removed', owner_note: 'x'})?.field).toBe('remove_scope');
  expect(check({decision: 'removed', remove_scope: 'section', owner_note: 'x'})).toEqual({field: 'owner_action', message: 'Choose the action on JaneZ.'});
  expect(check({decision: 'removed', remove_scope: 'section', owner_action: 'suspend', owner_note: 'x'})?.field).toBe('owner_action');
  expect(check({decision: 'removed', remove_scope: 'article', owner_action: 'warn', owner_note: '  '})?.field).toBe('owner_note');
  expect(check({decision: 'removed', remove_scope: 'article', owner_action: 'none', owner_note: 'x'})).toBeNull();
  expect(check({decision: 'removed', remove_scope: 'article', hasAction: false, owner_note: 'x'})).toBeNull();
  // 2,000 characters at most, counted as characters
  expect(check({decision: 'resolved', owner_note: '€'.repeat(2000)})).toBeNull();
  expect(check({decision: 'resolved', owner_note: 'a'.repeat(2001)})).toEqual({field: 'owner_note', message: 'A note can be at most 2000 characters.'});
  expect(check({decision: 'escalated', admin_note: 'a'.repeat(2001)})?.field).toBe('admin_note');
});

test('decisionPayload sends only the chosen decision’s fields, by the contract’s names', () => {
  const remove = values({decision: 'removed', remove_scope: 'section', owner_action: 'warn', owner_note: ' Fix it ', deadline: '2027-01-01', admin_note: 'no', passages: ['3']});
  expect(Array.from(decisionPayload(remove))).toEqual([['decision', 'removed'], ['owner_note', 'Fix it'], ['remove_scope', 'section'], ['owner_action', 'warn']]);
  expect(Array.from(decisionPayload(values({decision: 'dismissed', reporter_note: 'ok', owner_note: 'x', owner_action: 'none'})))).toEqual([['decision', 'dismissed'], ['owner_note', 'x'], ['reporter_note', 'ok']]);
  // passages repeated; the deadline when one is set
  expect(Array.from(decisionPayload(values({decision: 'sources-requested', deadline: '2027-01-01', owner_note: 'x', passages: ['12', '15']})))).toEqual([['decision', 'sources-requested'], ['owner_note', 'x'], ['passages', '12'], ['passages', '15'], ['deadline', '2027-01-01']]);
  // Escalate: no owner note, no reporter note, no owner action
  expect(Array.from(decisionPayload(values({decision: 'escalated', owner_note: 'x', reporter_note: 'y', admin_note: ' Legal ', owner_action: 'none'})))).toEqual([['decision', 'escalated'], ['admin_note', 'Legal']]);
  // Remove without an owner (no action asked): no owner_action
  expect(decisionPayload(values({decision: 'removed', remove_scope: 'article', owner_note: 'x', hasAction: false})).has('owner_action')).toBe(false);
});

test('reasonError: 1 to 255 characters, trimmed', () => {
  expect(reasonError('   ')).toBe('Write why the case is reopened.');
  expect(reasonError(` ${'a'.repeat(255)} `)).toBeNull();
  expect(reasonError('a'.repeat(256))).toBe('The reason can be at most 255 characters.');
});

test('parseHunks', () => {
  expect(parseHunks('[{"old_start":1,"lines":[{"op":"+","old":0,"new":1,"text":"a"}]}]')).toHaveLength(1);
  // a hunk of blank lines only isn't a change the page can show
  expect(parseHunks('[{"old_start":1,"lines":[{"op":"+","old":0,"new":1,"text":""}]}]')).toHaveLength(0);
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
  // an anchor inside a block that isn't a heading: no box, rather than one to the end
  document.body.innerHTML = `<div id="n"><p>a <span id="inner">b</span></p><h2 id="h">H</h2></div>`;
  expect(markCasePart(document.querySelector('#n'), 'inner', 'x')).toBeNull();

  document.body.innerHTML = `<div id="b"><p>intro</p><p>more</p><h2 id="x">X</h2></div>`;
  const intro = markCasePart(document.querySelector('#b'), ':intro', 'This case');
  expect(Array.from(intro.children).slice(1).map((e) => e.textContent)).toEqual(['intro', 'more']);
  document.body.innerHTML = `<div id="d"><h2 id="x">X</h2><p>after</p></div>`;
  expect(markCasePart(document.querySelector('#d'), ':intro', 'x')).toBeNull();
});

test('markHighlights marks every block of a valid range only', () => {
  document.body.innerHTML = `<div id="c"><p data-source-range="1-5">a</p><p data-source-range="6-9">b</p></div>`;
  const root = document.querySelector('#c');
  markHighlights(root, [{range: '1-5'}, {range: 'bad"]'}]);
  expect(root.querySelectorAll('.moderation-passage-highlight')).toHaveLength(1);
  expect(root.querySelector('.moderation-passage-highlight').textContent).toBe('a');
});

test('sourcesRefusal: each refusal code of Mark sourced and Keep waiting reloads with its message (#545)', () => {
  expect(sourcesRefusal({code: 'closed', errorMessage: 'x'})).toEqual({message: 'This case was closed in the meantime.', reload: true});
  expect(sourcesRefusal({code: 'not_yours'})).toEqual({message: 'This case isn’t assigned to you anymore.', reload: true});
  expect(sourcesRefusal({code: 'cannot_act'})).toEqual({message: 'You can’t act on this case anymore.', reload: true});
  expect(sourcesRefusal({code: 'not_requested'}).message).toMatch(/^Sources aren’t requested/);
  expect(sourcesRefusal({code: 'deadline_passed'}).message).toMatch(/^The deadline for the sources has passed/);
  expect(sourcesRefusal({code: 'bad_passages', errorMessage: 'Choose the reported passages that need a source.'})).toEqual({message: 'That claim isn’t one of the flagged claims anymore.', reload: true});
  // a malformed field (a 400 without a code), a 404: the server's message, on the page as it is
  expect(sourcesRefusal({errorMessage: 'passage must be a submission id, or 0'})).toEqual({message: 'passage must be a submission id, or 0', reload: false});
  // no answer, or one without a message: try again
  expect(sourcesRefusal(null)).toEqual({message: 'Something went wrong. Try again.', reload: false});
  expect(sourcesRefusal({code: 'something_new'})).toEqual({message: 'Something went wrong. Try again.', reload: false});
});

test('markSourcedPayload sends the passage and the mark, by the contract’s names', () => {
  expect(Array.from(markSourcedPayload('12', true))).toEqual([['passage', '12'], ['sourced', 'true']]);
  expect(Array.from(markSourcedPayload('0', false))).toEqual([['passage', '0'], ['sourced', 'false']]);
});
