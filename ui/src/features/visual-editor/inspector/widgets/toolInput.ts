// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import type { RJSFSchema, UiSchema } from '@rjsf/utils';
import type { JSONSchema } from '../../contracts';
import {
  JSON_TYPES_OPTION,
  TOO_LARGE_OPTION,
  type JsonType,
  type TooLarge,
} from './JsonValueField';
import { isLongText } from './uiSchema';
import { REFERENCE_AS_TEXT_OPTION, type ScalarKind } from './ValueOrReference';

type Scalar = string | number | boolean;

/**
 * How the arguments form edits a value of a tool's input schema. Every
 * value takes a `${...}` reference: `text` as typed, `scalar` and `choice`
 * beside a value of their type or one of their values, and `map` in its
 * values. `free` stands for a schema that the form cannot show as fields,
 * whose value is edited as text or JSON of the types that it names; `cut`
 * marks one that it could show, past the bounds of the form, and says why.
 */
export type InputShape = { description?: string } & (
  | { kind: 'text' }
  | { kind: 'scalar'; type: ScalarKind }
  | { kind: 'choice'; values: Scalar[] }
  | { kind: 'map' }
  | ObjectShape
  | { kind: 'array'; items: InputShape }
  | FreeShape
);

/** A value that the form edits as text or JSON. */
interface FreeShape {
  kind: 'free';
  types?: JsonType[];
  cut?: TooLarge;
}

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
 * The most schemas that the form reads for one input, and for all inputs
 * of a tool together as far as their levels can be cut. A definition that
 * several properties refer to is read at each of them, so a small schema
 * can stand for a large form.
 */
const MAX_SHAPES = 500;
/**
 * The most levels of objects and arrays, the arguments among them, that
 * the form shows as fields.
 */
const MAX_LEVELS = 8;
/** The most schemas that the reader reads to choose the levels of inputs. */
const MAX_READS = MAX_SHAPES * MAX_LEVELS;

const COMBINATORS = ['allOf', 'anyOf', 'oneOf'] as const;

const NO_KEYS: ReadonlySet<string> = new Set();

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
 * Keys that the form cannot set: lodash `set`, which rjsf writes with,
 * refuses them. `constructor` and `prototype` show as they are, to be
 * edited in YAML. rjsf's copy of the form data drops `__proto__`, which
 * then shows nowhere and stays in the step as it is.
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

function free(
  node: Record<string, unknown>,
  description?: string
): FreeShape & { description?: string } {
  return {
    kind: 'free',
    types: typesOf(node.type) ?? unionTypes(node),
    description,
  };
}

/** A value of node that the bounds of the form keep from its fields. */
function cut(
  node: Record<string, unknown>,
  description: string | undefined,
  why: TooLarge
): InputShape {
  return { ...free(node, description), cut: why };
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

/**
 * The one schema that a combinator stands for: the sole branch of `allOf`,
 * as older Pydantic versions refer to a model, or the one branch of `anyOf`
 * or `oneOf` besides null, as a nullable value is written.
 */
function soleBranch(node: Record<string, unknown>): unknown {
  const used = COMBINATORS.filter((key) => node[key] !== undefined);
  const key = used.length === 1 ? used[0] : undefined;
  const branches = key ? node[key] : undefined;
  if (!Array.isArray(branches) || node.not || node.if) {
    return undefined;
  }
  const others =
    key === 'allOf'
      ? branches
      : branches.filter(
          (branch) => !(isRecord(branch) && branch.type === 'null')
        );
  return others.length === 1 ? others[0] : undefined;
}

/** shape with the description written beside the schema that holds it. */
function described(
  shape: InputShape,
  description: string | undefined
): InputShape {
  return description ? { ...shape, description } : shape;
}

/**
 * A read of an input: the root, for local references; the levels of
 * objects and arrays that it shows as fields; the most schemas that it
 * reads; and why the levels cut a value. It counts the schemas that it
 * reads, and notes whether the levels cut a value, so that another level
 * would show more.
 */
interface Reading {
  root: unknown;
  levels: number;
  limit: number;
  cut: TooLarge;
  read: number;
  deeper: boolean;
}

/** A value of node past the levels of reading, which notes the cut. */
function pastLevels(
  node: Record<string, unknown>,
  description: string | undefined,
  reading: Reading
): InputShape {
  reading.deeper = true;
  return cut(node, description, reading.cut);
}

/** The keys that node requires among properties. */
function requiredOf(
  node: Record<string, unknown>,
  properties: Record<string, InputShape>
): string[] {
  return Array.isArray(node.required)
    ? node.required.filter(
        (key): key is string =>
          typeof key === 'string' && hasOwn(properties, key)
      )
    : [];
}

function readShape(
  node: unknown,
  reading: Reading,
  refs: ReadonlySet<string>,
  depth: number
): InputShape {
  reading.read++;
  if (reading.read > reading.limit || !isRecord(node)) {
    return { kind: 'free' };
  }
  const description =
    typeof node.description === 'string' ? node.description : undefined;
  if (typeof node.$ref === 'string') {
    const target = pointerTarget(reading.root, node.$ref);
    if (!isRecord(target)) {
      return { kind: 'free', description };
    }
    // A schema that refers to itself would read forever.
    const shape = refs.has(node.$ref)
      ? cut(target, undefined, 'input')
      : readShape(target, reading, new Set(refs).add(node.$ref), depth);
    return described(shape, description);
  }
  const branch = soleBranch(node);
  if (branch !== undefined) {
    return described(readShape(branch, reading, refs, depth), description);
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
    if (!isRecord(node.items)) {
      return free(node, description);
    }
    if (depth >= reading.levels) {
      return pastLevels(node, description, reading);
    }
    return {
      kind: 'array',
      items: readShape(node.items, reading, refs, depth + 1),
      description,
    };
  }
  if (
    (type === 'object' || type === undefined) &&
    isRecord(node.properties) &&
    Object.keys(node.properties).length > 0
  ) {
    if (depth >= reading.levels) {
      return pastLevels(node, description, reading);
    }
    const entries: [string, InputShape][] = [];
    for (const [key, property] of Object.entries(node.properties)) {
      // A read past its limit is dropped: it stops here.
      if (reading.read > reading.limit) {
        break;
      }
      entries.push([key, readShape(property, reading, refs, depth + 1)]);
    }
    const properties = Object.fromEntries(entries);
    const required = requiredOf(node, properties);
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

/** The object of a tool's input schema whose properties are the inputs. */
interface Arguments {
  root: unknown;
  node: Record<string, unknown>;
  // The references that lead from the root to node.
  refs: ReadonlySet<string>;
  description?: string;
}

/**
 * The object whose properties are the inputs of schema: the schema itself,
 * or the one that its references and sole branches lead to, with the
 * description nearest the root; null for a schema that lists no input.
 */
function argumentsOf(schema: unknown): Arguments | null {
  const refs = new Set<string>();
  let node = schema;
  let description: string | undefined;
  while (isRecord(node)) {
    if (!description && typeof node.description === 'string') {
      description = node.description;
    }
    if (typeof node.$ref === 'string') {
      const target = pointerTarget(schema, node.$ref);
      // A reference to itself, or to no schema, names no input.
      if (refs.has(node.$ref) || !isRecord(target)) {
        return null;
      }
      refs.add(node.$ref);
      node = target;
      continue;
    }
    const branch = soleBranch(node);
    if (branch === undefined) {
      break;
    }
    node = branch;
  }
  if (!isRecord(node)) {
    return null;
  }
  const object = node;
  if (
    COMBINATORS.some((key) => object[key] !== undefined) ||
    object.not ||
    object.if ||
    Array.isArray(object.enum)
  ) {
    return null;
  }
  const type = soleType(object.type);
  return (type === 'object' || type === undefined) &&
    isRecord(object.properties) &&
    Object.keys(object.properties).length > 0
    ? { root: schema, node: object, refs, description }
    : null;
}

/** How the form shows an input while the reader chooses its levels. */
interface Fit {
  levels: number;
  // The schemas read at each level, from the first.
  sizes: number[];
  // Whether another level would show more of the input.
  growing: boolean;
  // Whether the input was cut past its own bound, or for the others.
  own: boolean;
  others: boolean;
}

/**
 * The shapes of the inputs of a tool, each read as deep as the bounds let
 * it. Every input shows one level. Then each input whose values the levels
 * cut shows a level more, all inputs at one level before any at the next,
 * while its own schema reads at most MAX_SHAPES and the reader at most
 * MAX_READS. Last, while the inputs together read more than MAX_SHAPES,
 * the largest one, the latest of equals, shows a level less. So one large
 * input costs only itself, and an input cut for the others says so.
 */
function readInputs(inputs: readonly unknown[], args: Arguments): InputShape[] {
  const read = (
    input: unknown,
    levels: number,
    limit: number,
    why: TooLarge = 'input'
  ) => {
    const reading: Reading = {
      root: args.root,
      levels,
      limit,
      cut: why,
      read: 0,
      deeper: false,
    };
    return { shape: readShape(input, reading, args.refs, 1), reading };
  };
  let reads = MAX_READS;
  // One level reads each input once, with its references: it needs no
  // limit.
  const fits: Fit[] = inputs.map((input) => {
    const { reading } = read(input, 1, Number.POSITIVE_INFINITY);
    reads -= reading.read;
    return {
      levels: 1,
      sizes: [reading.read],
      growing: reading.deeper,
      own: false,
      others: false,
    };
  });
  for (let levels = 2; levels <= MAX_LEVELS; levels++) {
    fits.forEach((fit, index) => {
      if (!fit.growing) {
        return;
      }
      const limit = Math.min(MAX_SHAPES, Math.max(reads, 0));
      const { reading } = read(inputs[index], levels, limit);
      reads -= reading.read;
      if (reading.read > limit) {
        fit.growing = false;
        fit.own = limit === MAX_SHAPES;
        fit.others = !fit.own;
      } else {
        fit.levels = levels;
        fit.sizes.push(reading.read);
        fit.growing = reading.deeper;
      }
    });
  }
  const size = (fit: Fit) => fit.sizes[fit.levels - 1]!;
  let total = fits.reduce((sum, fit) => sum + size(fit), 0);
  while (total > MAX_SHAPES) {
    let largest: Fit | undefined;
    for (const fit of fits) {
      if (fit.levels > 1 && (!largest || size(fit) >= size(largest))) {
        largest = fit;
      }
    }
    if (!largest) {
      break;
    }
    total -= size(largest);
    largest.levels--;
    largest.others = true;
    total += size(largest);
  }
  return fits.map(
    (fit, index) =>
      read(
        inputs[index],
        fit.levels,
        Number.POSITIVE_INFINITY,
        fit.others && !fit.own ? 'tool' : 'input'
      ).shape
  );
}

/**
 * The object of a tool's input schema that the form edits, or null when the
 * schema lists no input. Local `$ref`s are read in place; a schema of
 * another dialect, such as MCP's default draft 2020-12, is read for the
 * keywords that draft-07 shares with it. Each input shows as many levels of
 * objects and arrays as fit in its bounds (`readInputs`), and the objects
 * and arrays past them as cut free values, so a schema from a server cannot
 * stall the editor; other values keep their kinds at every level.
 */
export function readToolInput(inputSchema: unknown): ObjectShape | null {
  const args = argumentsOf(inputSchema);
  if (!args) {
    return null;
  }
  const { node } = args;
  const entries = Object.entries(node.properties as Record<string, unknown>);
  const others = node.additionalProperties;
  const shapes = readInputs(
    [
      ...entries.map(([, schema]) => schema),
      ...(isRecord(others) ? [others] : []),
    ],
    args
  );
  const properties = Object.fromEntries(
    entries.map(([key], index) => [key, shapes[index]!])
  );
  // A schema without additionalProperties allows any other key.
  const extra =
    others === false
      ? null
      : isRecord(others)
        ? shapes[entries.length]!
        : ({ kind: 'free' } as const);
  return {
    kind: 'object',
    properties,
    required: requiredOf(node, properties),
    extra,
    description: args.description,
  };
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

// The field that edits a value as text or JSON.
const JSON_VALUE_FIELD = 'JsonValue';

/** Whether the field of uiSchema edits its value as text or JSON. */
export function editsAsJson(uiSchema: UiSchema | undefined): boolean {
  return uiSchema?.['ui:field'] === JSON_VALUE_FIELD;
}

function freeForm(
  types: JsonType[] | undefined,
  description: string | undefined,
  tooLarge?: TooLarge
): ValueForm {
  return {
    schema: { description },
    uiSchema: {
      'ui:field': JSON_VALUE_FIELD,
      'ui:options': {
        [JSON_TYPES_OPTION]: types,
        [TOO_LARGE_OPTION]: tooLarge,
      },
    },
  };
}

// A reference resolves to text when the step runs, which an input of
// another type receives as it is.
const VALUE_OR_REFERENCE: UiSchema = {
  'ui:field': 'ValueOrReference',
  'ui:options': { [REFERENCE_AS_TEXT_OPTION]: true },
};

/**
 * The form of a value of shape. One that does not fit the shape, or that
 * asJson keeps as the user wrote it, takes text or JSON.
 */
function shapeForm(
  name: string,
  shape: InputShape,
  value: unknown,
  asJson = false
): ValueForm {
  const { description } = shape;
  if (shape.kind !== 'free' && (asJson || !fits(shape, value))) {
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
      return freeForm(shape.types, description, shape.cut);
  }
}

/**
 * The rjsf form of an object of a tool's input that holds value: a field
 * for each property that the form can set, labelled with its key. A
 * property whose value does not fit its shape takes a free value, as does
 * a schema that the form cannot show as fields, and so do the properties
 * that asJson names. Defaults and formats are left out: the form writes
 * only what the user enters, and every field takes a reference.
 */
export function objectForm(
  shape: ObjectShape,
  value: Record<string, unknown>,
  asJson: ReadonlySet<string> = NO_KEYS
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
      hasOwn(value, key) ? value[key] : undefined,
      asJson.has(key)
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
