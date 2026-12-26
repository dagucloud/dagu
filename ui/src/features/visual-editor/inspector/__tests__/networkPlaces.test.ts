// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { applyEdit, parseDagDocLenient } from '../../doc';
import {
  allowEdit,
  entryWritten,
  networkPlaces,
  type BuiltinNames,
} from '../sections/sandbox/stepSandbox';

const BUILTINS: BuiltinNames = {
  actions: new Set(['http.request']),
  actionPatterns: [],
  types: new Set(),
};

/** Where the step with explicit name step of text has its network. */
function placesOf(text: string, step: string) {
  const model = parseDagDocLenient(text);
  const key = model.steps.find((item) => item.explicitName === step)!.key;
  return networkPlaces(model, key, BUILTINS, undefined);
}

/** text with entry allowed for step, as the button of a refusal does. */
function allowed(text: string, step: string, entry: string): string {
  const places = placesOf(text, step);
  if (places.kind !== 'places') throw new Error(places.kind);
  const result = applyEdit(text, allowEdit(places.places, entry));
  if (!result.ok) throw new Error(`${result.code}: ${result.message}`);
  return result.text;
}

describe('networkPlaces', () => {
  it('finds the sandbox of the step itself', () => {
    const text = `steps:
  - name: fetch
    sandbox:
      network: [pypi.org]
    run: pip download x
`;
    expect(placesOf(text, 'fetch')).toEqual({
      kind: 'places',
      places: [
        {
          place: { kind: 'step', key: 'steps[0]', path: [] },
          network: ['pypi.org'],
        },
      ],
    });
  });

  it('finds the sandbox of the DAG for a step without its own', () => {
    const text = `sandbox: true
steps:
  - name: fetch
    run: curl https://example.com
`;
    expect(placesOf(text, 'fetch')).toEqual({
      kind: 'places',
      places: [{ place: { kind: 'dag' }, network: undefined }],
    });
    expect(allowed(text, 'fetch', 'example.com')).toBe(`sandbox:
  network:
    - "*"
    - example.com
steps:
  - name: fetch
    run: curl https://example.com
`);
  });

  // The short form takes the settings of the place that describes the name,
  // which can be another step or a step of a foreach body.
  it('finds the place that describes the name of the short form', () => {
    const text = `steps:
  - name: setup
    foreach:
      items: [a]
      steps:
        - sandbox: { name: dev, network: [pypi.org] }
          run: pip install x
  - name: fetch
    sandbox: dev
    run: curl https://example.com
`;
    expect(placesOf(text, 'fetch')).toEqual({
      kind: 'places',
      places: [
        {
          place: {
            kind: 'step',
            key: 'steps[0]',
            path: ['foreach', 'steps', 0],
          },
          network: ['pypi.org'],
        },
      ],
    });
    expect(allowed(text, 'fetch', 'example.com')).toContain(
      '- sandbox: {name: dev, network: [pypi.org, example.com]}'
    );
  });

  it('gives every place that describes a name, which stay equal', () => {
    const text = `sandbox:
  name: dev
  network: [pypi.org]
steps:
  - name: build
    sandbox: { name: dev, network: [pypi.org] }
    run: make
`;
    expect(allowed(text, 'build', 'example.com')).toBe(`sandbox:
  name: dev
  network: [pypi.org, example.com]
steps:
  - name: build
    sandbox: {name: dev, network: [pypi.org, example.com]}
    run: make
`);
  });

  // The server compares the descriptions of a name as written but trimmed,
  // also one with a reference, which resolves only when the step starts.
  it('gives every place that describes a name with a reference', () => {
    const text = `steps:
  - name: install
    sandbox: { name: "box-\${params.env}", network: [pypi.org] }
    run: pip download x
  - name: test
    sandbox: { name: " box-\${params.env}", network: [pypi.org] }
    run: make
`;
    expect(allowed(text, 'test', 'example.com')).toBe(`steps:
  - name: install
    sandbox: {name: "box-\${params.env}", network: [pypi.org, example.com]}
    run: pip download x
  - name: test
    sandbox: {name: " box-\${params.env}", network: [pypi.org, example.com]}
    run: make
`);
  });

  // A merge key can give a step the description of a name, which the
  // server compares too.
  it('reads a description that a merge key gives a step', () => {
    const text = `sandbox: { name: dev, network: [pypi.org] }
steps:
  - <<: &box
      sandbox: { name: dev, network: [pypi.org] }
    name: install
    run: pip download x
  - name: test
    run: make
`;
    expect(placesOf(text, 'test')).toEqual({ kind: 'shared' });
  });

  it('tells whether each place writes an entry', () => {
    const text = `sandbox:
  network: ["*", "DB.internal:5432"]
steps:
  - name: query
    run: psql
`;
    const places = placesOf(text, 'query');
    if (places.kind !== 'places') throw new Error(places.kind);
    expect(entryWritten(places.places, 'db.internal:5432')).toBe(true);
    expect(entryWritten(places.places, 'db.internal:6432')).toBe(false);
  });

  // The server compares each description of a name, also one that a
  // template gives the step that expands it, which can be in a base config.
  it('gives no place for a name that a template can describe too', () => {
    const text = `sandbox: { name: dev, network: [pypi.org] }
actions:
  fetch-it:
    template:
      sandbox: { name: dev, network: [pypi.org] }
      run: pip download x
steps:
  - name: fetch
    action: fetch-it
  - name: build
    run: make
`;
    expect(placesOf(text, 'build')).toEqual({ kind: 'template' });
    // A step that sets its own sandbox takes none from its template.
    expect(
      placesOf(
        text.replace(
          '    action: fetch-it',
          '    action: fetch-it\n    sandbox: dev'
        ),
        'build'
      )
    ).toEqual({
      kind: 'places',
      places: [{ place: { kind: 'dag' }, network: ['pypi.org'] }],
    });
  });

  it('gives no place where the document cannot take the entry', () => {
    const shared = `x-box: &box
  network: [pypi.org]
sandbox: *box
steps:
  - name: fetch
    run: pip download x
`;
    const unreadable = `sandbox:
  network: pypi.org
steps:
  - name: fetch
    run: pip download x
`;
    const action = `sandbox: true
actions:
  fetch-it:
    template:
      run: curl https://example.com
steps:
  - name: fetch
    action: fetch-it
`;
    const host = `sandbox: true
steps:
  - name: fetch
    sandbox: false
    run: curl https://example.com
`;
    const undescribed = `steps:
  - name: fetch
    run: curl https://example.com
`;
    expect(placesOf(shared, 'fetch')).toEqual({ kind: 'shared' });
    expect(placesOf(unreadable, 'fetch')).toEqual({ kind: 'unreadable' });
    expect(placesOf(action, 'fetch')).toEqual({ kind: 'action' });
    expect(placesOf(host, 'fetch')).toEqual({ kind: 'elsewhere' });
    expect(placesOf(undescribed, 'fetch')).toEqual({ kind: 'elsewhere' });
  });
});
