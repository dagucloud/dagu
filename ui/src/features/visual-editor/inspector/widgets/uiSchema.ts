// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { RJSFSchema, UiSchema } from '@rjsf/utils';
import {
  CONNECTION_PROPERTY,
  connectionFieldUse,
} from '@/features/dags/components/dag-editor/connectionSchema';
import type { JSONSchema } from '../../contracts';
import { connectionUiSchema } from './ConnectionField';
import { mcpCallUiSchema } from './mcpCall';
import {
  EFFORT_PROPERTY,
  isModelAction,
  MODEL_ACTION_OPTION,
  MODEL_PROPERTY,
  PLAIN_OPTION,
  PROVIDER_PROPERTY,
  type ModelAction,
} from './modelStep';
import { isStringOrMap } from './StringOrMap';
import { scalarUnionKind, suggestedValues } from './ValueOrReference';

const LONG_TEXT_NAMES = new Set([
  'body',
  'content',
  'prompt',
  'query',
  'script',
  'sql',
  'template',
]);
const LONG_TEXT_DESCRIPTION = /multi-?line|request body|script|template/i;

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

/** True for an object whose values are strings, such as HTTP headers. */
export function isStringMap(schema: JSONSchema): boolean {
  return (
    (schema.type === 'object' || schema.type === undefined) &&
    !schema.properties &&
    isRecord(schema.additionalProperties) &&
    schema.additionalProperties.type === 'string'
  );
}

function hasNoShape(schema: JSONSchema): boolean {
  return (
    schema.type === undefined &&
    !schema.properties &&
    !schema.enum &&
    !schema.oneOf &&
    !schema.anyOf &&
    !schema.allOf &&
    schema.const === undefined &&
    !schema.items &&
    !schema.additionalProperties
  );
}

/** Whether a string field takes long text, by its name or description. */
export function isLongText(name: string, schema: JSONSchema): boolean {
  if (schema.type !== 'string' || schema.enum) {
    return false;
  }
  return (
    LONG_TEXT_NAMES.has(name) ||
    LONG_TEXT_DESCRIPTION.test(
      typeof schema.description === 'string' ? schema.description : ''
    )
  );
}

function propertyUiSchema(
  name: string,
  schema: JSONSchema,
  connectionPattern: string | undefined
): UiSchema | undefined {
  if (isStringMap(schema)) {
    return { 'ui:field': 'KeyValue' };
  }
  if (isStringOrMap(schema as RJSFSchema)) {
    return {
      'ui:field': 'StringOrMap',
      'ui:fieldReplacesAnyOrOneOf': true,
    };
  }
  if (suggestedValues(schema as RJSFSchema)) {
    return {
      'ui:field': 'SuggestedText',
      'ui:fieldReplacesAnyOrOneOf': true,
    };
  }
  if (scalarUnionKind(schema as RJSFSchema)) {
    // Without the replace flag rjsf also renders its own oneOf selector.
    return {
      'ui:field': 'ValueOrReference',
      'ui:fieldReplacesAnyOrOneOf': true,
    };
  }
  if (hasNoShape(schema)) {
    return { 'ui:field': 'FreeValue' };
  }
  if (isLongText(name, schema)) {
    return { 'ui:widget': 'textarea' };
  }
  if (schema.type === 'object' && schema.properties) {
    const nested = buildUiSchema(schema, connectionPattern);
    return Object.keys(nested).length > 0 ? nested : undefined;
  }
  if (
    schema.type === 'array' &&
    isRecord(schema.items) &&
    (schema.items as JSONSchema).properties
  ) {
    const items = buildUiSchema(schema.items as JSONSchema, connectionPattern);
    return Object.keys(items).length > 0 ? { items } : undefined;
  }
  return undefined;
}

/** The fields of the Model section of each action, in their order. */
export const MODEL_SECTIONS: Record<ModelAction, readonly string[]> = {
  'chat.completion': [CONNECTION_PROPERTY, MODEL_PROPERTY, PROVIDER_PROPERTY],
  'agent.run': [
    PROVIDER_PROPERTY,
    CONNECTION_PROPERTY,
    MODEL_PROPERTY,
    EFFORT_PROPERTY,
  ],
  'harness.run': [
    PROVIDER_PROPERTY,
    CONNECTION_PROPERTY,
    MODEL_PROPERTY,
    EFFORT_PROPERTY,
  ],
};

const MODEL_TITLES: Record<string, string> = {
  [PROVIDER_PROPERTY]: 'Agent CLI',
  [CONNECTION_PROPERTY]: 'Connection',
  [MODEL_PROPERTY]: 'Model',
  [EFFORT_PROPERTY]: 'Effort',
};

const MODEL_FIELDS: Record<string, UiSchema> = {
  [CONNECTION_PROPERTY]: connectionUiSchema('model'),
  [MODEL_PROPERTY]: { 'ui:field': 'ModelName' },
  [EFFORT_PROPERTY]: { 'ui:field': 'Effort' },
};

/**
 * The uiSchema entries of the Model section of action (Spec 093 Step
 * Forms) over entries, the uiSchema of its config without the section: the
 * Agent CLI of a CLI step, then the connection, model, and effort fields,
 * together where the first of them stands. Each field keeps its entry in
 * entries for a step that takes no model connection.
 */
function modelSectionUiSchema(
  action: ModelAction,
  properties: string[],
  entries: UiSchema,
  translate: (text: string) => string
): UiSchema {
  const section = MODEL_SECTIONS[action].filter((name) =>
    properties.includes(name)
  );
  if (section.length === 0) {
    return {};
  }
  const uiSchema: UiSchema = {};
  for (const name of section) {
    const title = translate(MODEL_TITLES[name]!);
    const plain: UiSchema = { ...entries[name], 'ui:title': title };
    if (name === PROVIDER_PROPERTY) {
      // The provider of a chat step is one of its old keys, not a CLI.
      if (action !== 'chat.completion') {
        uiSchema[name] = plain;
      }
      continue;
    }
    const field = MODEL_FIELDS[name]!;
    uiSchema[name] = {
      ...field,
      'ui:title': title,
      'ui:fieldReplacesAnyOrOneOf': true,
      'ui:options': {
        ...(field['ui:options'] as object | undefined),
        [MODEL_ACTION_OPTION]: action,
        [PLAIN_OPTION]: plain,
      },
    };
  }
  const first = Math.min(...section.map((name) => properties.indexOf(name)));
  const others = properties.filter((name) => !section.includes(name));
  const before = others.filter((name) => properties.indexOf(name) < first);
  uiSchema['ui:order'] = [
    ...before,
    ...section,
    ...others.slice(before.length),
  ];
  return uiSchema;
}

/** The key of agent.run that runs its CLI in the sandbox (Spec 103). */
export const SANDBOX_PROPERTY = 'sandbox';
/** The key of the system message of agent.run and chat.completion. */
const SYSTEM_PROPERTY = 'system';

/**
 * Builds the uiSchema of a flat `with` schema: a connection field, which
 * has connectionPattern, the pattern of the connectionName definition, uses
 * the Connection field, and the server, tool, and arguments of an mcp.call
 * follow it with the fields of its tools (`mcpCallUiSchema`). Maps of
 * strings use the KeyValue field, string-or-map unions use the StringOrMap
 * field, scalar-or-string unions use the ValueOrReference field, string
 * unions that list values use the SuggestedText field, properties without a
 * type use the FreeValue field and long text uses a text area. Enums keep
 * the select widgets of the theme. Nested objects, and the objects of
 * arrays, get their own entries. The config of a model step, by action,
 * gets its Model section (`modelSectionUiSchema`), whose titles translate
 * renders in the reader's language. The system message of agent.run and
 * chat.completion is a text area, and the sandbox key of agent.run is a
 * switch.
 */
export function buildUiSchema(
  withSchema: JSONSchema,
  connectionPattern?: string,
  action?: string,
  translate: (text: string) => string = (text) => text
): UiSchema {
  const uiSchema: UiSchema = {};
  const connectionUse = connectionPattern
    ? connectionFieldUse(withSchema, connectionPattern)
    : null;
  for (const [name, property] of Object.entries(withSchema.properties ?? {})) {
    if (!isRecord(property)) {
      continue;
    }
    const entry =
      connectionUse && name === CONNECTION_PROPERTY
        ? connectionUiSchema(connectionUse)
        : propertyUiSchema(name, property as JSONSchema, connectionPattern);
    if (entry) {
      uiSchema[name] = entry;
    }
  }
  const properties = Object.keys(withSchema.properties ?? {});
  if (connectionUse === 'mcp') {
    Object.assign(uiSchema, mcpCallUiSchema(properties));
  }
  if (action !== undefined && isModelAction(action)) {
    Object.assign(
      uiSchema,
      modelSectionUiSchema(action, properties, uiSchema, translate)
    );
  }
  if (
    (action === 'agent.run' || action === 'chat.completion') &&
    properties.includes(SYSTEM_PROPERTY)
  ) {
    uiSchema[SYSTEM_PROPERTY] = { 'ui:widget': 'textarea' };
  }
  if (action === 'agent.run' && properties.includes(SANDBOX_PROPERTY)) {
    uiSchema[SANDBOX_PROPERTY] = {
      'ui:widget': 'Switch',
      'ui:description': translate(
        'The agent CLI runs as a restricted user, on a host or worker with a sandbox.'
      ),
    };
  }
  return uiSchema;
}
