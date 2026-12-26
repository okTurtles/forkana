// The real Toast UI Editor for the *.editor.test.ts files, destroyed at the end of the file. An
// editor left alive keeps its timers (scroll sync, focus): one that fires after the test environment
// is gone throws "document is not defined", and Vitest then fails the run although every test passed.
// Not after each test: the link and cite tools keep the open dialog's editor between tests.

import {afterAll} from 'vitest';
// @ts-expect-error - @toast-ui/editor has type definition issues with package.json exports
import ToastEditor from '@toast-ui/editor';

const editors = new Set<any>();

// any, as Toast UI's own import is
const Editor: any = class extends ToastEditor {
  constructor(options: any) {
    super(options);
    editors.add(this);
  }

  destroy(): void {
    editors.delete(this);
    super.destroy();
  }
};

afterAll(() => {
  for (const editor of editors) editor.destroy();
});

export default Editor;
