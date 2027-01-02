// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type {
  FieldPathList,
  RegistryFieldsType,
  RegistryWidgetsType,
  TemplatesType,
} from '@rjsf/utils';
import { schemaFormWidgets } from '@/features/dags/components/dag-execution/schemaFormWidgets';
import type {
  EditorConnections,
  ModelDefaults,
  ReferenceCandidate,
} from '../../contracts';
import { ConnectionField } from './ConnectionField';
import { KeyValueField } from './KeyValueWidget';
import { JsonValueField } from './JsonValueField';
import { McpArgumentsField } from './McpArgumentsField';
import { McpServerField } from './McpServerField';
import { McpToolField } from './McpToolField';
import { EffortField, ModelField } from './ModelField';
import { ObjectField } from './ObjectField';
import { CollapsibleObjectFieldTemplate } from './ObjectTemplate';
import {
  ReferenceTextareaWidget,
  ReferenceTextWidget,
} from './ReferenceTextWidget';
import { StringOrMapField } from './StringOrMap';
import {
  FreeValueField,
  SuggestedTextField,
  ValueOrReferenceField,
} from './ValueOrReference';

export { KeyValueEditor, KeyValueField } from './KeyValueWidget';
export type { KeyValueEditorProps } from './KeyValueWidget';
export { RouteTable, parseTargets } from './RouteTable';
export type { RouteTableProps } from './RouteTable';
export { buildUiSchema, isStringMap } from './uiSchema';
export { scalarUnionKind, suggestedValues } from './ValueOrReference';

/** rjsf `formContext` of the parameters form. */
export interface InspectorFormContext {
  candidates: ReferenceCandidate[];
  /** The connections that the connection fields offer. */
  connections: EditorConnections;
  /**
   * Counts the times that the data of the form was replaced with a value
   * other than the one that the form last sent (`formRevision`).
   */
  revision: number;
  /**
   * Takes the path of a value that a field owns whole, such as the value of
   * a JSON editor, before the field sends it (`sendWhole`): the value is
   * written as one, not key by key.
   */
  writesWhole(path: FieldPathList): void;
  /**
   * Takes the path of each change that the form makes, before rjsf applies
   * it, and whether the change removes a map row. A map whose last row the
   * form removed is removed from the step, not written as `{}` as the empty
   * map of a JSON editor is, until a later change at, under, or over its
   * path.
   */
  changesAt(path: FieldPathList, removesRow: boolean): void;
  /**
   * Writes changes of the step's `with`, shown in the form or not, after
   * the pending ones and as one undo step, as when a picked connection
   * replaces the old keys of a chat step. The changes apply together or
   * not at all.
   */
  editAtOnce(changes: { path: FieldPathList; value: unknown }[]): void;
  /** The DAG-level keys that a model step inherits, from the draft. */
  modelDefaults?: ModelDefaults;
  /** Whether the step is an agent.run step that runs in a sandbox. */
  sandboxed?: boolean;
}

/** Widgets of the parameters form: the Dagu widgets with reference-aware text. */
export const inspectorWidgets: RegistryWidgetsType = {
  ...schemaFormWidgets,
  TextWidget: ReferenceTextWidget,
  TextareaWidget: ReferenceTextareaWidget,
};

/**
 * Custom fields that `buildUiSchema` selects with `ui:field`, and the
 * object field in place of rjsf's own.
 */
export const inspectorFields: RegistryFieldsType = {
  ObjectField,
  KeyValue: KeyValueField,
  ValueOrReference: ValueOrReferenceField,
  FreeValue: FreeValueField,
  StringOrMap: StringOrMapField,
  SuggestedText: SuggestedTextField,
  Connection: ConnectionField,
  McpServer: McpServerField,
  McpTool: McpToolField,
  McpArguments: McpArgumentsField,
  ModelName: ModelField,
  Effort: EffortField,
  JsonValue: JsonValueField,
};

/** Templates merged over `schemaFormTemplates`: nested objects collapse. */
export const inspectorTemplates: Partial<TemplatesType> = {
  ObjectFieldTemplate: CollapsibleObjectFieldTemplate,
};
