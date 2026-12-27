// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import type { SandboxPlace } from '../../contracts';
import { applyEdit, sameNetworkEntry } from '..';

const DAG: SandboxPlace = { kind: 'dag' };
const FIRST: SandboxPlace = { kind: 'step', key: 'steps[0]', path: [] };

function add(text: string, places: SandboxPlace[], entry: string) {
  return applyEdit(text, { kind: 'addSandboxNetworkEntry', places, entry });
}

function added(text: string, places: SandboxPlace[], entry: string): string {
  const result = add(text, places, entry);
  if (!result.ok) throw new Error(`${result.code}: ${result.message}`);
  return result.text;
}

describe('addSandboxNetworkEntry', () => {
  it('appends to the list of the DAG and keeps its comments', () => {
    const text = `sandbox:
  image: alpine # small
  network:
    # registries
    - pypi.org # python
    - registry.npmjs.org
steps:
  - run: npm test
`;
    expect(added(text, [DAG], 'api.example.com')).toBe(`sandbox:
  image: alpine # small
  network:
    # registries
    - pypi.org # python
    - registry.npmjs.org
    - api.example.com
steps:
  - run: npm test
`);
  });

  // A sandbox without network reaches every public address. The refused
  // destination is a private one, so the list keeps the public ones.
  it('gives true every public address and the entry', () => {
    const text = `sandbox: true # the default
steps:
  - run: psql
`;
    expect(added(text, [DAG], 'db.internal:5432')).toBe(`sandbox: # the default
  network:
    - "*"
    - db.internal:5432
steps:
  - run: psql
`);
  });

  it('gives a sandbox of a step without network every public address and the entry', () => {
    const text = `steps:
  - id: test
    sandbox:
      image: node:26
    run: npm test
`;
    expect(added(text, [FIRST], 'host.internal:5432')).toBe(`steps:
  - id: test
    sandbox:
      image: node:26
      network:
        - "*"
        - host.internal:5432
    run: npm test
`);
  });

  it('keeps the flow style of a list, and quotes a new entry as the one before it', () => {
    const text = `steps:
  - run: curl https://api.example.com
    sandbox: { network: ["*", "pypi.org"] }
`;
    expect(added(text, [FIRST], '10.0.0.5:5432')).toBe(`steps:
  - run: curl https://api.example.com
    sandbox: {network: ["*", "pypi.org", "10.0.0.5:5432"]}
`);
  });

  it('writes the entry alone in an empty list', () => {
    const text = `sandbox:
  network: [] # nothing
steps:
  - run: curl https://example.com
`;
    expect(added(text, [DAG], 'example.com')).toBe(`sandbox:
  network: [example.com] # nothing
steps:
  - run: curl https://example.com
`);
  });

  it('adds the entry at each place that describes a name, in one edit', () => {
    const text = `sandbox:
  name: dev
  network: [pypi.org]
steps:
  - id: build
    foreach:
      items: [a, b]
      steps:
        - sandbox: { name: dev, network: [pypi.org] }
          run: make
  - id: test
    sandbox: dev
    run: make test
`;
    const body: SandboxPlace = {
      kind: 'step',
      key: 'steps[0]',
      path: ['foreach', 'steps', 0],
    };
    expect(added(text, [DAG, body], 'example.com')).toBe(`sandbox:
  name: dev
  network: [pypi.org, example.com]
steps:
  - id: build
    foreach:
      items: [a, b]
      steps:
        - sandbox: {name: dev, network: [pypi.org, example.com]}
          run: make
  - id: test
    sandbox: dev
    run: make test
`);
  });

  it('changes nothing where an equal entry is written', () => {
    const text = `sandbox:
  network: ["API.Example.com:443"]
steps:
  - run: curl https://api.example.com
`;
    expect(add(text, [DAG], 'api.example.com')).toMatchObject({
      ok: false,
      code: 'noop',
    });
  });

  // An edit through an anchor or an alias would change each place that
  // shares the node.
  it('refuses a sandbox that shares YAML', () => {
    const text = `sandbox: &box
  network: [pypi.org]
steps:
  - sandbox: *box
    run: pip install
`;
    expect(add(text, [DAG], 'example.com')).toMatchObject({
      ok: false,
      code: 'invalidYaml',
    });
    expect(add(text, [FIRST], 'example.com')).toMatchObject({
      ok: false,
      code: 'invalidYaml',
    });
  });

  it('refuses a network that is not a list of texts', () => {
    const text = `sandbox:
  network: pypi.org
steps:
  - run: pip install
`;
    expect(add(text, [DAG], 'example.com')).toMatchObject({
      ok: false,
      code: 'invalidYaml',
    });
  });
});

describe('sameNetworkEntry', () => {
  it.each([
    ['api.example.com', 'API.example.com:443'],
    ['2001:db8::1', '[2001:DB8:0::1]:443'],
    ['[fd12::1]:5432', '[fd12:0::1]:5432'],
    ['xn--bcher-kva.example', 'bücher.example'],
    ['10.0.0.5:5432', '[::ffff:10.0.0.5]:5432'],
  ])('%s is %s', (a, b) => {
    expect(sameNetworkEntry(a, b)).toBe(true);
  });

  it.each([
    ['api.example.com', 'api.example.com:8443'],
    ['*.example.com', 'api.example.com'],
    ['*', 'api.example.com'],
    ['host.internal:5432', 'host.internal:6379'],
  ])('%s is not %s', (a, b) => {
    expect(sameNetworkEntry(a, b)).toBe(false);
  });
});
