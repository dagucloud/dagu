// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { render } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

const monacoMock = vi.hoisted(() => ({
  lastOptions: undefined as Record<string, unknown> | undefined,
}));

vi.mock('monaco-editor', () => ({
  editor: {
    defineTheme: vi.fn(),
    setTheme: vi.fn(),
  },
}));

vi.mock('@monaco-editor/react', () => ({
  default: ({ options }: { options?: Record<string, unknown> }) => {
    monacoMock.lastOptions = options;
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
});
