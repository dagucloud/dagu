// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

// Monaco does not run in jsdom. This one shows its text in its container and
// tells its listener of each change, also of one that the page makes.
const fake = vi.hoisted(() => ({
  type: (_text: string): void => undefined,
  models: new Map<string, { eol?: number }>(),
}));

vi.mock('monaco-editor', () => ({
  Uri: { parse: String },
  editor: {
    EndOfLineSequence: { LF: 0, CRLF: 1 },
    defineTheme: vi.fn(),
    setTheme: vi.fn(),
    colorizeModelLine: vi.fn(),
    getModel: () => null,
    createModel: (text: string, _language: undefined, uri: string) => {
      const model = {
        text,
        eol: undefined as number | undefined,
        getLineCount: () => model.text.split('\n').length,
        setEOL: (eol: number) => (model.eol = eol),
        getFullModelRange: () => null,
        dispose: () => fake.models.delete(uri),
      };
      fake.models.set(uri, model);
      return model;
    },
    create: (
      host: HTMLElement,
      { model }: { model: { text: string; getLineCount: () => number } }
    ) => {
      let changed = () => {};
      const set = (text: string) => {
        model.text = text;
        host.textContent = text;
        changed();
      };
      fake.type = set;
      host.textContent = model.text;
      return {
        getModel: () => model,
        getValue: () => model.text,
        setValue: set,
        executeEdits: (_: string, [edit]: { text: string }[]) =>
          set(edit!.text),
        pushUndoStop: vi.fn(),
        updateOptions: vi.fn(),
        onDidChangeModelContent: (listener: () => void) => (changed = listener),
        dispose: () => (host.textContent = ''),
      };
    },
  },
}));

vi.mock('@/contexts/UserPreference', () => ({
  useResolvedTheme: () => 'light',
}));

import FileTextEditor from '../FileTextEditor';

const onChange = vi.fn();

function editor(path: string, value: string, readOnly = false) {
  return (
    <FileTextEditor
      modelPath={path}
      value={value}
      readOnly={readOnly}
      label={path}
      onChange={onChange}
    />
  );
}

describe('FileTextEditor', () => {
  beforeEach(() => onChange.mockReset());

  // A wait for the editor would show as a flicker.
  it('shows the text of a file in the commit that opens the file', () => {
    const { container, rerender, unmount } = render(editor('a.sh', 'echo a'));
    expect(container).toHaveTextContent('echo a');

    rerender(editor('b.sh', 'echo b'));
    expect(container).toHaveTextContent('echo b');
    expect([...fake.models.keys()]).toEqual(['b.sh']);

    unmount();
    expect(fake.models.size).toBe(0);
    expect(onChange).not.toHaveBeenCalled();
  });

  it.each([false, true])(
    'reports what the reader types, not a newer text that it takes (read-only: %s)',
    (readOnly) => {
      const { container, rerender } = render(editor('a.sh', 'one', readOnly));
      rerender(editor('a.sh', 'two', readOnly));
      expect(container).toHaveTextContent('two');
      expect(onChange).not.toHaveBeenCalled();

      fake.type('three');
      expect(onChange.mock.calls).toEqual([['three']]);
    }
  );

  it('ends the lines of a text without a line break with LF', () => {
    render(editor('a.sh', 'one'));
    expect(fake.models.get('a.sh')?.eol).toBe(0);
  });

  it('keeps the line ending of a text that has one', () => {
    render(editor('a.sh', 'one\r\ntwo'));
    expect(fake.models.get('a.sh')?.eol).toBeUndefined();
  });
});
