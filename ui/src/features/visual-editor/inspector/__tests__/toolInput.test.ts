// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { fits, readToolInput } from '../widgets/toolInput';

describe('readToolInput', () => {
  // MCP gives `{}` for a tool without an input schema.
  it.each([
    ['no schema', undefined],
    ['an empty schema', {}],
    ['an object without properties', { type: 'object' }],
    ['empty properties', { type: 'object', properties: {} }],
    ['a list', { type: 'array', items: { type: 'string' } }],
  ])('lists no input for %s', (_, schema) => {
    expect(readToolInput(schema)).toBeNull();
  });

  it('reads a schema that refers to itself without end', () => {
    const input = readToolInput({
      type: 'object',
      properties: { tree: { $ref: '#/$defs/Node' } },
      $defs: {
        Node: {
          type: 'object',
          properties: { child: { $ref: '#/$defs/Node' } },
        },
      },
    });

    expect(input?.properties.tree).toEqual({
      kind: 'object',
      properties: { child: { kind: 'free' } },
      required: [],
    });
  });
});

describe('fits', () => {
  const input = readToolInput({
    type: 'object',
    properties: { title: { type: 'string' } },
  })!;

  // A key that every object inherits is not an input.
  it('takes no key that the input does not list', () => {
    expect(fits(input, { title: 'a' })).toBe(true);
    expect(fits(input, { toString: 'a' })).toBe(false);
  });
});
