// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render } from '@testing-library/react';
import { expect, it, vi } from 'vitest';

const monaco = vi.hoisted(() => ({
  create: vi.fn((host: HTMLElement, { model }: { model: { text: string } }) => {
    host.textContent = model.text;
    return {
      dispose: vi.fn(),
      getModel: () => null,
      onDidChangeModelContent: vi.fn(),
      onKeyDown: vi.fn(),
      updateOptions: vi.fn(),
    };
  }),
}));

vi.mock('monaco-editor', () => ({
  Uri: { parse: String },
  editor: {
    EndOfLineSequence: { LF: 0 },
    defineTheme: vi.fn(),
    setTheme: vi.fn(),
    colorizeModelLine: vi.fn(),
    getModel: () => null,
    createModel: (text: string) => ({
      text,
      dispose: vi.fn(),
      getLineCount: () => 1,
      setEOL: vi.fn(),
    }),
    create: monaco.create,
  },
}));
vi.mock('@monaco-editor/react', () => ({ loader: { config: vi.fn() } }));
vi.mock('@/contexts/UserPreference', () => ({
  useResolvedTheme: () => 'light',
}));

import MarkdownEditor from '../MarkdownEditor';

it('shows the page at once and leaves pasted files to the page', () => {
  const onEditorMount = vi.fn();
  const { container } = render(
    <MarkdownEditor
      value="# Title"
      label="Title"
      onChange={vi.fn()}
      onEditorMount={onEditorMount}
    />
  );

  expect(container).toHaveTextContent('# Title');
  expect(onEditorMount).toHaveBeenCalledTimes(1);
  // Monaco's paste-as would stop the paste before the page's listener.
  expect(monaco.create).toHaveBeenCalledWith(
    expect.anything(),
    expect.objectContaining({ pasteAs: { enabled: false }, wordWrap: 'on' })
  );
});
