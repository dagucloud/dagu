// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { customizeValidator } from '@rjsf/validator-ajv8';
import type { JSONSchema } from '../contracts';
import { resolveSchemaRef, stepSchemaOf } from './actionRules';
import { getActionWithSchema } from './withSchema';

interface CompiledCheck {
  (data: unknown): boolean;
  errors?:
    | {
        instancePath: string;
        keyword?: string;
        message?: string;
        schemaPath?: string;
        params?: Record<string, unknown>;
      }[]
    | null;
}

interface AjvLike {
  compile(schema: object): CompiledCheck;
}

/** The checks of one DAG schema, and the validator that compiles them. */
interface SchemaChecks {
  ajv?: AjvLike;
  byShape: Map<string, CompiledCheck | null>;
}

// A validator keeps what it compiles for as long as it lives. Each DAG schema
// has its own, so that both go away with the schema.
const compiled = new WeakMap<JSONSchema, SchemaChecks>();

function checksOf(schema: JSONSchema): SchemaChecks {
  let checks = compiled.get(schema);
  if (!checks) {
    const { ajv } = customizeValidator() as unknown as { ajv?: AjvLike };
    checks = { ajv, byShape: new Map() };
    compiled.set(schema, checks);
  }
  return checks;
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

/** The `with` schema of a `run` step, or null when the schema has none. */
function runWithSchema(schema: JSONSchema): JSONSchema | null {
  const config = schema.definitions?.runWithConfig;
  return isRecord(config) ? resolveSchemaRef(schema, config) : null;
}

/**
 * A small schema for one step value: the step properties that the value
 * uses (the inlined action rules are slow to compile), with the flat
 * `with` schema of the step action or of `run`, and the step rule on
 * unknown keys.
 */
function lightStepSchema(
  schema: JSONSchema,
  keys: string[],
  action: string
): JSONSchema | null {
  const step = stepSchemaOf(schema);
  if (!step?.properties) {
    return null;
  }
  const properties: Record<string, JSONSchema> = {};
  for (const key of keys) {
    // A key such as `constructor` is not a step property.
    const property = Object.prototype.hasOwnProperty.call(step.properties, key)
      ? step.properties[key]
      : undefined;
    if (property) {
      properties[key] = property;
    }
  }
  const withSchema = action
    ? getActionWithSchema(schema, action, [])
    : keys.includes('run')
      ? runWithSchema(schema)
      : null;
  if (withSchema && properties.with) {
    properties.with = withSchema;
  }
  const light: JSONSchema = { type: 'object', properties };
  if (step.additionalProperties === false) {
    light.additionalProperties = false;
  }
  return light;
}

const DEFINITION_REF = '#/definitions/';
const STEP_DEFINITION = 'step';

/** True for an own key: a name such as `constructor` is no inherited member. */
function hasOwn(object: object | undefined, key: string): boolean {
  return (
    object !== undefined && Object.prototype.hasOwnProperty.call(object, key)
  );
}

/**
 * The definitions that a schema refers to, directly or through other
 * definitions. The validator walks every definition that it gets, and the
 * dereferenced DAG schema keeps few references: its recursive rules. A step
 * inside the step accepts any object: it has a check of its own, and the whole
 * step definition is very slow and large to compile.
 */
function referencedDefinitions(
  schema: JSONSchema,
  root: JSONSchema
): Record<string, JSONSchema> {
  const definitions: Record<string, JSONSchema> = {};
  const visited = new WeakSet<object>();
  const pending: unknown[] = [root];
  while (pending.length > 0) {
    const node = pending.pop();
    if (typeof node !== 'object' || node === null || visited.has(node)) {
      continue;
    }
    visited.add(node);
    const ref = (node as { $ref?: unknown }).$ref;
    if (typeof ref === 'string' && ref.startsWith(DEFINITION_REF)) {
      // A reference may point inside a definition, and escapes its name.
      const name = ref
        .slice(DEFINITION_REF.length)
        .split('/')[0]!
        .replace(/~1/g, '/')
        .replace(/~0/g, '~');
      const definition =
        name === STEP_DEFINITION
          ? { type: 'object' }
          : hasOwn(schema.definitions, name)
            ? schema.definitions?.[name]
            : undefined;
      if (definition && !hasOwn(definitions, name)) {
        definitions[name] = definition;
        pending.push(definition);
      }
    }
    for (const child of Object.values(node)) {
      pending.push(child);
    }
  }
  return definitions;
}

function compileStepCheck(
  schema: JSONSchema,
  value: Record<string, unknown>
): CompiledCheck | null {
  const keys = Object.keys(value).sort();
  const action = typeof value.action === 'string' ? value.action : '';
  const cacheKey = `${action}|${keys.join(',')}`;
  const { ajv, byShape } = checksOf(schema);
  if (byShape.has(cacheKey)) {
    return byShape.get(cacheKey) ?? null;
  }
  let check: CompiledCheck | null = null;
  const light = lightStepSchema(schema, keys, action);
  if (ajv && light) {
    try {
      check = ajv.compile({
        ...light,
        definitions: referencedDefinitions(schema, light),
      });
    } catch {
      check = null;
    }
  }
  byShape.set(cacheKey, check);
  return check;
}

/** Most messages that the panel shows for one check. */
export const MAX_SCHEMA_MESSAGES = 5;

/** One failed schema rule of a step value. */
export interface StepSchemaError {
  /** JSON pointer inside the step value (`/with`), empty for the step itself. */
  instancePath: string;
  /** The keyword of the rule that failed (`required`, `type`, `enum`...). */
  keyword: string;
  /** The message of the validator (`must be string`). */
  message: string;
  /** The key that is missing (`required`) or not allowed (`additionalProperties`). */
  property?: string;
  /** The values of the rule that failed, for `const` and `enum`. */
  allowedValues?: unknown[];
  /**
   * True when the rule is in a branch of `oneOf` or `anyOf`, or in the `then`
   * or `else` of a condition: another branch, or a change that turns the
   * condition, can allow other values, so the values above are not the only
   * ones. A rule behind a `$ref` counts too, since its place is unknown.
   */
  inChoice?: boolean;
}

// The schema path of a rule in a choice or a condition. A rule behind a
// `$ref` has the path of its definition, which hides where the `$ref` is.
const CHOICE_PATH =
  /^#\/definitions\/|\/(?:anyOf|oneOf)\/\d+(?:\/|$)|\/(?:then|else)(?:\/|$)/;

/** The steps of the `foreach` body of a step, each with its place in it. */
function bodySteps(value: Record<string, unknown>): [string, unknown][] {
  const steps = isRecord(value.foreach) ? value.foreach.steps : undefined;
  return Array.isArray(steps)
    ? steps.map((step, index) => [`/foreach/steps/${index}`, step])
    : [];
}

/**
 * Checks one step value like `checkStepSchema`, and gives every failed rule
 * with its path, with no limit on their number. The steps of a `foreach` body
 * are checked the same way. Gives none when the schema cannot compile.
 */
export function checkStepSchemaErrors(
  schema: JSONSchema,
  value: unknown
): StepSchemaError[] {
  if (!isRecord(value)) {
    return [];
  }
  return [
    ...ownErrors(schema, value),
    ...bodySteps(value).flatMap(([path, step]) =>
      checkStepSchemaErrors(schema, step).map((error) => ({
        ...error,
        instancePath: path + error.instancePath,
      }))
    ),
  ];
}

/** The failed rules of a step, without those of the steps in its body. */
function ownErrors(
  schema: JSONSchema,
  value: Record<string, unknown>
): StepSchemaError[] {
  const check = compileStepCheck(schema, value);
  if (!check || check(value)) {
    return [];
  }
  return (check.errors ?? []).map((error) => {
    const params = error.params ?? {};
    const property =
      typeof params.missingProperty === 'string'
        ? params.missingProperty
        : typeof params.additionalProperty === 'string'
          ? params.additionalProperty
          : undefined;
    const allowedValues =
      'allowedValue' in params
        ? [params.allowedValue]
        : Array.isArray(params.allowedValues)
          ? params.allowedValues
          : undefined;
    return {
      instancePath: error.instancePath,
      keyword: (error as { keyword?: string }).keyword ?? '',
      message: error.message ?? 'is not valid',
      ...(property !== undefined ? { property } : {}),
      ...(allowedValues !== undefined
        ? {
            allowedValues,
            inChoice: CHOICE_PATH.test(error.schemaPath ?? ''),
          }
        : {}),
    };
  });
}

/**
 * Checks one step value against `definitions.step` of the DAG schema and
 * gives short messages (`/with/url must be string`). The check uses the
 * properties of the step, the `with` schema of its action or of `run` and
 * the rule on unknown keys; the cross-field rules are left to the server
 * validation. Gives no message when the schema cannot compile.
 */
export function checkStepSchema(schema: JSONSchema, value: unknown): string[] {
  const messages = new Set<string>();
  for (const error of checkStepSchemaErrors(schema, value)) {
    const where = error.instancePath || '/';
    const extra =
      error.keyword === 'additionalProperties' ? error.property : undefined;
    messages.add(
      `${where} ${error.message}${typeof extra === 'string' ? `: ${extra}` : ''}`
    );
    if (messages.size >= MAX_SCHEMA_MESSAGES) {
      break;
    }
  }
  return [...messages];
}
