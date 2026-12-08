import {
  countsLine, newClientToken, partLabel, reasonMessage, repeatNote, reportBody, reportedPart, reportedReasons, validateDraft,
  type ArticlePart, type ReportResponse,
} from './article-report.ts';

const intro: ArticlePart = {id: ':intro', kind: 'intro', title: ''};
const section: ArticlePart = {id: 'user-content-the-director', kind: 'section', title: 'The Director of Deception'};
const whole: ArticlePart = {id: '', kind: 'whole', title: ''};

test('partLabel names the introduction and the whole article, and a section by its heading', () => {
  expect(partLabel(intro)).toBe('Introduction');
  expect(partLabel(whole)).toBe('The whole article');
  expect(partLabel(section)).toBe('The Director of Deception');
});

test('reasonMessage maps a reason key to the form text', () => {
  expect(reasonMessage('no-source', 'caption')).toBe('A factual claim with no source, or with a source nobody can check.');
  expect(reasonMessage('no-source', 'caption_short')).toBe('A claim nobody else could check.');
  expect(reasonMessage('plagiarism-or-copyright', 'placeholder')).toBe('What was copied, and from where?');
  expect(reasonMessage('not-a-reason', 'caption')).toBe('');
});

test('validateDraft reports the missing part and the blank explanations', () => {
  expect(validateDraft({part: null, reasons: []})).toEqual({partMissing: true, explanationMissing: []});
  expect(validateDraft({
    part: section,
    reasons: [{key: 'no-source', explanation: 'no link'}, {key: 'doxxing', explanation: '   '}],
  })).toEqual({partMissing: false, explanationMissing: ['doxxing']});
});

test('reportBody sends a section with its commit, and the whole article without one', () => {
  const reasons = [{key: 'no-source', explanation: '  no link  '}];
  expect(reportBody({part: section, reasons}, 'abc', 'tok')).toEqual({
    client_token: 'tok',
    anchor: 'section',
    section: 'user-content-the-director',
    commit_sha: 'abc',
    reasons: [{reason: 'no-source', explanation: 'no link'}],
  });
  expect(reportBody({part: intro, reasons}, 'abc', 'tok')).toMatchObject({anchor: 'section', section: ':intro'});
  expect(reportBody({part: whole, reasons}, 'abc', 'tok')).toEqual({
    client_token: 'tok',
    anchor: 'whole',
    reasons: [{reason: 'no-source', explanation: 'no link'}],
  });
});

test('newClientToken is a version 4 UUID, with or without randomUUID', () => {
  const uuid = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;
  expect(newClientToken()).toMatch(uuid);
  const randomUUID = crypto.randomUUID;
  try {
    (crypto as any).randomUUID = undefined;
    expect(newClientToken()).toMatch(uuid);
  } finally {
    (crypto as any).randomUUID = randomUUID;
  }
});

test('the confirmation names the part, every reason, and the repeats', () => {
  expect(reportedPart(section)).toBe('“The Director of Deception”');
  expect(reportedPart(whole)).toBe('The whole article');

  const response: ReportResponse = {
    status: 'filed', part: section, filed: ['plagiarism-or-copyright'], repeated: ['no-source', 'doxxing'], opened: [], joined: [],
  };
  expect(reportedReasons(response, ['doxxing', 'no-source', 'plagiarism-or-copyright'])).toEqual(['doxxing', 'no-source', 'plagiarism-or-copyright']);

  const names: Record<string, string> = {'doxxing': 'Doxxing', 'no-source': 'No source'};
  const name = (key: string) => names[key] ?? key;
  expect(repeatNote(response, name)).toBe('You had already reported “No source” and “Doxxing” on this part, and they are still waiting for a decision, so only the other reasons were filed.');
  expect(repeatNote({...response, repeated: ['no-source']}, name)).toBe('You had already reported “No source” on this part, and it is still waiting for a decision, so only the other reasons were filed.');
  expect(repeatNote({...response, status: 'already_reported', filed: [], repeated: ['no-source']}, name)).toBe('You had already reported this on this part, and it is still waiting for a decision, so nothing new was filed.');
  expect(repeatNote({...response, repeated: null}, name)).toBe('');
});

test('the closing line counts the reports of the reader, or is left out without counts', () => {
  expect(countsLine({filed: 0, upheld: 0})).toBe('Your reports: 0 filed · 0 upheld.');
  expect(countsLine({filed: 1, upheld: 1})).toBe('Your reports: 1 filed · 1 upheld.');
  expect(countsLine({filed: 5, upheld: 4})).toBe('Your reports: 5 filed · 4 upheld.');
  expect(countsLine(null)).toBe('');
  expect(countsLine(undefined)).toBe('');
});
