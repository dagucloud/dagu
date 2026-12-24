// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { applyCalendarNameExamples } from '@/lib/calendarNameExamples';
import { dereferenceSchema, type JSONSchema } from '@/lib/schema-utils';
import { parseAllDocuments } from 'yaml';
import type { components } from '../../../../api/v1/schema';
import {
  applyConnectionCompletion,
  type EditorConnectionHint,
} from './connectionSchema';

export interface EditorLegacyDefinitionHint {
  name: string;
  targetType: string;
  description?: string;
  inputSchema: JSONSchema;
  outputSchema?: JSONSchema;
}

export interface EditorCustomActionHint {
  name: string;
  description?: string;
  inputSchema: JSONSchema;
  outputSchema?: JSONSchema;
}

export interface ExtractCustomDefinitionHintsResult {
  ok: boolean;
  legacyDefinitions: EditorLegacyDefinitionHint[];
  actions: EditorCustomActionHint[];
  /** Names of the custom harnesses that the document defines, sorted. */
  harnesses: string[];
}

const legacyDefinitionNamePattern = /^[A-Za-z][A-Za-z0-9_-]*$/;
const customActionNamePattern =
  /^[A-Za-z][A-Za-z0-9_-]*(\.[A-Za-z][A-Za-z0-9_-]*)*$/;
const localLegacyDefinitionSchemaDefinitionsKey =
  'legacyDefinitionInputSchemas';
const localCustomActionSchemaDefinitionsKey = 'customActionInputSchemas';
const harnessProviderDefinitionKey = 'harnessProvider';

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function cloneJson<T>(value: T): T {
  return JSON.parse(JSON.stringify(value)) as T;
}

function escapeJsonPointerSegment(segment: string): string {
  return segment.replace(/~/g, '~0').replace(/\//g, '~1');
}

function rewriteInternalRefs(value: unknown, basePointer: string): unknown {
  if (Array.isArray(value)) {
    return value.map((item) => rewriteInternalRefs(item, basePointer));
  }
  if (!isRecord(value)) {
    return value;
  }

  const rewritten: Record<string, unknown> = {};
  for (const [key, item] of Object.entries(value)) {
    if (key === '$ref' && typeof item === 'string') {
      if (item === '#') {
        rewritten[key] = `#${basePointer}`;
      } else if (item.startsWith('#/')) {
        rewritten[key] = `#${basePointer}${item.slice(1)}`;
      } else {
        rewritten[key] = item;
      }
      continue;
    }
    rewritten[key] = rewriteInternalRefs(item, basePointer);
  }

  return rewritten;
}

function appendUniqueAllOf(
  existing: JSONSchema[] | undefined,
  additions: JSONSchema[]
): JSONSchema[] {
  const result = [...(existing ?? [])];
  const seen = new Set(result.map((item) => JSON.stringify(item)));

  for (const addition of additions) {
    const key = JSON.stringify(addition);
    if (seen.has(key)) {
      continue;
    }
    result.push(cloneJson(addition));
    seen.add(key);
  }

  return result;
}

function legacyDefinitionHintKey(hint: EditorLegacyDefinitionHint): string {
  return JSON.stringify({
    description: hint.description ?? '',
    inputSchema: hint.inputSchema,
    name: hint.name,
    outputSchema: hint.outputSchema ?? {},
    targetType: hint.targetType,
  });
}

function customActionHintKey(hint: EditorCustomActionHint): string {
  return JSON.stringify({
    description: hint.description ?? '',
    inputSchema: hint.inputSchema,
    name: hint.name,
    outputSchema: hint.outputSchema ?? {},
  });
}

function isEnumBranchForNames(schema: JSONSchema, names: string[]): boolean {
  if (!Array.isArray(schema.enum)) {
    return false;
  }

  if (schema.enum.length !== names.length) {
    return false;
  }

  return names.every((name, index) => schema.enum?.[index] === name);
}

function buildLegacyDefinitionEnumBranch(
  legacyTypeNames: string[],
  legacyTypeDescriptions: string[]
): JSONSchema {
  return {
    type: 'string',
    enum: legacyTypeNames,
    enumDescriptions: legacyTypeDescriptions,
    description:
      'Deprecated legacy execution definition declared in step_types or inherited from base config.',
  };
}

function buildCustomActionEnumBranch(
  customActionNames: string[],
  customActionDescriptions: string[]
): JSONSchema {
  return {
    type: 'string',
    enum: customActionNames,
    enumDescriptions: customActionDescriptions,
    description:
      'Custom action declared in actions or inherited from base config.',
  };
}

/**
 * Adds the custom harnesses of the document to the names that the harness
 * provider fields suggest, after the built-in providers. A dereferenced
 * schema holds a copy of the provider definition at each field.
 */
function augmentHarnessProviderSchema(schema: JSONSchema, harnesses: string[]) {
  const definition = schema.definitions?.[harnessProviderDefinitionKey];
  if (!isRecord(definition) || !Array.isArray(definition.anyOf)) {
    return;
  }
  const listed = new Set(
    definition.anyOf.flatMap((entry) =>
      isRecord(entry) && Array.isArray(entry.enum) ? entry.enum : []
    )
  );
  const names = harnesses.filter((name) => !listed.has(name));
  if (names.length === 0) {
    return;
  }
  const branchCount = definition.anyOf.length;
  const definitionText = JSON.stringify(definition);
  // The schema shares an object at each of its uses: each is seen once.
  const seen = new WeakSet<object>();
  const visit = (node: unknown) => {
    if (typeof node !== 'object' || node === null || seen.has(node)) {
      return;
    }
    seen.add(node);
    if (Array.isArray(node)) {
      node.forEach(visit);
      return;
    }
    if (!isRecord(node)) {
      return;
    }
    const branches = node.anyOf;
    if (
      Array.isArray(branches) &&
      branches.length === branchCount &&
      JSON.stringify(node) === definitionText
    ) {
      node.anyOf = [
        branches[0],
        {
          type: 'string',
          enum: names,
          description: 'Custom harness declared in harnesses.',
        },
        ...branches.slice(1),
      ];
      return;
    }
    Object.values(node).forEach(visit);
  };
  visit(schema);
}

/**
 * Gives the schema with the custom harnesses of the document among the
 * names that the harness provider fields suggest, or the same schema when
 * there are none.
 */
export function withLocalHarnesses(
  schema: JSONSchema,
  harnesses: string[]
): JSONSchema {
  if (harnesses.length === 0) {
    return schema;
  }
  const augmented = structuredClone(schema);
  augmentHarnessProviderSchema(augmented, harnesses);
  return augmented;
}

function augmentExecutorTypeSchema(
  schema: JSONSchema,
  legacyTypeNames: string[],
  legacyTypeDescriptions: string[]
) {
  if (!Array.isArray(schema.anyOf)) {
    return;
  }

  const legacyTypeBranch = buildLegacyDefinitionEnumBranch(
    legacyTypeNames,
    legacyTypeDescriptions
  );
  const anyOfWithoutLegacyBranch = schema.anyOf.filter(
    (entry) =>
      !isRecord(entry) ||
      !isEnumBranchForNames(entry as JSONSchema, legacyTypeNames)
  );

  schema.anyOf = [
    ...(anyOfWithoutLegacyBranch.slice(0, 1) as JSONSchema[]),
    legacyTypeBranch,
    ...(anyOfWithoutLegacyBranch.slice(1) as JSONSchema[]),
  ];
}

function augmentActionNameSchema(
  schema: JSONSchema,
  customActionNames: string[],
  customActionDescriptions: string[]
) {
  if (!Array.isArray(schema.anyOf)) {
    return;
  }

  const customActionBranch = buildCustomActionEnumBranch(
    customActionNames,
    customActionDescriptions
  );
  const anyOfWithoutCustomBranch = schema.anyOf.filter(
    (entry) =>
      !isRecord(entry) ||
      !isEnumBranchForNames(entry as JSONSchema, customActionNames)
  );

  schema.anyOf = [
    ...(anyOfWithoutCustomBranch.slice(0, 1) as JSONSchema[]),
    customActionBranch,
    ...(anyOfWithoutCustomBranch.slice(1) as JSONSchema[]),
  ];
}

function isStepLikeSchema(schema: JSONSchema): boolean {
  const properties = schema.properties;
  return (
    schema.type === 'object' &&
    !!properties &&
    (isRecord(properties.type) || isRecord(properties.action)) &&
    (isRecord(properties.with) || isRecord(properties.config))
  );
}

function hasStepSpecificProperties(schema: JSONSchema): boolean {
  const properties = schema.properties;
  if (!properties) {
    return false;
  }

  return (
    'name' in properties ||
    'command' in properties ||
    'run' in properties ||
    'script' in properties ||
    'depends' in properties ||
    'working_dir' in properties ||
    'parallel' in properties ||
    'call' in properties
  );
}

function isStepSchemaCandidate(schema: JSONSchema): boolean {
  if (!isStepLikeSchema(schema)) {
    return false;
  }
  if (!hasStepSpecificProperties(schema)) {
    return false;
  }

  const typeSchema = schema.properties?.type;
  const actionSchema = schema.properties?.action;
  if (!isRecord(typeSchema) && !isRecord(actionSchema)) {
    return false;
  }

  const hasCustomizableTypeSchema =
    isRecord(typeSchema) &&
    (typeSchema.$ref === '#/definitions/executorType' ||
      Array.isArray(typeSchema.anyOf) ||
      Array.isArray(typeSchema.oneOf));
  const hasCustomizableActionSchema =
    isRecord(actionSchema) &&
    (actionSchema.$ref === '#/definitions/actionName' ||
      Array.isArray(actionSchema.anyOf) ||
      Array.isArray(actionSchema.oneOf));

  return hasCustomizableTypeSchema || hasCustomizableActionSchema;
}

function parseLocalLegacyDefinitionHints(
  document: Record<string, unknown>
): EditorLegacyDefinitionHint[] {
  const legacyDefinitionsValue = document.step_types;
  if (!isRecord(legacyDefinitionsValue)) {
    return [];
  }

  const legacyDefinitions: EditorLegacyDefinitionHint[] = [];
  for (const [rawName, rawDef] of Object.entries(legacyDefinitionsValue)) {
    if (!isRecord(rawDef)) {
      continue;
    }

    const name = rawName.trim();
    const targetType =
      typeof rawDef.type === 'string' ? rawDef.type.trim() : '';
    const description =
      typeof rawDef.description === 'string'
        ? rawDef.description.trim() || undefined
        : undefined;

    if (!legacyDefinitionNamePattern.test(name) || !targetType) {
      continue;
    }
    if (!isRecord(rawDef.input_schema)) {
      continue;
    }

    legacyDefinitions.push({
      name,
      targetType,
      description,
      inputSchema: cloneJson(rawDef.input_schema as JSONSchema),
      outputSchema: isRecord(rawDef.output_schema)
        ? cloneJson(rawDef.output_schema as JSONSchema)
        : undefined,
    });
  }

  return legacyDefinitions;
}

function parseLocalCustomActionHints(
  document: Record<string, unknown>
): EditorCustomActionHint[] {
  const actionsValue = document.actions;
  if (!isRecord(actionsValue)) {
    return [];
  }

  const actions: EditorCustomActionHint[] = [];
  for (const [rawName, rawDef] of Object.entries(actionsValue)) {
    if (!isRecord(rawDef)) {
      continue;
    }

    const name = rawName.trim();
    const description =
      typeof rawDef.description === 'string'
        ? rawDef.description.trim() || undefined
        : undefined;

    if (!customActionNamePattern.test(name)) {
      continue;
    }
    if (!isRecord(rawDef.input_schema)) {
      continue;
    }

    actions.push({
      name,
      description,
      inputSchema: cloneJson(rawDef.input_schema as JSONSchema),
      outputSchema: isRecord(rawDef.output_schema)
        ? cloneJson(rawDef.output_schema as JSONSchema)
        : undefined,
    });
  }

  return actions;
}

function sortCustomHintsByName<T extends { name: string }>(hints: T[]): T[] {
  return Array.from(hints).sort((left, right) =>
    left.name.localeCompare(right.name)
  );
}

function augmentStepSchema(
  stepSchema: JSONSchema,
  legacyDefinitionRules: JSONSchema[],
  legacyTypeNames: string[],
  legacyTypeDescriptions: string[],
  customActionRules: JSONSchema[],
  customActionNames: string[],
  customActionDescriptions: string[]
) {
  stepSchema.allOf = appendUniqueAllOf(stepSchema.allOf, [
    ...legacyDefinitionRules,
    ...customActionRules,
  ]);
  suppressConditionalPropertySuggestions(stepSchema);

  const typeSchema = stepSchema.properties?.type;
  if (legacyTypeNames.length > 0 && isRecord(typeSchema)) {
    const clonedTypeSchema = cloneJson(typeSchema as JSONSchema);
    stepSchema.properties = {
      ...stepSchema.properties,
      type: clonedTypeSchema,
    };
    augmentExecutorTypeSchema(
      clonedTypeSchema,
      legacyTypeNames,
      legacyTypeDescriptions
    );
  }

  const actionSchema = stepSchema.properties?.action;
  if (customActionNames.length > 0 && isRecord(actionSchema)) {
    const clonedActionSchema = cloneJson(actionSchema as JSONSchema);
    stepSchema.properties = {
      ...stepSchema.properties,
      action: clonedActionSchema,
    };
    augmentActionNameSchema(
      clonedActionSchema,
      customActionNames,
      customActionDescriptions
    );
  }
}

function markPropertiesAsDoNotSuggest(schema: JSONSchema | undefined) {
  if (!isRecord(schema?.properties)) {
    return;
  }

  for (const [propertyName, propertySchema] of Object.entries(
    schema.properties
  )) {
    if (!isRecord(propertySchema)) {
      continue;
    }

    schema.properties[propertyName] = {
      ...(propertySchema as JSONSchema),
      doNotSuggest: true,
    };
  }
}

function suppressConditionalPropertySuggestions(stepSchema: JSONSchema) {
  if (!Array.isArray(stepSchema.allOf)) {
    return;
  }

  for (const rule of stepSchema.allOf) {
    if (!isRecord(rule)) {
      continue;
    }

    markPropertiesAsDoNotSuggest(rule.if as JSONSchema | undefined);
    markPropertiesAsDoNotSuggest(rule.then as JSONSchema | undefined);
  }
}

/**
 * The step schemas of a schema, each one once: a dereferenced schema shares
 * one object at every use of a definition.
 */
function collectStepSchemas(schema: JSONSchema): JSONSchema[] {
  const steps: JSONSchema[] = [];
  const seen = new WeakSet<object>();
  const visit = (node: unknown) => {
    if (typeof node !== 'object' || node === null || seen.has(node)) {
      return;
    }
    seen.add(node);
    if (Array.isArray(node)) {
      node.forEach(visit);
      return;
    }
    if (!isRecord(node)) {
      return;
    }
    const candidate = node as JSONSchema;
    if (
      candidate.$ref === '#/definitions/step' ||
      isStepSchemaCandidate(candidate)
    ) {
      steps.push(candidate);
    }
    Object.values(node).forEach(visit);
  };
  visit(schema);
  return steps;
}

export function toInheritedLegacyDefinitionHints(
  editorHints?: components['schemas']['DAGEditorHints']
): EditorLegacyDefinitionHint[] {
  const legacyDefinitions: EditorLegacyDefinitionHint[] = [];

  for (const hint of editorHints?.inheritedLegacyDefinitions ?? []) {
    if (!hint?.name || !hint?.targetType || !isRecord(hint.inputSchema)) {
      continue;
    }

    const name = hint.name.trim();
    if (!legacyDefinitionNamePattern.test(name)) {
      continue;
    }

    legacyDefinitions.push({
      name,
      targetType: hint.targetType.trim(),
      description: hint.description?.trim() || undefined,
      inputSchema: cloneJson(hint.inputSchema as JSONSchema),
      outputSchema: isRecord(hint.outputSchema)
        ? cloneJson(hint.outputSchema as JSONSchema)
        : undefined,
    });
  }

  return legacyDefinitions;
}

export function toInheritedCustomActionHints(
  editorHints?: components['schemas']['DAGEditorHints']
): EditorCustomActionHint[] {
  const actions: EditorCustomActionHint[] = [];

  for (const hint of editorHints?.inheritedCustomActions ?? []) {
    if (!hint?.name || !isRecord(hint.inputSchema)) {
      continue;
    }

    const name = hint.name.trim();
    if (!customActionNamePattern.test(name)) {
      continue;
    }

    actions.push({
      name,
      description: hint.description?.trim() || undefined,
      inputSchema: cloneJson(hint.inputSchema as JSONSchema),
      outputSchema: isRecord(hint.outputSchema)
        ? cloneJson(hint.outputSchema as JSONSchema)
        : undefined,
    });
  }

  return actions;
}

function parseLocalHarnessNames(document: Record<string, unknown>): string[] {
  const harnesses = document.harnesses;
  if (!isRecord(harnesses)) {
    return [];
  }
  // A null entry removes an inherited harness: it names none.
  return Object.entries(harnesses)
    .filter(([, definition]) => isRecord(definition))
    .map(([name]) => name.trim())
    .filter((name) => name !== '')
    .sort();
}

export function extractLocalCustomDefinitionHints(
  yamlContent: string
): ExtractCustomDefinitionHintsResult {
  if (!yamlContent.trim()) {
    return { ok: true, legacyDefinitions: [], actions: [], harnesses: [] };
  }

  // The DAG is the first document of the file; local sub-DAGs can follow.
  let document: unknown;
  try {
    const first = parseAllDocuments(yamlContent)[0];
    if (first && first.errors.length > 0) {
      return { ok: false, legacyDefinitions: [], actions: [], harnesses: [] };
    }
    document = first?.toJS();
  } catch {
    return { ok: false, legacyDefinitions: [], actions: [], harnesses: [] };
  }

  if (!isRecord(document)) {
    return { ok: true, legacyDefinitions: [], actions: [], harnesses: [] };
  }

  return {
    ok: true,
    legacyDefinitions: parseLocalLegacyDefinitionHints(document),
    actions: parseLocalCustomActionHints(document),
    harnesses: parseLocalHarnessNames(document),
  };
}

export function mergeLegacyDefinitionHints(
  inherited: EditorLegacyDefinitionHint[],
  local: EditorLegacyDefinitionHint[]
): EditorLegacyDefinitionHint[] {
  const merged = new Map<string, EditorLegacyDefinitionHint>();

  for (const hint of inherited) {
    merged.set(hint.name.trim(), hint);
  }
  for (const hint of local) {
    merged.set(hint.name.trim(), hint);
  }

  return sortCustomHintsByName(Array.from(merged.values()));
}

export function mergeCustomActionHints(
  inherited: EditorCustomActionHint[],
  local: EditorCustomActionHint[]
): EditorCustomActionHint[] {
  const merged = new Map<string, EditorCustomActionHint>();

  for (const hint of inherited) {
    merged.set(hint.name.trim(), hint);
  }
  for (const hint of local) {
    merged.set(hint.name.trim(), hint);
  }

  return sortCustomHintsByName(Array.from(merged.values()));
}

export function legacyDefinitionHintsEqual(
  left: EditorLegacyDefinitionHint[],
  right: EditorLegacyDefinitionHint[]
): boolean {
  if (left.length !== right.length) {
    return false;
  }

  for (let index = 0; index < left.length; index += 1) {
    const leftHint = left[index];
    const rightHint = right[index];
    if (!leftHint || !rightHint) {
      return false;
    }
    if (
      legacyDefinitionHintKey(leftHint) !== legacyDefinitionHintKey(rightHint)
    ) {
      return false;
    }
  }

  return true;
}

export function customActionHintsEqual(
  left: EditorCustomActionHint[],
  right: EditorCustomActionHint[]
): boolean {
  if (left.length !== right.length) {
    return false;
  }

  for (let index = 0; index < left.length; index += 1) {
    const leftHint = left[index];
    const rightHint = right[index];
    if (!leftHint || !rightHint) {
      return false;
    }
    if (customActionHintKey(leftHint) !== customActionHintKey(rightHint)) {
      return false;
    }
  }

  return true;
}

export function harnessNamesEqual(left: string[], right: string[]): boolean {
  return (
    left.length === right.length &&
    left.every((name, index) => name === right[index])
  );
}

/** The schemas built from each base schema, by their inputs, oldest first. */
const builtSchemas = new WeakMap<JSONSchema, Map<string, JSONSchema>>();
const BUILT_SCHEMAS_KEPT = 8;

/**
 * The schema of the editor: the base schema with the legacy definitions, the
 * custom actions, the harnesses and the calendar names of the document, and
 * the connections of its workspace. The base schema is a dereferenced one. The
 * same inputs give the same schema object, which the caller must not change.
 */
export function buildAugmentedDAGSchema(
  baseSchema: JSONSchema,
  legacyDefinitions: EditorLegacyDefinitionHint[],
  actions: EditorCustomActionHint[] = [],
  harnesses: string[] = [],
  calendarNames: string[] = [],
  connections: EditorConnectionHint[] = []
): JSONSchema {
  const key = JSON.stringify([
    legacyDefinitions,
    actions,
    harnesses,
    calendarNames,
    connections,
  ]);
  let built = builtSchemas.get(baseSchema);
  if (!built) {
    built = new Map();
    builtSchemas.set(baseSchema, built);
  }
  const cached = built.get(key);
  if (cached) {
    built.delete(key);
    built.set(key, cached);
    return cached;
  }
  const schema = buildSchema(
    baseSchema,
    legacyDefinitions,
    actions,
    harnesses,
    calendarNames,
    connections
  );
  built.set(key, schema);
  if (built.size > BUILT_SCHEMAS_KEPT) {
    built.delete(built.keys().next().value!);
  }
  return schema;
}

function buildSchema(
  baseSchema: JSONSchema,
  legacyDefinitions: EditorLegacyDefinitionHint[],
  actions: EditorCustomActionHint[],
  harnesses: string[],
  calendarNames: string[],
  connections: EditorConnectionHint[]
): JSONSchema {
  // A structured copy keeps the objects that the base shares: a JSON copy
  // would expand each use of a definition into its own copy.
  const augmented = structuredClone(baseSchema);
  augmentHarnessProviderSchema(augmented, harnesses);
  const definitions = augmented.definitions;

  if (calendarNames.length > 0) {
    applyCalendarNameExamples(augmented, [
      ...new Set([...calendarNames, 'none']),
    ]);
  }
  applyConnectionCompletion(augmented, connections);

  if (legacyDefinitions.length === 0 && actions.length === 0) {
    for (const schema of collectStepSchemas(augmented)) {
      if (isStepLikeSchema(schema)) {
        suppressConditionalPropertySuggestions(schema);
      }
    }

    return augmented;
  }

  if (!definitions) {
    return augmented;
  }

  const legacyDefinitionDefinitions: Record<string, JSONSchema> = {};
  const legacyDefinitionRules: JSONSchema[] = [];
  const legacyTypeNames: string[] = [];
  const legacyTypeDescriptions: string[] = [];
  const customActionDefinitions: Record<string, JSONSchema> = {};
  const customActionRules: JSONSchema[] = [];
  const customActionNames: string[] = [];
  const customActionDescriptions: string[] = [];

  for (const legacyDefinition of legacyDefinitions) {
    const escapedName = escapeJsonPointerSegment(legacyDefinition.name);
    const definitionPointer = `/definitions/${localLegacyDefinitionSchemaDefinitionsKey}/definitions/${escapedName}`;
    legacyDefinitionDefinitions[legacyDefinition.name] = rewriteInternalRefs(
      cloneJson(legacyDefinition.inputSchema),
      definitionPointer
    ) as JSONSchema;

    legacyDefinitionRules.push({
      if: {
        properties: { type: { const: legacyDefinition.name } },
        required: ['type'],
      },
      then: {
        properties: {
          with: {
            $ref: `#${definitionPointer}`,
          },
          config: {
            $ref: `#${definitionPointer}`,
            deprecated: true,
            doNotSuggest: true,
          },
        },
      },
    });

    legacyTypeNames.push(legacyDefinition.name);
    legacyTypeDescriptions.push(
      legacyDefinition.description ||
        `Deprecated legacy execution definition expanding to ${legacyDefinition.targetType}.`
    );
  }

  for (const action of actions) {
    const escapedName = escapeJsonPointerSegment(action.name);
    const definitionPointer = `/definitions/${localCustomActionSchemaDefinitionsKey}/definitions/${escapedName}`;
    customActionDefinitions[action.name] = rewriteInternalRefs(
      cloneJson(action.inputSchema),
      definitionPointer
    ) as JSONSchema;

    customActionRules.push({
      if: {
        properties: { action: { const: action.name } },
        required: ['action'],
      },
      then: {
        properties: {
          with: {
            $ref: `#${definitionPointer}`,
          },
        },
      },
    });

    customActionNames.push(action.name);
    customActionDescriptions.push(action.description || 'Custom action.');
  }

  // Only the parts that the document adds have references to resolve. The base
  // is dereferenced already: to walk it again would copy each object that it
  // shares at every use.
  const added = dereferenceSchema({
    definitions: {
      ...(legacyDefinitions.length > 0 && {
        [localLegacyDefinitionSchemaDefinitionsKey]: {
          definitions: legacyDefinitionDefinitions,
        },
      }),
      ...(actions.length > 0 && {
        [localCustomActionSchemaDefinitionsKey]: {
          definitions: customActionDefinitions,
        },
      }),
    },
    properties: {
      legacy: { allOf: legacyDefinitionRules },
      actions: { allOf: customActionRules },
    },
  });
  Object.assign(definitions, added.definitions);
  const resolvedLegacyDefinitionRules = added.properties?.legacy?.allOf ?? [];
  const resolvedCustomActionRules = added.properties?.actions?.allOf ?? [];

  for (const schema of collectStepSchemas(augmented)) {
    if (!isStepLikeSchema(schema)) {
      continue;
    }
    augmentStepSchema(
      schema,
      resolvedLegacyDefinitionRules,
      legacyTypeNames,
      legacyTypeDescriptions,
      resolvedCustomActionRules,
      customActionNames,
      customActionDescriptions
    );
  }

  return augmented;
}
