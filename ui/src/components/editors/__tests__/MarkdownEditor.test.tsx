// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

const monacoMock = vi.hoisted(() => ({
  lastOptions: undefined as Record<string, unknown> | undefined,
  onMount: undefined as ((editor: unknown) => void) | undefined,
}));

vi.mock('monaco-editor', () => ({
  editor: {
    defineTheme: vi.fn(),
    setTheme: vi.fn(),
    EndOfLineSequence: { LF: 0, CRLF: 1 },
  },
}));

vi.mock('@monaco-editor/react', () => ({
  default: ({
    options,
    onMount,
  }: {
    options?: Record<string, unknown>;
    onMount?: (editor: unknown) => void;
  }) => {
    monacoMock.lastOptions = options;
    monacoMock.onMount = onMount;
    return <div data-testid="monaco-editor" />;
  },
  loader: {
    config: vi.fn(),
  },
}));

import MarkdownEditor from '../MarkdownEditor';

describe('MarkdownEditor', () => {
  beforeEach(() => {
    monacoMock.lastOptions = undefined;
  });

  it('disables Monaco pasteAs so pasted files reach the container paste listener', () => {
    render(<MarkdownEditor value="# Title" />);

    expect(monacoMock.lastOptions?.pasteAs).toEqual({ enabled: false });
  });

  it.each([
    ['ends the lines of a new text with LF', 1, [[0]]],
    ['keeps the line ending of a text that has one', 2, []],
  ])('%s', (_name, lines, calls) => {
    const setEOL = vi.fn();
    render(<MarkdownEditor value="" />);

    monacoMock.onMount?.({
      dispose: vi.fn(),
      onKeyDown: vi.fn(),
      getModel: () => ({ getLineCount: () => lines, setEOL }),
    });

    expect(setEOL.mock.calls).toEqual(calls);
  });
});
