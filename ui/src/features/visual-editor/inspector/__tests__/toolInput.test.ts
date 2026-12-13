// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import {
  fits,
  objectForm,
  readToolInput,
  type InputShape,
} from '../widgets/toolInput';

/** The shape of the input `value` of a schema whose properties are given. */
function shapeOf(
  value: unknown,
  extra: Record<string, unknown> = {}
): InputShape | undefined {
  return readToolInput({
    type: 'object',
    properties: { value },
    ...extra,
  })?.properties.value;
}

describe('readToolInput', () => {
  // MCP gives `{}` for a tool without an input schema.
  it.each([
    ['no schema', undefined],
    ['an empty schema', {}],
    ['an object without properties', { type: 'object' }],
    ['empty properties', { type: 'object', properties: {} }],
    ['a list', { type: 'array', items: { type: 'string' } }],
    ['a reference to itself', { $ref: '#' }],
    [
      'a reference to no schema',
      { $ref: '#/$defs/Gone', properties: { a: { type: 'string' } } },
    ],
  ])('lists no input for %s', (_, schema) => {
    expect(readToolInput(schema)).toBeNull();
  });

  // Each case is a schema that real servers send, and how the form takes
  // its value: as fields, or as text or JSON of the types that it names.
  it.each<[string, unknown, InputShape]>([
    ['a nullable string', { type: ['string', 'null'] }, { kind: 'text' }],
    [
      'several types',
      { type: ['string', 'number'] },
      { kind: 'free', types: ['string', 'number'] },
    ],
    [
      'listed values with null and numbers',
      { enum: [1, 2, null] },
      { kind: 'choice', values: [1, 2] },
    ],
    [
      'a map of strings',
      { type: 'object', additionalProperties: { type: 'string' } },
      { kind: 'map' },
    ],
    [
      'an object without properties',
      { type: 'object' },
      { kind: 'free', types: ['object'] },
    ],
    [
      'an array without items',
      { type: 'array' },
      { kind: 'free', types: ['array'] },
    ],
    [
      'a union of typed branches',
      { oneOf: [{ type: 'string' }, { type: 'object' }] },
      { kind: 'free', types: ['string', 'object'] },
    ],
    [
      'allOf',
      { allOf: [{ type: 'string' }, { minLength: 1 }] },
      { kind: 'free' },
    ],
    [
      'a remote reference',
      { $ref: 'https://example.com/s.json' },
      { kind: 'free' },
    ],
    // The pointer does not decode.
    ['a malformed pointer', { $ref: '#/$defs/%' }, { kind: 'free' }],
    [
      'a description beside a reference',
      { $ref: '#/$defs/Id', description: 'The id.' },
      { kind: 'text', description: 'The id.' },
    ],
    // Older Pydantic versions write a reference to a model this way.
    [
      'allOf of one reference',
      { allOf: [{ $ref: '#/$defs/Id' }], description: 'The owner.' },
      { kind: 'text', description: 'The owner.' },
    ],
    [
      'anyOf of one branch',
      { anyOf: [{ type: 'integer' }] },
      { kind: 'scalar', type: 'integer' },
    ],
  ])('reads %s', (_, schema, shape) => {
    expect(
      shapeOf(schema, {
        $defs: { Id: { type: 'string', description: 'An id.' } },
      })
    ).toEqual(shape);
  });

  it('reads the escapes of a pointer', () => {
    expect(
      shapeOf(
        { $ref: '#/$defs/a~1b%20c~0' },
        { $defs: { 'a/b c~': { type: 'integer' } } }
      )
    ).toEqual({ kind: 'scalar', type: 'integer' });
  });

  // The description nearest the root is the tool input's.
  it('reads the inputs that a reference and a sole branch lead to', () => {
    expect(
      readToolInput({
        $ref: '#/$defs/Args',
        description: 'The arguments.',
        $defs: {
          Args: {
            anyOf: [
              {
                type: 'object',
                description: 'Args.',
                properties: { a: { type: 'string' } },
                required: ['a'],
              },
              { type: 'null' },
            ],
          },
        },
      })
    ).toEqual({
      kind: 'object',
      properties: { a: { kind: 'text' } },
      required: ['a'],
      extra: { kind: 'free' },
      description: 'The arguments.',
    });
  });

  it('requires only the inputs that it lists', () => {
    expect(
      readToolInput({
        type: 'object',
        properties: { a: { type: 'string' } },
        required: ['a', 'b'],
      })?.required
    ).toEqual(['a']);
  });

  // A schema without additionalProperties takes any other key.
  it.each<[string, unknown, InputShape | null]>([
    ['no rule', undefined, { kind: 'free' }],
    ['false', false, null],
    ['a schema', { type: 'integer' }, { kind: 'scalar', type: 'integer' }],
  ])('reads the other keys of an object with %s', (_, rule, extra) => {
    expect(
      readToolInput({
        type: 'object',
        properties: { a: { type: 'string' } },
        ...(rule === undefined ? {} : { additionalProperties: rule }),
      })?.extra
    ).toEqual(extra);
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
      properties: { child: { kind: 'free', types: ['object'], cut: 'input' } },
      required: [],
      extra: { kind: 'free' },
    });
  });

  // Each level refers to the next definition twice: read in full, the
  // schema of about 2.5 KB would make 2^25 shapes.
  it('reads a schema that shares its definitions within bounds', () => {
    const defs: Record<string, unknown> = { D0: { type: 'string' } };
    for (let level = 1; level <= 25; level++) {
      const ref = { $ref: `#/$defs/D${level - 1}` };
      defs[`D${level}`] = {
        type: 'object',
        properties: { left: ref, right: ref },
      };
    }
    const input = readToolInput({
      type: 'object',
      properties: { root: { $ref: '#/$defs/D25' } },
      $defs: defs,
    })!;

    let shapes = 0;
    const count = (shape: InputShape) => {
      shapes++;
      if (shape.kind === 'object') {
        Object.values(shape.properties).forEach(count);
      }
    };
    count(input);
    expect(shapes).toBeLessThan(1000);
    expect(objectForm(input, {}).schema.properties).toHaveProperty('root');
  });

  // The bounds cut the deepest objects first: an input that takes them all
  // leaves the typed controls of the inputs after it, and says it was cut.
  it('keeps the inputs after one that the bounds cut', () => {
    const defs: Record<string, unknown> = { T0: { type: 'string' } };
    for (let level = 1; level <= 12; level++) {
      const ref = { $ref: `#/$defs/T${level - 1}` };
      defs[`T${level}`] = {
        type: 'object',
        properties: { left: ref, right: ref },
      };
    }
    const input = readToolInput({
      type: 'object',
      properties: {
        tree: { $ref: '#/$defs/T12' },
        limit: { type: 'integer' },
        state: { enum: ['open', 'closed'] },
        flag: { type: 'boolean' },
      },
      $defs: defs,
    })!;

    expect(input.properties.limit).toEqual({ kind: 'scalar', type: 'integer' });
    expect(input.properties.state).toEqual({
      kind: 'choice',
      values: ['open', 'closed'],
    });
    expect(input.properties.flag).toEqual({ kind: 'scalar', type: 'boolean' });
    let node = input.properties.tree!;
    while (node.kind === 'object') {
      node = node.properties.left!;
    }
    expect(node).toEqual({ kind: 'free', types: ['object'], cut: 'input' });
  });

  // An input whose own schema is too large is cut alone: the small inputs
  // beside it keep their fields.
  it('cuts a large input alone', () => {
    const keys = Array.from({ length: 600 }, (_, i) => [
      `k${i}`,
      { type: 'string' },
    ]);
    const input = readToolInput({
      type: 'object',
      properties: {
        record: { type: 'object', properties: Object.fromEntries(keys) },
        labels: { type: 'array', items: { type: 'string' } },
        where: { type: 'object', properties: { state: { type: 'string' } } },
      },
    })!;

    expect(input.properties.record).toEqual({
      kind: 'free',
      types: ['object'],
      cut: 'input',
    });
    expect(input.properties.labels).toEqual({
      kind: 'array',
      items: { kind: 'text' },
    });
    expect(input.properties.where).toMatchObject({
      kind: 'object',
      properties: { state: { kind: 'text' } },
    });
  });

  // Inputs that are too many together give up their levels one at a time,
  // the latest first, and say that the tool has too many.
  it('cuts the inputs of a tool with too many one at a time', () => {
    const fields = Object.fromEntries(
      Array.from({ length: 20 }, (_, i) => [`f${i}`, { type: 'string' }])
    );
    const input = readToolInput({
      type: 'object',
      properties: Object.fromEntries(
        Array.from({ length: 24 }, (_, i) => [
          `i${i}`,
          { type: 'object', properties: fields },
        ])
      ),
    })!;

    const kinds = Object.values(input.properties).map((shape) => shape.kind);
    expect(kinds.filter((kind) => kind === 'object')).toHaveLength(23);
    expect(input.properties.i23).toEqual({
      kind: 'free',
      types: ['object'],
      cut: 'tool',
    });
  });

  // A key such as __proto__ is a key of the input, not of the prototype.
  it('builds a form with no key of the prototype', () => {
    const input = readToolInput(
      JSON.parse(
        '{"type":"object","properties":{"__proto__":{"type":"string"},"title":{"type":"string"}}}'
      )
    )!;
    const form = objectForm(input, {});

    expect(Object.keys(input.properties)).toEqual(['__proto__', 'title']);
    // The form cannot set __proto__: it leaves the input out.
    expect(Object.keys(form.schema.properties!)).toEqual(['title']);
    expect(Object.getPrototypeOf(form.schema.properties)).toBe(
      Object.prototype
    );
  });
});

describe('fits', () => {
  const input = readToolInput({
    type: 'object',
    properties: {
      title: { type: 'string' },
      size: { type: 'integer' },
      level: { enum: ['low', 'high'] },
      tags: { type: 'array', items: { type: 'string' } },
      owner: {
        type: 'object',
        properties: { team: { type: 'string' } },
      },
    },
  })!;

  // A key that every object inherits is not an input.
  it('takes no key that the input does not list', () => {
    expect(fits(input, { title: 'a' })).toBe(true);
    expect(fits(input, { toString: 'a' })).toBe(false);
  });

  it.each<[string, unknown, boolean]>([
    ['a number as text', { title: 3 }, true],
    ['a reference for a number', { size: '${params.size}' }, true],
    ['a list for a number', { size: [1] }, false],
    ['an unlisted text', { level: 'mid' }, true],
    ['an unlisted number', { level: 2 }, false],
    ['a list of text', { tags: ['a'] }, true],
    ['a list with an object', { tags: [{}] }, false],
    // The fields of an object cannot show a key that it does not list.
    ['an object with another key', { owner: { id: 3 } }, false],
    ['no value', { title: null }, true],
  ])('tells whether the fields show %s', (_, value, expected) => {
    expect(fits(input, value)).toBe(expected);
  });
});
