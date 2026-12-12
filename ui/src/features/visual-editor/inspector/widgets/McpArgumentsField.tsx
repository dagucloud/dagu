// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import type { FieldProps } from '@rjsf/utils';
import { X } from 'lucide-react';
import { useMemo, useState, type ReactElement } from 'react';
import { Button } from '@/components/ui/button';
import { ReferenceInput } from '@/features/visual-editor/references';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nText } from '@/i18n/I18nText';
import { mcpCallAt, namedTool } from './mcpCall';
import { PlainObjectFieldTemplate } from './ObjectTemplate';
import { contextCandidates } from './ReferenceTextWidget';
import { StringOrMapField } from './StringOrMap';
import {
  hasOwn,
  objectForm,
  readToolInput,
  type ObjectShape,
} from './toolInput';
import { FieldLabel, FreeValueField, ModeToggle } from './ValueOrReference';

const ARGUMENT_MODES = [
  ['fields', 'Fields'],
  ['reference', 'Reference'],
] as const;

const NO_VALUES: Record<string, unknown> = {};

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

/**
 * The arguments that the tool's input does not list, each with a button
 * that removes it. A tool change leaves them in the step.
 */
function OtherArguments({
  entries,
  tool,
  locked,
  onRemove,
}: {
  entries: [string, unknown][];
  tool: string;
  locked: boolean;
  onRemove(key: string): void;
}): ReactElement | null {
  const { ts } = useI18n();
  if (entries.length === 0) {
    return null;
  }
  return (
    <div className="space-y-0.5">
      <div className="text-xs font-medium text-muted-foreground">
        <I18nText text="Not in the inputs of {tool}" values={{ tool }} />
      </div>
      <ul className="space-y-0.5 text-xs">
        {entries.map(([key, value]) => {
          const text = JSON.stringify(value);
          return (
            <li key={key} className="flex items-center gap-1">
              <span className="font-mono text-foreground">{key}</span>
              <span
                className="min-w-0 flex-1 truncate text-muted-foreground"
                title={text}
              >
                {text}
              </span>
              {!locked && (
                <Button
                  type="button"
                  variant="ghost"
                  size="icon-sm"
                  aria-label={ts('Remove {key}', { key })}
                  onClick={() => onRemove(key)}
                >
                  <X />
                </Button>
              )}
            </li>
          );
        })}
      </ul>
    </div>
  );
}

/**
 * The arguments of a tool with a listed input: a field for each input, or
 * a reference that resolves to the whole object. The start mode follows
 * the value: a string is a reference. A mode change sends nothing until the
 * user enters a value.
 */
function ToolArguments({
  props,
  shape,
  tool,
}: {
  props: FieldProps;
  shape: ObjectShape;
  tool: string;
}): ReactElement {
  const {
    formData,
    onChange,
    fieldPathId,
    disabled,
    readonly,
    schema,
    name,
    required,
    registry,
  } = props;
  const [mode, setMode] = useState<'fields' | 'reference'>(
    typeof formData === 'string' ? 'reference' : 'fields'
  );
  const locked = Boolean(disabled || readonly);
  const label = schema.title ?? name;
  const values = isRecord(formData) ? formData : NO_VALUES;
  const form = useMemo(() => objectForm(shape, values), [shape, values]);
  const uiSchema = useMemo(
    () => ({
      ...form.uiSchema,
      'ui:ObjectFieldTemplate': PlainObjectFieldTemplate,
    }),
    [form]
  );
  // The registry always holds rjsf's own ObjectField.
  const ObjectField = registry.fields.ObjectField!;
  const others = Object.entries(values).filter(
    ([key, value]) => value !== undefined && !hasOwn(shape.properties, key)
  );

  return (
    <div className="space-y-1">
      <FieldLabel
        label={label}
        required={required}
        description={schema.description}
      />
      <ModeToggle
        modes={ARGUMENT_MODES}
        mode={mode}
        disabled={locked}
        className="w-max"
        onChange={setMode}
      />
      {mode === 'reference' ? (
        <ReferenceInput
          id={fieldPathId.$id}
          aria-label={label}
          value={typeof formData === 'string' ? formData : ''}
          candidates={contextCandidates(registry.formContext)}
          disabled={locked}
          onChange={(text) =>
            onChange(text === '' ? undefined : text, fieldPathId.path)
          }
        />
      ) : (
        <>
          <ObjectField
            {...props}
            schema={form.schema}
            uiSchema={uiSchema}
            formData={values}
          />
          <OtherArguments
            entries={others}
            tool={tool}
            locked={locked}
            onRemove={(key) => onChange(undefined, [...fieldPathId.path, key])}
          />
        </>
      )}
    </div>
  );
}

/**
 * rjsf field for the `arguments` of an mcp.call. While the call's connection
 * lists the call's tool with an input, the arguments take a field for each
 * input, from its schema; the arguments that the input does not list stay,
 * shown apart, so a tool change loses none. Otherwise, as for a tool without
 * inputs or without a list, the arguments are text or keys and values, as
 * `StringOrMapField` takes them. A form that arrives while the field has the
 * focus waits until the focus leaves, so the controls do not change under
 * the cursor.
 */
export function McpArgumentsField(props: FieldProps): ReactElement {
  const { formData, fieldPathId, registry } = props;
  const listed = namedTool(mcpCallAt(registry.formContext, fieldPathId.path));
  const tool = listed?.tool;
  const input = useMemo(
    () => (tool ? readToolInput(tool.inputSchema) : null),
    [tool]
  );
  const [editing, setEditing] = useState(false);
  const [shown, setShown] = useState(input);
  if (!editing && shown !== input) {
    setShown(input);
  }

  let content: ReactElement;
  if (shown && tool) {
    content =
      formData === undefined ||
      formData === null ||
      typeof formData === 'string' ||
      isRecord(formData) ? (
        <ToolArguments props={props} shape={shown} tool={tool.name} />
      ) : (
        <FreeValueField {...props} />
      );
  } else {
    content = (
      <>
        <StringOrMapField {...props} />
        {tool && !input ? (
          <p className="text-xs text-muted-foreground">
            <I18nText
              text="{tool} lists no inputs."
              values={{ tool: tool.name }}
            />
          </p>
        ) : null}
      </>
    );
  }
  return (
    <div
      onFocus={() => setEditing(true)}
      onBlur={(event) => {
        if (!event.currentTarget.contains(event.relatedTarget as Node | null)) {
          setEditing(false);
        }
      }}
    >
      {content}
    </div>
  );
}
