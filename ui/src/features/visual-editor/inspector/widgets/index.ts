// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import type {
  RegistryFieldsType,
  RegistryWidgetsType,
  TemplatesType,
} from '@rjsf/utils';
import { schemaFormWidgets } from '@/features/dags/components/dag-execution/schemaFormWidgets';
import type { EditorConnections, ReferenceCandidate } from '../../contracts';
import { ConnectionField } from './ConnectionField';
import { JsonValueField } from './JsonValueField';
import { KeyValueField } from './KeyValueWidget';
import { McpArgumentsField } from './McpArgumentsField';
import { McpServerField, McpToolField } from './McpToolFields';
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
   * The form's data, as the form shows it, from which a field reads the
   * fields beside it, as the tool of an mcp.call reads its connection.
   */
  formData: unknown;
}

/** Widgets of the parameters form: the Dagu widgets with reference-aware text. */
export const inspectorWidgets: RegistryWidgetsType = {
  ...schemaFormWidgets,
  TextWidget: ReferenceTextWidget,
  TextareaWidget: ReferenceTextareaWidget,
};

/** Custom fields that `buildUiSchema` selects with `ui:field`. */
export const inspectorFields: RegistryFieldsType = {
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
