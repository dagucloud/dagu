// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import type { FieldProps } from '@rjsf/utils';
import { Plus, X } from 'lucide-react';
import {
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
  type ReactElement,
} from 'react';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { ReferenceInput } from '@/features/visual-editor/references';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nText } from '@/i18n/I18nText';
import type { ReferenceCandidate } from '../../contracts';
import { JsonValueEditor } from './JsonValueField';
import { namedTool, useMcpCall } from './mcpCall';
import { useFocusWithin } from './mcpFieldParts';
import { PlainObjectFieldTemplate } from './ObjectTemplate';
import { contextCandidates } from './ReferenceTextWidget';
import { StringOrMapField } from './StringOrMap';
import {
  hasOwn,
  objectForm,
  readToolInput,
  settable,
  shapeTypes,
  type ObjectShape,
} from './toolInput';
import { FieldLabel, ModeToggle } from './ValueOrReference';

const ARGUMENT_MODES = [
  ['fields', 'Fields'],
  ['reference', 'Reference'],
] as const;

const NO_VALUES: Record<string, unknown> = {};

// The controls that take the focus when the entry beside them goes.
const FOCUSABLE = 'input, select, textarea, button:not([disabled])';

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

/** An argument that the fields of the tool's inputs do not hold. */
interface OtherArgument {
  key: string;
  value: unknown;
  /** Whether the input schema takes the key and the form can set it. */
  editable: boolean;
}

/**
 * The arguments that the fields of the tool's inputs do not hold: keys
 * that the inputs do not list, and inputs that the form cannot set. A key
 * that the schema takes is edited in place, others show as they are; each
 * can be removed, but one that the form cannot set is left to YAML. While
 * the schema takes other keys, one can be added. An entry leaves only by
 * its removal, which moves the focus to the next entry, or the one before;
 * the last one moves it to fallback.
 */
function OtherArguments({
  shape,
  values,
  tool,
  locked,
  candidates,
  onSet,
  fallback,
}: {
  shape: ObjectShape;
  values: Record<string, unknown>;
  tool: string;
  locked: boolean;
  candidates: ReferenceCandidate[];
  onSet(key: string, value: unknown): void;
  fallback(): void;
}): ReactElement | null {
  const { ts } = useI18n();
  const idBase = useId();
  const box = useRef<HTMLDivElement>(null);
  const addButton = useRef<HTMLButtonElement>(null);
  // Keys that the user added or cleared here, whose entries stay without a
  // value. rjsf keeps a cleared key, without a value, in its place.
  const [pending, setPending] = useState<string[]>([]);
  const [adding, setAdding] = useState(false);
  const [newKey, setNewKey] = useState('');
  const focusAt = useRef<number | null>(null);
  const focusKey = useRef<string | null>(null);
  const focusAdd = useRef(false);

  const takes = (key: string) =>
    shape.extra !== null && settable(key) && !hasOwn(shape.properties, key);
  const entries: OtherArgument[] = Object.entries(values)
    .filter(
      ([key, value]) =>
        (value !== undefined || pending.includes(key)) &&
        !(hasOwn(shape.properties, key) && settable(key))
    )
    .map(([key, value]) => ({ key, value, editable: takes(key) }));
  for (const key of pending) {
    if (!hasOwn(values, key)) {
      entries.push({ key, value: undefined, editable: true });
    }
  }
  const rowId = (index: number) => `${idBase}-${index}`;

  useEffect(() => {
    if (focusAdd.current) {
      focusAdd.current = false;
      addButton.current?.focus();
    }
    if (focusKey.current !== null) {
      const index = entries.findIndex(
        (entry) => entry.key === focusKey.current
      );
      focusKey.current = null;
      document.getElementById(rowId(index))?.focus();
    }
    if (focusAt.current === null) {
      return;
    }
    const rows = box.current?.querySelectorAll<HTMLElement>('[data-entry]');
    const row = rows?.[Math.min(focusAt.current, rows.length - 1)];
    focusAt.current = null;
    const target = row?.querySelector<HTMLElement>(FOCUSABLE);
    if (target) {
      target.focus();
    } else {
      fallback();
    }
  });

  const remove = (index: number, key: string) => {
    focusAt.current = index;
    setPending((keys) => keys.filter((item) => item !== key));
    if (hasOwn(values, key)) {
      onSet(key, undefined);
    }
  };
  const trimmed = newKey.trim();
  const addable =
    trimmed !== '' &&
    takes(trimmed) &&
    !entries.some((entry) => entry.key === trimmed);
  const add = () => {
    if (!addable) return;
    setPending((keys) => [...keys, trimmed]);
    focusKey.current = trimmed;
    setAdding(false);
    setNewKey('');
  };

  if (entries.length === 0 && (shape.extra === null || locked)) {
    return null;
  }
  return (
    <div ref={box} className="space-y-1">
      {entries.length > 0 ? (
        <div className="text-xs font-medium text-muted-foreground">
          <I18nText text="Not in the inputs of {tool}" values={{ tool }} />
        </div>
      ) : null}
      <ul className="space-y-1 text-xs">
        {entries.map(({ key, value, editable }, index) => {
          const removeButton =
            locked || !settable(key) ? null : (
              <Button
                type="button"
                variant="ghost"
                size="icon-sm"
                className="shrink-0"
                aria-label={ts('Remove {key}', { key })}
                onClick={() => remove(index, key)}
              >
                <X />
              </Button>
            );
          const name = (
            <span className="min-w-0 whitespace-normal break-words font-mono text-foreground">
              {key}
            </span>
          );
          if (editable) {
            return (
              <li key={key} data-entry className="space-y-0.5">
                <div className="flex items-center justify-between gap-1">
                  {name}
                  {removeButton}
                </div>
                <JsonValueEditor
                  id={rowId(index)}
                  label={key}
                  value={value}
                  types={shape.extra ? shapeTypes(shape.extra) : undefined}
                  locked={locked}
                  candidates={candidates}
                  tooLarge={shape.extra?.kind === 'free' && shape.extra.cut}
                  onChange={(next) => {
                    if (next === undefined) {
                      setPending((keys) =>
                        keys.includes(key) ? keys : [...keys, key]
                      );
                    }
                    onSet(key, next);
                  }}
                />
              </li>
            );
          }
          const text = JSON.stringify(value);
          return (
            <li key={key} data-entry className="flex items-center gap-1">
              {name}
              <span
                className="min-w-0 flex-1 truncate text-muted-foreground"
                title={text}
              >
                {text}
              </span>
              {removeButton}
              {settable(key) ? null : (
                <span className="shrink-0 text-muted-foreground">
                  <I18nText text="Edit this field in YAML" />
                </span>
              )}
            </li>
          );
        })}
      </ul>
      {shape.extra !== null && !locked ? (
        adding ? (
          <div className="flex items-center gap-1">
            <Input
              autoFocus
              className="h-7 flex-1 px-2 text-xs"
              value={newKey}
              placeholder={ts('Argument name')}
              aria-label={ts('Argument name')}
              aria-invalid={(trimmed !== '' && !addable) || undefined}
              onChange={(event) => setNewKey(event.target.value)}
              onKeyDown={(event) => {
                if (event.key === 'Enter') {
                  event.preventDefault();
                  add();
                } else if (event.key === 'Escape') {
                  event.preventDefault();
                  focusAdd.current = true;
                  setAdding(false);
                  setNewKey('');
                }
              }}
            />
            <Button
              type="button"
              variant="outline"
              size="xs"
              disabled={!addable}
              onClick={add}
            >
              <I18nText text="Add" />
            </Button>
          </div>
        ) : (
          <Button
            ref={addButton}
            type="button"
            variant="ghost"
            size="xs"
            onClick={() => setAdding(true)}
          >
            <Plus />
            <I18nText text="Add an argument" />
          </Button>
        )
      ) : null}
    </div>
  );
}

/**
 * The arguments of a tool with a listed input: a field for each input, or
 * a reference that resolves to the whole object. The start mode follows
 * the value: a string is a reference. A mode change sends nothing until the
 * user enters a value. The kind of each field follows its value while the
 * arguments do not have the focus, so a value that starts or stops fitting
 * its input keeps its control under the cursor.
 */
function ToolArguments({
  props,
  shape,
  tool,
  focused,
}: {
  props: FieldProps;
  shape: ObjectShape;
  tool: string;
  focused: boolean;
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
  const fields = useRef<HTMLDivElement>(null);
  const locked = Boolean(disabled || readonly);
  const label = schema.title ?? name;
  const values = isRecord(formData) ? formData : NO_VALUES;
  const [formValues, setFormValues] = useState(values);
  if (formValues !== values && !focused) {
    setFormValues(values);
  }
  const form = useMemo(
    () => objectForm(shape, formValues),
    [shape, formValues]
  );
  const uiSchema = useMemo(
    () => ({
      ...form.uiSchema,
      'ui:ObjectFieldTemplate': PlainObjectFieldTemplate,
    }),
    [form]
  );
  // The registry always holds rjsf's own ObjectField.
  const ObjectField = registry.fields.ObjectField!;
  const candidates = contextCandidates(registry.formContext);

  return (
    <div className="space-y-1" role="group" aria-label={label}>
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
          candidates={candidates}
          disabled={locked}
          onChange={(text) =>
            onChange(text === '' ? undefined : text, fieldPathId.path)
          }
        />
      ) : (
        <>
          <div ref={fields}>
            <ObjectField
              {...props}
              schema={form.schema}
              uiSchema={uiSchema}
              formData={values}
            />
          </div>
          <OtherArguments
            shape={shape}
            values={values}
            tool={tool}
            locked={locked}
            candidates={candidates}
            onSet={(key, value) => onChange(value, [...fieldPathId.path, key])}
            fallback={() => {
              const controls =
                fields.current?.querySelectorAll<HTMLElement>(FOCUSABLE);
              controls?.[controls.length - 1]?.focus();
            }}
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
 * `StringOrMapField` takes them. A tool change shows the new tool's inputs
 * at once; a new listing of the same tool that arrives while the field has
 * the focus waits until the focus leaves, so the controls do not change
 * under the cursor.
 */
export function McpArgumentsField(props: FieldProps): ReactElement {
  const { formData } = props;
  const call = useMcpCall(props);
  const tool = namedTool(call)?.tool;
  const input = useMemo(
    () => (tool ? readToolInput(tool.inputSchema) : null),
    [tool]
  );
  const focus = useFocusWithin<HTMLDivElement>();
  const [shown, setShown] = useState({ name: call.tool, tool, input });
  if (shown.name !== call.tool || (shown.input !== input && !focus.focused)) {
    setShown({ name: call.tool, tool, input });
  }

  let content: ReactElement;
  if (shown.input && shown.tool) {
    content =
      formData === undefined ||
      formData === null ||
      typeof formData === 'string' ||
      isRecord(formData) ? (
        // Each tool's inputs start anew, as do the modes of their fields.
        <ToolArguments
          key={shown.name}
          props={props}
          shape={shown.input}
          tool={shown.tool.name}
          focused={focus.focused}
        />
      ) : (
        <ArgumentsAsJson props={props} />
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
    <div ref={focus.ref} onFocus={focus.onFocus} onBlur={focus.onBlur}>
      {content}
    </div>
  );
}

/** Arguments that are not an object, such as a list, edited as JSON. */
function ArgumentsAsJson({ props }: { props: FieldProps }): ReactElement {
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
  const label = schema.title ?? name;
  return (
    <div className="space-y-1">
      <FieldLabel
        label={label}
        required={required}
        description={schema.description}
      />
      <JsonValueEditor
        id={fieldPathId.$id}
        label={label}
        value={formData}
        types={['object', 'string']}
        locked={Boolean(disabled || readonly)}
        candidates={contextCandidates(registry.formContext)}
        onChange={(value) => onChange(value, fieldPathId.path)}
      />
    </div>
  );
}
