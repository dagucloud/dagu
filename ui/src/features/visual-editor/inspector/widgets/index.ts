// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import type {
  FieldPathList,
  RegistryFieldsType,
  RegistryWidgetsType,
  TemplatesType,
} from '@rjsf/utils';
import { schemaFormWidgets } from '@/features/dags/components/dag-execution/schemaFormWidgets';
import type { EditorConnections, ReferenceCandidate } from '../../contracts';
import { ConnectionField } from './ConnectionField';
import { KeyValueField } from './KeyValueWidget';
import { JsonValueField } from './JsonValueField';
import { McpArgumentsField } from './McpArgumentsField';
import { McpServerField } from './McpServerField';
import { McpToolField } from './McpToolField';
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
   * Takes the path of a map row that the form removes. A map that the
   * removal of its rows leaves without keys is removed from the step, not
   * written as `{}` as the empty map of a JSON editor is.
   */
  removesRow(path: FieldPathList): void;
  /**
   * Takes the path of a list that the form replaces, as on adding,
   * removing, or moving an item: a path below it may now lead to another
   * item.
   */
  replacesList(path: FieldPathList): void;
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
  JsonValue: JsonValueField,
};

/** Templates merged over `schemaFormTemplates`: nested objects collapse. */
export const inspectorTemplates: Partial<TemplatesType> = {
  ObjectFieldTemplate: CollapsibleObjectFieldTemplate,
};
