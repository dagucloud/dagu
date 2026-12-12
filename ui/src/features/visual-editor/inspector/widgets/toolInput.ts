// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import type { RJSFSchema, UiSchema } from '@rjsf/utils';
import type { JSONSchema } from '../../contracts';
import type { ScalarKind } from './ValueOrReference';
import { isLongText } from './uiSchema';

type Scalar = string | number | boolean;

/**
 * How the arguments form edits a value of a tool's input schema. Every
 * value takes a `${...}` reference: `text` as typed, `scalar` and `choice`
 * beside a value of their type or one of their values, and `map` in its
 * values. `free` stands for a schema that the form cannot show, whose
 * value is edited as text or in YAML.
 */
export type InputShape = { description?: string } & (
  | { kind: 'text' }
  | { kind: 'scalar'; type: ScalarKind }
  | { kind: 'choice'; values: Scalar[] }
  | { kind: 'map' }
  | ObjectShape
  | { kind: 'array'; items: InputShape }
  | { kind: 'free' }
);

/** An object of the input, with its properties and the required ones. */
export interface ObjectShape {
  kind: 'object';
  properties: Record<string, InputShape>;
  required: string[];
  description?: string;
}

/** A schema and uiSchema of the rjsf form of a value. */
export interface ValueForm {
  schema: RJSFSchema;
  uiSchema: UiSchema;
}

const SCALAR_TYPES: readonly string[] = ['integer', 'number', 'boolean'];
const VALUE_OR_REFERENCE: UiSchema = { 'ui:field': 'ValueOrReference' };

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

/** The value at a local JSON pointer such as `#/$defs/Filter` in root. */
function pointerTarget(root: unknown, ref: string): unknown {
  if (!ref.startsWith('#')) {
    return undefined;
  }
  let node = root;
  for (const token of ref.slice(1).split('/').slice(1)) {
    const key = decodeURIComponent(token)
      .replace(/~1/g, '/')
      .replace(/~0/g, '~');
    node = isRecord(node) ? node[key] : undefined;
  }
  return node;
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

function readShape(
  node: unknown,
  root: unknown,
  refs: ReadonlySet<string>
): InputShape {
  if (!isRecord(node)) {
    return { kind: 'free' };
  }
  const description =
    typeof node.description === 'string' ? node.description : undefined;
  if (typeof node.$ref === 'string') {
    // A schema that refers to itself would read forever.
    const target = refs.has(node.$ref)
      ? undefined
      : pointerTarget(root, node.$ref);
    if (!isRecord(target)) {
      return { kind: 'free', description };
    }
    const shape = readShape(target, root, new Set(refs).add(node.$ref));
    return description ? { ...shape, description } : shape;
  }
  const branch = nullableBranch(node);
  if (branch !== undefined) {
    return withDescription(readShape(branch, root, refs), description);
  }
  if (node.anyOf || node.oneOf || node.allOf || node.not || node.if) {
    return { kind: 'free', description };
  }
  if (Array.isArray(node.enum)) {
    const values = node.enum.filter(isScalar);
    return values.length > 0
      ? { kind: 'choice', values, description }
      : { kind: 'free', description };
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
      ? { kind: 'array', items: readShape(node.items, root, refs), description }
      : { kind: 'free', description };
  }
  if (
    (type === 'object' || type === undefined) &&
    isRecord(node.properties) &&
    Object.keys(node.properties).length > 0
  ) {
    const properties = Object.fromEntries(
      Object.entries(node.properties).map(([key, property]) => [
        key,
        readShape(property, root, refs),
      ])
    );
    const required = Array.isArray(node.required)
      ? node.required.filter(
          (key): key is string =>
            typeof key === 'string' && hasOwn(properties, key)
        )
      : [];
    return { kind: 'object', properties, required, description };
  }
  if (
    type === 'object' &&
    isRecord(node.additionalProperties) &&
    node.additionalProperties.type === 'string'
  ) {
    return { kind: 'map', description };
  }
  return { kind: 'free', description };
}

/**
 * The object of a tool's input schema that the form edits, or null when the
 * schema lists no input. Local `$ref`s are read in place; a schema of
 * another dialect, such as MCP's default draft 2020-12, is read for the
 * keywords that draft-07 shares with it.
 */
export function readToolInput(inputSchema: unknown): ObjectShape | null {
  const shape = readShape(inputSchema, inputSchema, new Set());
  return shape.kind === 'object' && Object.keys(shape.properties).length > 0
    ? shape
    : null;
}

/**
 * Whether the form of shape can show value without changing it. A value
 * that does not fit is kept, and edited as text or in YAML. null stands for
 * no value.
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

function freeForm(description: string | undefined): ValueForm {
  return { schema: { description }, uiSchema: { 'ui:field': 'FreeValue' } };
}

function shapeForm(name: string, shape: InputShape, value: unknown): ValueForm {
  const { description } = shape;
  if (!fits(shape, value)) {
    return freeForm(description);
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
        uiSchema: VALUE_OR_REFERENCE,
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
      return freeForm(description);
  }
}

/**
 * The rjsf form of an object of a tool's input that holds value: a field
 * for each property, labelled with its key. A property whose value does not
 * fit its shape takes a free value, as does a schema that the form cannot
 * show. Defaults and formats are left out: the form writes only what the
 * user enters, and every field takes a reference.
 */
export function objectForm(
  shape: ObjectShape,
  value: Record<string, unknown>
): ValueForm {
  const schemas: Record<string, RJSFSchema> = {};
  const uiSchema: UiSchema = {};
  for (const [key, property] of Object.entries(shape.properties)) {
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
      required: shape.required,
      description: shape.description,
    },
    uiSchema,
  };
}
