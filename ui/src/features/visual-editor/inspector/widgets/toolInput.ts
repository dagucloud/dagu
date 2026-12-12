// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import type { RJSFSchema, UiSchema } from '@rjsf/utils';
import type { JSONSchema } from '../../contracts';
import { JSON_TYPES_OPTION, type JsonType } from './JsonValueField';
import { isLongText } from './uiSchema';
import { REFERENCE_AS_TEXT_OPTION, type ScalarKind } from './ValueOrReference';

type Scalar = string | number | boolean;

/**
 * How the arguments form edits a value of a tool's input schema. Every
 * value takes a `${...}` reference: `text` as typed, `scalar` and `choice`
 * beside a value of their type or one of their values, and `map` in its
 * values. `free` stands for a schema that the form cannot show as fields,
 * whose value is edited as text or JSON of the types that it names.
 */
export type InputShape = { description?: string } & (
  | { kind: 'text' }
  | { kind: 'scalar'; type: ScalarKind }
  | { kind: 'choice'; values: Scalar[] }
  | { kind: 'map' }
  | ObjectShape
  | { kind: 'array'; items: InputShape }
  | { kind: 'free'; types?: JsonType[] }
);

/**
 * An object of the input, with its properties and the required ones.
 * `extra` is the shape of a key that the properties do not list, or null
 * when the schema allows none.
 */
export interface ObjectShape {
  kind: 'object';
  properties: Record<string, InputShape>;
  required: string[];
  extra: InputShape | null;
  description?: string;
}

/** A schema and uiSchema of the rjsf form of a value. */
export interface ValueForm {
  schema: RJSFSchema;
  uiSchema: UiSchema;
}

/**
 * The most schemas that one input reads. A definition that several
 * properties refer to is read at each of them, so a small schema can stand
 * for a large form; past the budget a value is free.
 */
const MAX_SHAPES = 500;
/** The deepest objects and arrays that the form shows as fields. */
const MAX_DEPTH = 8;

const JSON_TYPES: readonly string[] = [
  'string',
  'number',
  'integer',
  'boolean',
  'object',
  'array',
  'null',
];
const SCALAR_TYPES: readonly string[] = ['integer', 'number', 'boolean'];

/**
 * Keys that rjsf cannot set: lodash `set`, which the form writes with,
 * refuses them. The form shows their values and leaves the edit to YAML.
 */
const UNSETTABLE_KEYS: ReadonlySet<string> = new Set([
  '__proto__',
  'constructor',
  'prototype',
]);

/** Whether the arguments form can set the value of key. */
export function settable(key: string): boolean {
  return !UNSETTABLE_KEYS.has(key);
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

/** Whether key is a key of record itself, not of its prototype. */
export function hasOwn(record: object, key: string): boolean {
  return Object.prototype.hasOwnProperty.call(record, key);
}

function isScalar(value: unknown): value is Scalar {
  return (
    typeof value === 'string' ||
    typeof value === 'number' ||
    typeof value === 'boolean'
  );
}

/**
 * The value at a local JSON pointer such as `#/$defs/Filter` in root, or
 * undefined for a pointer that is not local or does not decode.
 */
function pointerTarget(root: unknown, ref: string): unknown {
  if (!ref.startsWith('#')) {
    return undefined;
  }
  let node = root;
  for (const token of ref.slice(1).split('/').slice(1)) {
    let key: string;
    try {
      key = decodeURIComponent(token);
    } catch {
      return undefined;
    }
    key = key.replace(/~1/g, '/').replace(/~0/g, '~');
    node = isRecord(node) && hasOwn(node, key) ? node[key] : undefined;
  }
  return node;
}

/** The JSON types that a schema's `type` names, or none for any. */
function typesOf(type: unknown): JsonType[] | undefined {
  const types = (Array.isArray(type) ? type : [type]).filter(
    (item): item is JsonType =>
      typeof item === 'string' && JSON_TYPES.includes(item)
  );
  return types.length > 0 ? types : undefined;
}

/**
 * The JSON types of a union whose branches each name theirs, such as
 * `anyOf: [{type: string}, {type: object}]`, or none for any.
 */
function unionTypes(node: Record<string, unknown>): JsonType[] | undefined {
  const branches = node.anyOf ?? node.oneOf;
  if (!Array.isArray(branches) || branches.length === 0) {
    return undefined;
  }
  const types = new Set<JsonType>();
  for (const branch of branches) {
    const named = isRecord(branch) ? typesOf(branch.type) : undefined;
    if (!named) {
      return undefined;
    }
    named.forEach((type) => types.add(type));
  }
  return [...types];
}

function free(node: Record<string, unknown>, description?: string): InputShape {
  return {
    kind: 'free',
    types: typesOf(node.type) ?? unionTypes(node),
    description,
  };
}

/** The JSON types that the form of shape writes, or none for any. */
export function shapeTypes(shape: InputShape): JsonType[] | undefined {
  switch (shape.kind) {
    case 'text':
      return ['string'];
    case 'scalar':
      return [shape.type];
    case 'choice':
      return [
        ...new Set(
          shape.values.map((value) =>
            typeof value === 'number'
              ? 'number'
              : typeof value === 'boolean'
                ? 'boolean'
                : 'string'
          )
        ),
      ];
    case 'map':
    case 'object':
      return ['object'];
    case 'array':
      return ['array'];
    case 'free':
      return shape.types;
  }
}

/** The one type of schema besides null, null for several, undefined for none. */
function soleType(type: unknown): string | null | undefined {
  const types = (Array.isArray(type) ? type : [type]).filter(
    (item): item is string => typeof item === 'string' && item !== 'null'
  );
  if (types.length > 1) {
    return null;
  }
  return types[0];
}

/** The one branch of a union with null, as a nullable value declares it. */
function nullableBranch(node: Record<string, unknown>): unknown {
  const branches = node.anyOf ?? node.oneOf;
  if (!Array.isArray(branches)) {
    return undefined;
  }
  const others = branches.filter(
    (branch) => !(isRecord(branch) && branch.type === 'null')
  );
  return others.length === 1 && others.length < branches.length
    ? others[0]
    : undefined;
}

function withDescription(
  shape: InputShape,
  description: string | undefined
): InputShape {
  return description && !shape.description ? { ...shape, description } : shape;
}

/** The input schema that a read is in, and the shapes that it can still read. */
interface Reading {
  root: unknown;
  left: number;
}

function readShape(
  node: unknown,
  reading: Reading,
  refs: ReadonlySet<string>,
  depth: number
): InputShape {
  if (!isRecord(node)) {
    return { kind: 'free' };
  }
  const description =
    typeof node.description === 'string' ? node.description : undefined;
  if (reading.left <= 0 || depth > MAX_DEPTH) {
    return free(node, description);
  }
  reading.left--;
  if (typeof node.$ref === 'string') {
    // A schema that refers to itself would read forever.
    const target = refs.has(node.$ref)
      ? undefined
      : pointerTarget(reading.root, node.$ref);
    if (!isRecord(target)) {
      return { kind: 'free', description };
    }
    const shape = readShape(
      target,
      reading,
      new Set(refs).add(node.$ref),
      depth
    );
    return description ? { ...shape, description } : shape;
  }
  const branch = nullableBranch(node);
  if (branch !== undefined) {
    return withDescription(
      readShape(branch, reading, refs, depth),
      description
    );
  }
  if (node.anyOf || node.oneOf || node.allOf || node.not || node.if) {
    return free(node, description);
  }
  if (Array.isArray(node.enum)) {
    const values = node.enum.filter(isScalar);
    return values.length > 0
      ? { kind: 'choice', values, description }
      : free(node, description);
  }
  const type = soleType(node.type);
  if (type === 'string') {
    return { kind: 'text', description };
  }
  if (type && SCALAR_TYPES.includes(type)) {
    return { kind: 'scalar', type: type as ScalarKind, description };
  }
  if (type === 'array') {
    return isRecord(node.items)
      ? {
          kind: 'array',
          items: readShape(node.items, reading, refs, depth + 1),
          description,
        }
      : free(node, description);
  }
  if (
    (type === 'object' || type === undefined) &&
    isRecord(node.properties) &&
    Object.keys(node.properties).length > 0
  ) {
    const properties = Object.fromEntries(
      Object.entries(node.properties).map(([key, property]) => [
        key,
        readShape(property, reading, refs, depth + 1),
      ])
    );
    const required = Array.isArray(node.required)
      ? node.required.filter(
          (key): key is string =>
            typeof key === 'string' && hasOwn(properties, key)
        )
      : [];
    // A schema without additionalProperties allows any other key.
    const extra =
      node.additionalProperties === false
        ? null
        : isRecord(node.additionalProperties)
          ? readShape(node.additionalProperties, reading, refs, depth + 1)
          : ({ kind: 'free' } as const);
    return { kind: 'object', properties, required, extra, description };
  }
  if (
    type === 'object' &&
    isRecord(node.additionalProperties) &&
    node.additionalProperties.type === 'string'
  ) {
    return { kind: 'map', description };
  }
  return free(node, description);
}

/**
 * The object of a tool's input schema that the form edits, or null when the
 * schema lists no input. Local `$ref`s are read in place; a schema of
 * another dialect, such as MCP's default draft 2020-12, is read for the
 * keywords that draft-07 shares with it. A schema past the form's bounds
 * of size and depth is read as free values from there, so a schema from a
 * server cannot stall the editor.
 */
export function readToolInput(inputSchema: unknown): ObjectShape | null {
  const shape = readShape(
    inputSchema,
    { root: inputSchema, left: MAX_SHAPES },
    new Set(),
    0
  );
  return shape.kind === 'object' && Object.keys(shape.properties).length > 0
    ? shape
    : null;
}

/**
 * Whether the fields of shape can show value without changing it: an
 * object holds no key that its properties lack. A value that does not fit
 * is kept, and edited as text or JSON. null stands for no value.
 */
export function fits(shape: InputShape, value: unknown): boolean {
  if (value === undefined || value === null) {
    return true;
  }
  switch (shape.kind) {
    case 'text':
      // A number written without quotes shows as text, and an edit writes
      // the string that the schema asks for.
      return isScalar(value);
    case 'scalar':
      return (
        typeof value === 'string' ||
        typeof value === (shape.type === 'boolean' ? 'boolean' : 'number')
      );
    case 'choice':
      return typeof value === 'string' || shape.values.includes(value as never);
    case 'map':
      return (
        isRecord(value) &&
        Object.values(value).every((item) => typeof item === 'string')
      );
    case 'object':
      return (
        isRecord(value) &&
        Object.entries(value).every(
          ([key, item]) =>
            hasOwn(shape.properties, key) && fits(shape.properties[key]!, item)
        )
      );
    case 'array':
      return (
        Array.isArray(value) && value.every((item) => fits(shape.items, item))
      );
    case 'free':
      return true;
  }
}

function freeForm(
  types: JsonType[] | undefined,
  description: string | undefined
): ValueForm {
  return {
    schema: { description },
    uiSchema: {
      'ui:field': 'JsonValue',
      'ui:options': { [JSON_TYPES_OPTION]: types },
    },
  };
}

// A reference resolves to text when the step runs, which an input of
// another type receives as it is.
const VALUE_OR_REFERENCE: UiSchema = {
  'ui:field': 'ValueOrReference',
  'ui:options': { [REFERENCE_AS_TEXT_OPTION]: true },
};

function shapeForm(name: string, shape: InputShape, value: unknown): ValueForm {
  const { description } = shape;
  if (!fits(shape, value)) {
    return freeForm(shapeTypes(shape), description);
  }
  switch (shape.kind) {
    case 'text': {
      const schema: JSONSchema = { type: 'string', description };
      return {
        schema: schema as RJSFSchema,
        uiSchema: isLongText(name, schema) ? { 'ui:widget': 'textarea' } : {},
      };
    }
    case 'scalar':
      return {
        schema: { type: shape.type, description },
        uiSchema: VALUE_OR_REFERENCE,
      };
    case 'choice':
      return {
        schema: { enum: shape.values, description },
        uiSchema: shape.values.every((item) => typeof item === 'string')
          ? { 'ui:field': 'ValueOrReference' }
          : VALUE_OR_REFERENCE,
      };
    case 'map':
      return {
        schema: {
          type: 'object',
          additionalProperties: { type: 'string' },
          description,
        },
        uiSchema: { 'ui:field': 'KeyValue' },
      };
    case 'object':
      return objectForm(shape, isRecord(value) ? value : {});
    case 'array': {
      // Every item fits, so each one takes the form of an empty item.
      const items = shapeForm(name, shape.items, undefined);
      return {
        schema: { type: 'array', items: items.schema, description },
        uiSchema: { items: items.uiSchema },
      };
    }
    case 'free':
      return freeForm(shape.types, description);
  }
}

/**
 * The rjsf form of an object of a tool's input that holds value: a field
 * for each property that the form can set, labelled with its key. A
 * property whose value does not fit its shape takes a free value, as does
 * a schema that the form cannot show as fields. Defaults and formats are
 * left out: the form writes only what the user enters, and every field
 * takes a reference.
 */
export function objectForm(
  shape: ObjectShape,
  value: Record<string, unknown>
): ValueForm {
  // Keys that the form cannot set are left out, __proto__ among them, so
  // each key below is an own key of the objects that it is set in.
  const schemas: Record<string, RJSFSchema> = {};
  const uiSchema: UiSchema = {};
  for (const [key, property] of Object.entries(shape.properties)) {
    if (!settable(key)) {
      continue;
    }
    const form = shapeForm(
      key,
      property,
      hasOwn(value, key) ? value[key] : undefined
    );
    schemas[key] = form.schema;
    uiSchema[key] = form.uiSchema;
  }
  return {
    schema: {
      type: 'object',
      properties: schemas,
      required: shape.required.filter(settable),
      description: shape.description,
    },
    uiSchema,
  };
}
