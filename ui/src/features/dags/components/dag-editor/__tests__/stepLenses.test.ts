// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it, vi } from 'vitest';
import type { languages } from 'monaco-editor';
import type { ApiDAGDetails } from '@/features/visual-editor/contracts';
import {
  parseDagDocLenient,
  resolveStepNames,
} from '@/features/visual-editor/doc/parse';
import {
  registerStepLenses,
  stepLensReader,
  type StepLensSource,
} from '../stepLenses';

// A stand-in for the parts of Monaco that the lenses use.
function fakeMonaco() {
  let provider: languages.CodeLensProvider | null = null;
  const fire = vi.fn();
  // Monaco keeps the commands for the life of the page.
  const commands = new Map<string, (...args: unknown[]) => void>();
  const monaco = {
    editor: {
      registerCommand: (id: string, run: (...args: unknown[]) => void) => {
        commands.set(id, run);
        return { dispose: () => commands.delete(id) };
      },
    },
    Emitter: class {
      event = vi.fn();
      fire = fire;
      dispose = vi.fn();
    },
    languages: {
      registerCodeLensProvider: (
        _id: string,
        next: languages.CodeLensProvider
      ) => {
        provider = next;
        return { dispose: vi.fn() };
      },
    },
  };
  return { monaco, fire, commands, provider: () => provider! };
}

function fakeEditor(model: object, lines = 20) {
  const editor = { getModel: () => model };
  const modelWithLines = Object.assign(model, {
    getLineCount: () => lines,
    getValue: () => '',
  });
  return { editor, model: modelWithLines };
}

const source = (open = vi.fn()): StepLensSource => ({
  label: 'Open step',
  open,
  steps: () => [
    { line: 3, name: 'first' },
    { line: 9, name: 'second' },
    { line: 99, name: 'beyond' },
  ],
});

describe('registerStepLenses', () => {
  it('puts one lens above the first row of each step of the model', () => {
    const { monaco, commands, provider } = fakeMonaco();
    const { editor, model } = fakeEditor({});
    registerStepLenses(monaco as never, editor as never, () => source());
    const result = provider().provideCodeLenses(
      model as never,
      {} as never
    ) as {
      lenses: languages.CodeLens[];
    };
    expect(result.lenses.map((l) => l.range.startLineNumber)).toEqual([3, 9]);
    expect(result.lenses[0]?.command).toMatchObject({
      id: [...commands.keys()][0],
      title: 'Open step',
      arguments: ['first'],
    });
  });

  it('gives no lens to another model, or without a source', () => {
    const { monaco, provider } = fakeMonaco();
    const { editor } = fakeEditor({});
    registerStepLenses(monaco as never, editor as never, () => source());
    const other = { getLineCount: () => 20, getValue: () => '' };
    expect(
      (
        provider().provideCodeLenses(other as never, {} as never) as {
          lenses: unknown[];
        }
      ).lenses
    ).toEqual([]);
    const { monaco: m2, provider: p2 } = fakeMonaco();
    const own = fakeEditor({});
    registerStepLenses(m2 as never, own.editor as never, () => null);
    expect(
      (
        p2().provideCodeLenses(own.model as never, {} as never) as {
          lenses: unknown[];
        }
      ).lenses
    ).toEqual([]);
  });

  // A query can come before the host has read an edit, and Monaco drops the
  // query that would follow when the editor loses the focus. The lines must
  // come from the text of the model at the time of the query.
  it('reads the steps from the text of the model at each query', () => {
    const { monaco, provider } = fakeMonaco();
    const { editor, model } = fakeEditor({});
    let text = 'steps:\n  - id: a';
    Object.assign(model, { getValue: () => text });
    const stepsOf = (t: string) =>
      t
        .split('\n')
        .flatMap((row, i) =>
          row.startsWith('  - id: ')
            ? [{ line: i + 1, name: row.slice(8) }]
            : []
        );
    registerStepLenses(monaco as never, editor as never, () => ({
      label: 'Open step',
      open: vi.fn(),
      steps: stepsOf,
    }));
    const rows = () =>
      (
        provider().provideCodeLenses(model as never, {} as never) as {
          lenses: languages.CodeLens[];
        }
      ).lenses.map((l) => l.range.startLineNumber);
    expect(rows()).toEqual([2]);
    // A line is added above the step: no refresh happens, the lens moves.
    text = 'steps:\n  # note\n  - id: a';
    expect(rows()).toEqual([3]);
  });

  it('opens the step that the lens names', () => {
    const { monaco, commands } = fakeMonaco();
    const open = vi.fn();
    const { editor } = fakeEditor({});
    registerStepLenses(monaco as never, editor as never, () => source(open));
    [...commands.values()][0]!(null, 'second');
    expect(open).toHaveBeenCalledWith('second');
  });

  // A command that stays keeps the page of its editor in memory.
  it('removes its command with the editor, and only its own', () => {
    const { monaco, commands } = fakeMonaco();
    const register = () =>
      registerStepLenses(
        monaco as never,
        fakeEditor({}).editor as never,
        () => source()
      );
    const first = register();
    register();
    expect(commands.size).toBe(2);
    first.dispose();
    expect(commands.size).toBe(1);
  });

  it('draws the lenses again on refresh', () => {
    const { monaco, fire } = fakeMonaco();
    const { editor } = fakeEditor({});
    const registration = registerStepLenses(
      monaco as never,
      editor as never,
      () => source()
    );
    registration.refresh();
    expect(fire).toHaveBeenCalledTimes(1);
  });
});

describe('stepLensReader', () => {
  // The host checks the text some time after an edit, and Monaco can ask in
  // between: a newer text gets its own lines, and the names of the server.
  it('reads the steps of a text newer than the checked one', () => {
    const details: ApiDAGDetails = {
      name: 'd',
      steps: [
        { name: 'first', id: 'a' },
        { name: 'second', id: 'b' },
      ],
    };
    const checked = parseDagDocLenient('steps:\n  - id: a\n  - id: b\n');
    const read = stepLensReader(
      checked,
      resolveStepNames(checked, details),
      details
    );
    expect(read(checked.text)).toEqual([
      { line: 2, name: 'first' },
      { line: 3, name: 'second' },
    ]);
    expect(read('steps:\n  # note\n  - id: a\n  - id: b\n')).toEqual([
      { line: 3, name: 'first' },
      { line: 4, name: 'second' },
    ]);
  });
});
