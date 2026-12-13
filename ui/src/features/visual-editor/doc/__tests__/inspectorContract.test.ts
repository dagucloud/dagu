// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

// The step inspector relies on these behaviors of applyEdit.

import { describe, expect, it } from 'vitest';
import type { DagEditOp, EditResult } from '../../contracts';
import { diffFormData, toFieldOps } from '../../inspector/formDiff';
import { envOps } from '../../inspector/sections/flow/envForm';
import { yamlRouter } from '../../testing/fixtures';
import { applyEdit, parseDagDoc } from '../index';
import { applyTextEdits } from '../patch';

/** Checks that the edits of a successful result give its text, and returns the text. */
function textOf(input: string, result: EditResult): string {
  if (!result.ok) throw new Error(`${result.code}: ${result.message}`);
  expect(applyTextEdits(input, result.edits)).toBe(result.text);
  return result.text;
}

/** Applies the op, checks that the edits give the text, and returns the text. */
function run(input: string, op: DagEditOp): string {
  return textOf(input, applyEdit(input, op));
}

/** Applies the ops one by one, as the edit session does: a noop keeps the text. */
function runAll(input: string, ops: DagEditOp[]): string {
  return ops.reduce((text, op) => {
    const result = applyEdit(text, op);
    return !result.ok && result.code === 'noop' ? text : textOf(text, result);
  }, input);
}

describe('replaceStepYaml with dedented text', () => {
  // The text sits at column 0; the op moves it to the column of the entry.
  it('re-indents a step that is not the first', () => {
    const input = `name: t
steps:
  - name: a
    run: echo a
  # About b.
  - name: b
    run: echo old

  - name: c
    run: echo c
`;
    const out = run(input, {
      kind: 'replaceStepYaml',
      step: 'steps[1]',
      yaml: 'name: b\nrun: echo hi\n',
    });
    expect(out).toBe(
      input.replace('    run: echo old\n', '    run: echo hi\n')
    );
    const model = parseDagDoc(out);
    expect(model.ok).toBe(true);
    expect(model.steps.map((s) => s.explicitName)).toEqual(['a', 'b', 'c']);
    expect(model.steps[1]?.value).toEqual({ name: 'b', run: 'echo hi' });
  });

  it('re-indents a nested map and a block scalar', () => {
    const input = `name: t
steps:
  - name: a
    run: echo a
  - name: b
    run: echo old
  - name: c
    run: echo c
`;
    const out = run(input, {
      kind: 'replaceStepYaml',
      step: 'steps[1]',
      yaml: 'name: b\nwith:\n  url: http://x\n  method: GET\nrun: |\n  line one\n  line two\n',
    });
    expect(out).toBe(`name: t
steps:
  - name: a
    run: echo a
  - name: b
    with:
      url: http://x
      method: GET
    run: |
      line one
      line two
  - name: c
    run: echo c
`);
    const model = parseDagDoc(out);
    expect(model.ok).toBe(true);
    expect(model.steps.map((s) => s.explicitName)).toEqual(['a', 'b', 'c']);
    expect(model.steps[1]?.value).toEqual({
      name: 'b',
      with: { url: 'http://x', method: 'GET' },
      run: 'line one\nline two\n',
    });
  });
});

describe('setRouteTargets with no target', () => {
  it('removes the pattern and keeps the rest', () => {
    const out = run(yamlRouter, {
      kind: 'setRouteTargets',
      step: 'steps[0]',
      pattern: 're:^5\\d\\d$',
      targets: [],
    });
    expect(out).toBe(
      yamlRouter.replace('        "re:^5\\\\d\\\\d$": [server_error]\n', '')
    );
    expect(out).toContain('"re:.*": [other]');
    expect(out).toContain('  # Fallback branch.\n');
  });
});

describe('setStepField with a list index and no value', () => {
  const remove = (input: string, step: string, path: (string | number)[]) =>
    run(input, { kind: 'setStepField', step, path, value: undefined });

  it('removes an item of a block depends list', () => {
    const input = `steps:
  - name: a
    run: x
  - name: b
    run: y
  # Join.
  - name: c
    depends:
      - a
      - b
    run: z
`;
    expect(remove(input, 'steps[2]', ['depends', 1])).toBe(
      input.replace('      - b\n', '')
    );
  });

  it('removes an item of a flow depends list', () => {
    const input = `steps:
  - name: a
    run: x
  - name: b
    run: y
  - name: c
    depends: [a, b]   # both
    run: z
`;
    const out = remove(input, 'steps[2]', ['depends', 1]);
    expect(out).toBe(input.replace('[a, b]', '[a]'));
    expect(parseDagDoc(out).steps[2]?.depends).toEqual(['a']);
  });

  it('removes an item of an env list', () => {
    const input = `steps:
  - name: a
    env:
      - A=1
      - B=2
    run: x
  - name: b
    run: y
`;
    expect(remove(input, 'steps[0]', ['env', 0])).toBe(
      input.replace('      - A=1\n', '')
    );
  });
});

describe('setStepField that empties a map', () => {
  const remove = (input: string, path: (string | number)[]) =>
    run(input, {
      kind: 'setStepField',
      step: 'steps[0]',
      path,
      value: undefined,
    });
  const withOf = (text: string) => parseDagDoc(text).steps[0]?.value.with;

  // The parameters form writes a reorder as one edit per changed leaf.
  const prev = { items: [{ a: 1 }, { b: 2 }, { c: 3 }] };
  const next = { items: [{ b: 2 }, { a: 1 }, { c: 3 }] };
  const reorder = (input: string) =>
    runAll(input, toFieldOps('steps[0]', diffFormData(prev, next, ['with'])));

  it('keeps the items of a list that the form reorders', () => {
    const input = `steps:
  - name: a
    with:
      items:
        - a: 1
        - b: 2
        - c: 3
`;
    const out = reorder(input);
    expect(withOf(out)).toEqual(next);
    expect(out).toBe(
      input.replace('- a: 1\n        - b: 2', '- b: 2\n        - a: 1')
    );
  });

  it.each([
    [
      'a flow list',
      '      items: [{a: 1}, {b: 2}, {c: 3}]\n',
      '      items: [{b: 2}, {a: 1}, {c: 3}]\n',
    ],
    [
      'a block list of flow maps',
      '      items:\n        - {a: 1}\n        - {b: 2}\n        - {c: 3}\n',
      '      items:\n        - {b: 2}\n        - {a: 1}\n        - {c: 3}\n',
    ],
  ])('keeps the flow style of the items of %s', (_, items, expected) => {
    const head = 'steps:\n  - name: a\n    with:\n';
    expect(reorder(head + items)).toBe(head + expected);
  });

  it('keeps the style and the comment of an empty map that takes a key', () => {
    const input = 'steps:\n  - name: a\n    with: {} # note\n    run: x\n';
    const out = run(input, {
      kind: 'setStepField',
      step: 'steps[0]',
      path: ['with', 'url'],
      value: 'http://x',
    });
    expect(out).toBe(input.replace('{} # note', '{url: http://x} # note'));
  });

  it('keeps a list item that loses its last key', () => {
    const input = `steps:
  - name: a
    with:
      items:
        - a: 1
        - b: 2
`;
    const out = remove(input, ['with', 'items', 0, 'a']);
    expect(withOf(out)).toEqual({ items: [{}, { b: 2 }] });
    expect(out).toBe(input.replace('- a: 1', '- {}'));
  });

  it('keeps a list item of a nested list', () => {
    const input = `steps:
  - name: a
    with:
      groups:
        - rows:
            - a: 1
            - b: 2
        - meta:
            x: 1
`;
    const out = remove(input, ['with', 'groups', 0, 'rows', 0, 'a']);
    expect(withOf(out)).toEqual({
      groups: [{ rows: [{}, { b: 2 }] }, { meta: { x: 1 } }],
    });
    // The empty map goes; the list item that held it stays.
    expect(withOf(remove(out, ['with', 'groups', 1, 'meta', 'x']))).toEqual({
      groups: [{ rows: [{}, { b: 2 }] }, {}],
    });
  });

  // An empty map outside a list says nothing that its absence does not.
  it('removes the maps that the removal leaves empty outside a list', () => {
    const input = `steps:
  - name: a
    run: x
    with:
      headers:
        X: "1"
`;
    expect(remove(input, ['with', 'headers', 'X'])).toBe(
      'steps:\n  - name: a\n    run: x\n'
    );
  });
});

describe('form edits that replace the keys of a map', () => {
  const stepOf = (text: string) => parseDagDoc(text).steps[0]!;
  const diff = (prev: unknown, next: unknown) =>
    toFieldOps('steps[0]', diffFormData(prev, next, ['with']));
  const env = (text: string, next: Record<string, string>) =>
    envOps('steps[0]', stepOf(text).value.env, next);

  it('keeps the place and the comment of a map whose keys all change', () => {
    const input = `steps:
  - name: a
    action: http.request
    with:
      # auth
      headers:
        X-Old: "1" # legacy
      url: http://x
`;
    const out = runAll(
      input,
      diff(
        { headers: { 'X-Old': '1' }, url: 'http://x' },
        { headers: { 'X-New': '1' }, url: 'http://x' }
      )
    );
    expect(out).toBe(
      input.replace('        X-Old: "1" # legacy\n', '        X-New: "1"\n')
    );
  });

  it('keeps the place and the comment of a one-key with', () => {
    const input = `steps:
  - name: a
    action: http.request
    # request
    with:
      headers:
        X-Old: "1"
    timeout_sec: 5
`;
    const out = runAll(
      input,
      diff({ headers: { 'X-Old': '1' } }, { headers: { 'X-New': '1' } })
    );
    expect(out).toBe(input.replace('X-Old', 'X-New'));
  });

  // The server reads env in file order: a later entry can use an earlier one.
  it('keeps the place of an env key that the env editor renames', () => {
    const input = `steps:
  - name: a
    env:
      # base
      HOST: example.com
      URL: https://\${HOST}/x
    run: echo $URL
`;
    const out = runAll(
      input,
      env(input, { API_HOST: 'example.com', URL: 'https://${HOST}/x' })
    );
    expect(out).toBe(input.replace('HOST: example', 'API_HOST: example'));
    expect(Object.keys(stepOf(out).value.env as object)).toEqual([
      'API_HOST',
      'URL',
    ]);
  });

  it('keeps the place and the comment of a one-key env that is renamed', () => {
    const input = `steps:
  - name: a
    # vars
    env:
      A: "1"
    run: echo $B
`;
    const out = runAll(input, env(input, { B: '1' }));
    expect(out).toBe(input.replace('A: "1"', 'B: "1"'));
  });

  // The editor shows a key with no value as the text null.
  it('keeps the value of an env key that is not a string when renamed', () => {
    const input = `steps:
  - name: a
    env:
      A:
      N: 1
    run: y
`;
    const ops = env(input, { A2: 'null', N: '1' });
    expect(ops).toEqual([
      {
        kind: 'renameStepField',
        step: 'steps[0]',
        path: ['env', 'A'],
        name: 'A2',
      },
    ]);
    expect(runAll(input, ops)).toBe(input.replace('A:', 'A2:'));
  });

  // The env editor sends nothing while two rows share a key, so one edit
  // can remove rows and add one. The new key must come after the entries
  // that stay, as its value may read them.
  it('adds an env key after the entries that stay when rows go', () => {
    const input = `steps:
  - name: a
    env:
      TMP: /tmp
      OLD: x
      ROOT: /srv
    run: y
`;
    const out = runAll(
      input,
      env(input, { ROOT: '/srv', DATA: '${ROOT}/data' })
    );
    expect(Object.keys(stepOf(out).value.env as object)).toEqual([
      'ROOT',
      'DATA',
    ]);
  });

  it('keeps the place and the comment of a with whose map is emptied', () => {
    const input = `steps:
  - name: a
    # request
    with:
      headers:
        X: "1"
    run: y
`;
    const out = runAll(
      input,
      diff({ headers: { X: '1' } }, { headers: {}, url: 'u' })
    );
    expect(out).toBe(
      input.replace(
        '      headers:\n        X: "1"\n',
        '      headers: {}\n      url: u\n'
      )
    );
  });

  // A cleared field stays in the form as a key without a value.
  it('keeps a with and its comment when cleared fields empty a map', () => {
    const input = `steps:
  - name: a
    # request
    with:
      headers:
        X: "1"
    run: y
`;
    const out = runAll(
      input,
      diff({ headers: { X: '1' } }, { headers: { X: undefined }, url: 'u' })
    );
    expect(out).toBe(
      input.replace('      headers:\n        X: "1"\n', '      url: u\n')
    );
  });

  // The editor sends a rename and a new value of one row in one commit.
  it('writes nothing of an env row whose rename is refused', () => {
    const input = `steps:
  - name: a
    env:
      &k A: "1"
      B: *k
    run: y
`;
    const ops = env(input, { A2: '2', B: 'A' });
    const out = ops.reduce((text, op) => {
      const result = applyEdit(text, op);
      return result.ok ? result.text : text;
    }, input);
    expect(out).toBe(input);
  });

  it('reaches the form value when values change kind', () => {
    const input = `steps:
  - name: a
    with:
      a: 1
      b:
        x: 1
      h:
        X: "1"
    run: y
`;
    const prev = { a: 1, b: { x: 1 }, h: { X: '1' } };
    const next = { a: { y: 2 }, b: 5, h: {}, u: 'u' };
    expect(stepOf(runAll(input, diff(prev, next))).value.with).toEqual(next);
  });

  it('keeps the empty map of a list item that the form moves', () => {
    const input = `steps:
  - name: a
    with:
      items:
        - x:
            a: 1
          k: 1
        - x: {}
          k: 2
`;
    const prev = { items: [{ x: { a: 1 }, k: 1 }, { x: {}, k: 2 }] };
    const next = { items: [{ x: {}, k: 2 }, { x: { a: 1 }, k: 1 }] };
    expect(stepOf(runAll(input, diff(prev, next))).value.with).toEqual(next);
  });
});
