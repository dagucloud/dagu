// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { getUiOptions, type FieldPathList, type FieldProps } from '@rjsf/utils';
import { useId, useState, type ReactElement } from 'react';
import { Textarea } from '@/components/ui/textarea';
import { ReferenceInput } from '@/features/visual-editor/references';
import { I18nText } from '@/i18n/I18nText';
import type { ReferenceCandidate } from '../../contracts';
import { formRevision, useOutsideChange } from './formRevision';
import { contextCandidates } from './ReferenceTextWidget';
import {
  FieldLabel,
  ModeToggle,
  ReferenceAsTextNote,
  useValueMode,
} from './ValueOrReference';

/** A type that a JSON Schema `type` names. */
export type JsonType =
  | 'string'
  | 'number'
  | 'integer'
  | 'boolean'
  | 'object'
  | 'array'
  | 'null';

/** The `ui:options` key of the types that a JsonValue field takes; none for any. */
export const JSON_TYPES_OPTION = 'jsonTypes';
/**
 * Why the form shows a value as text or JSON though its schema has fields:
 * the schema of the input is too large, or the tool has too many inputs to
 * show all of them as fields.
 */
export type TooLarge = 'input' | 'tool';
/**
 * The `ui:options` key that says why the schema of a JsonValue field is
 * too large for the form to show it as fields (`TooLarge`).
 */
export const TOO_LARGE_OPTION = 'tooLarge';

type JsonMode = 'text' | 'json';

const TEXT_MODE = ['text', 'Text'] as const;
const JSON_MODE = ['json', 'JSON'] as const;

function jsonText(value: unknown): string {
  return value === undefined ? '' : JSON.stringify(value, null, 2);
}

/** The JSON type of a parsed value; a whole number is an integer. */
function jsonTypeOf(value: unknown): JsonType {
  if (value === null) return 'null';
  if (Array.isArray(value)) return 'array';
  if (typeof value === 'number') {
    return Number.isInteger(value) ? 'integer' : 'number';
  }
  return typeof value as 'string' | 'boolean' | 'object';
}

/** Whether types, none for any, take value; an integer is a number too. */
function takesValue(
  types: readonly JsonType[] | undefined,
  value: unknown
): boolean {
  if (!types || value === undefined) {
    return true;
  }
  const type = jsonTypeOf(value);
  return (
    types.includes(type) || (type === 'integer' && types.includes('number'))
  );
}

/**
 * JSON of a value, kept as typed. A text that parses is sent as its value
 * at once; one that does not stays on screen, marked, and is not sent. A
 * value of a type that types do not take is sent, and marked. Only a value
 * from outside the form (`useOutsideChange`) replaces the text.
 */
function JsonInput({
  id,
  label,
  value,
  revision,
  types,
  locked,
  onChange,
}: {
  id: string;
  label: string;
  value: unknown;
  revision: number;
  types?: readonly JsonType[];
  locked: boolean;
  onChange(value: unknown): void;
}): ReactElement {
  const errorId = useId();
  const text = jsonText(value);
  const outside = useOutsideChange(value, revision);
  const [draft, setDraft] = useState(text);
  const [invalid, setInvalid] = useState(false);
  if (outside && (draft !== text || invalid)) {
    setDraft(text);
    setInvalid(false);
  }
  // An emptied editor shows no value, whatever rjsf stores for it.
  const mismatch = !invalid && draft.trim() !== '' && !takesValue(types, value);

  return (
    <>
      <Textarea
        id={id}
        aria-label={label}
        aria-invalid={invalid || mismatch || undefined}
        aria-describedby={invalid || mismatch ? errorId : undefined}
        className="min-h-16 resize-y overflow-auto px-2 py-1 font-mono text-xs"
        spellCheck={false}
        value={draft}
        disabled={locked}
        onChange={(event) => {
          const next = event.target.value;
          setDraft(next);
          if (next.trim() === '') {
            setInvalid(false);
            onChange(undefined);
            return;
          }
          let parsed: unknown;
          try {
            parsed = JSON.parse(next);
          } catch {
            setInvalid(true);
            return;
          }
          setInvalid(false);
          onChange(parsed);
        }}
      />
      {invalid ? (
        <p id={errorId} className="text-xs text-error">
          <I18nText text="Not valid JSON" />
        </p>
      ) : mismatch ? (
        <p id={errorId} className="text-xs text-error">
          <I18nText
            text="Expected type: {types}"
            values={{ types: types?.join(', ') ?? '' }}
          />
        </p>
      ) : null}
    </>
  );
}

/**
 * A value of any JSON type: text, which takes a `${...}` reference, or
 * JSON, which is sent as the value that it parses to. types limits the
 * modes to the ones that hold its types, beside the one that holds the
 * current value and the one in use, so that clearing a value keeps its
 * control. The mode follows the value (`useValueMode`): a string is text.
 * A mode change sends nothing until the user enters a value. revision is
 * the form's (`formRevision`). tooLarge says why the schema of the value is
 * too large to show as fields.
 */
export function JsonValueEditor({
  id,
  label,
  value,
  revision,
  types,
  locked,
  candidates,
  tooLarge,
  onChange,
}: {
  id: string;
  label: string;
  value: unknown;
  revision: number;
  types?: readonly JsonType[];
  locked: boolean;
  candidates: ReferenceCandidate[];
  tooLarge?: TooLarge;
  onChange(value: unknown): void;
}): ReactElement {
  const takesText = !types || types.includes('string');
  const takesJson = !types || types.some((type) => type !== 'string');
  const isText = typeof value === 'string';
  const { mode, pick } = useValueMode<JsonMode>(value, revision, (next) =>
    typeof next === 'string' || (next === undefined && takesText)
      ? 'text'
      : 'json'
  );
  const modes = [
    ...(takesText || isText || mode === 'text' ? [TEXT_MODE] : []),
    ...(takesJson || (value !== undefined && !isText) || mode === 'json'
      ? [JSON_MODE]
      : []),
  ];

  return (
    <div className="space-y-1">
      {modes.length > 1 ? (
        <ModeToggle
          modes={modes}
          mode={mode}
          disabled={locked}
          className="w-max"
          onChange={pick}
        />
      ) : null}
      {mode === 'text' ? (
        <>
          <ReferenceInput
            id={id}
            aria-label={label}
            value={typeof value === 'string' ? value : ''}
            candidates={candidates}
            disabled={locked}
            onChange={(text) => onChange(text === '' ? undefined : text)}
          />
          {takesText ? null : <ReferenceAsTextNote />}
        </>
      ) : (
        <JsonInput
          id={id}
          label={label}
          value={value}
          revision={revision}
          types={types}
          locked={locked}
          onChange={onChange}
        />
      )}
      {tooLarge === 'input' ? (
        <p className="text-xs text-muted-foreground">
          <I18nText text="The schema of this input is too large to show as fields." />
        </p>
      ) : tooLarge === 'tool' ? (
        <p className="text-xs text-muted-foreground">
          <I18nText text="This tool has too many inputs to show all of them as fields." />
        </p>
      ) : null}
    </div>
  );
}

/**
 * Sends value as the whole value at path of the form, as a JSON editor
 * owns it: the owner of the form data writes it as one value, not key by
 * key (`InspectorFormContext.writesWhole`), so that the step holds what
 * the editor shows, an empty object included.
 */
export function sendWhole(
  { onChange, registry }: Pick<FieldProps, 'onChange' | 'registry'>,
  path: FieldPathList,
  value: unknown
): void {
  const owner = registry.formContext as { writesWhole?: unknown } | undefined;
  if (typeof owner?.writesWhole === 'function') {
    owner.writesWhole(path);
  }
  onChange(value, path);
}

/**
 * rjsf field for a value that the form cannot show as fields, such as an
 * input of an MCP tool without properties or of a union: text or JSON
 * (`JsonValueEditor`), for the types in `JSON_TYPES_OPTION`, with a note
 * under `TOO_LARGE_OPTION`. The value is sent whole (`sendWhole`).
 */
export function JsonValueField(props: FieldProps): ReactElement {
  const {
    formData,
    fieldPathId,
    disabled,
    readonly,
    schema,
    uiSchema,
    name,
    required,
    registry,
  } = props;
  const label = schema.title ?? name;
  const options = getUiOptions(uiSchema);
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
        revision={formRevision(registry.formContext)}
        types={options[JSON_TYPES_OPTION] as JsonType[] | undefined}
        locked={Boolean(disabled || readonly)}
        candidates={contextCandidates(registry.formContext)}
        tooLarge={options[TOO_LARGE_OPTION] as TooLarge | undefined}
        onChange={(value) => sendWhole(props, fieldPathId.path, value)}
      />
    </div>
  );
}
