// Toast UI bundles an outdated DOMPurify. patches/@toast-ui__editor@*.patch makes it use the
// dompurify package: if an upgrade drops the patch, neither the editor nor Dependabot would tell.

import {readFileSync} from 'node:fs';

test('Toast UI sanitizes with the dompurify package, not its bundled copy', () => {
  const source = readFileSync('node_modules/@toast-ui/editor/dist/esm/index.js', 'utf8');
  const importName = /^import (\w+) from 'dompurify';$/m.exec(source)?.[1];
  expect(importName).toBeTruthy();
  // The sanitizer instance is made from that import
  expect(/^var purify = (\w+)\(/m.exec(source)?.[1]).toBe(importName);
});
