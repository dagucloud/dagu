// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { getUiOptions, type FieldProps, type RJSFSchema } from '@rjsf/utils';
import { useState, type ReactElement } from 'react';
import { AutocompleteInput } from '@/components/ui/autocomplete-input';
import { Input } from '@/components/ui/input';
import { Switch } from '@/components/ui/switch';
import { ReferenceInput } from '@/features/visual-editor/references';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nText } from '@/i18n/I18nText';
import { cn } from '@/lib/utils';
import { contextCandidates } from './ReferenceTextWidget';

export type ScalarKind = 'integer' | 'number' | 'boolean';

/** A value that a schema lists in its `enum`. */
type Choice = string | number | boolean;

const SCALAR_KINDS: readonly string[] = ['integer', 'number', 'boolean'];

// The look of the other inputs of the form: one height, radius and inset.
const SELECT_CLASS =
  'h-7 w-full min-w-0 rounded-md border border-input bg-card px-2 text-xs font-normal text-foreground shadow-sm transition-colors focus-visible:border-ring focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/20 disabled:cursor-not-allowed disabled:bg-muted disabled:opacity-50';

function branchTypes(schema: RJSFSchema): string[] {
  const branches = (schema.oneOf ?? schema.anyOf ?? []) as RJSFSchema[];
  return branches.flatMap((branch) =>
    Array.isArray(branch.type) ? branch.type : branch.type ? [branch.type] : []
  );
}

/**
 * Kind of the value branch of a `oneOf`/`anyOf` of a scalar type and a
 * string, such as `oneOf: [{type: integer}, {type: string}]`. Gives null
 * for other schemas.
 */
export function scalarUnionKind(schema: RJSFSchema): ScalarKind | null {
  const types = branchTypes(schema);
  if (!types.includes('string')) {
    return null;
  }
  const others = types.filter((type) => type !== 'string');
  if (
    others.length === 0 ||
    !others.every((t) => ['integer', 'number', 'boolean'].includes(t))
  ) {
    return null;
  }
  return (others.includes('boolean') ? 'boolean' : others[0]) as ScalarKind;
}

/**
 * Values that the listed branches of an `anyOf` of strings suggest, such as
 * `anyOf: [{type: string, enum: [claude, codex]}, {type: string}]`. Gives
 * null unless another branch takes any string. A listed value of a `oneOf`
 * would match that branch too, which `oneOf` rejects.
 */
export function suggestedValues(schema: RJSFSchema): string[] | null {
  const branches = (schema.anyOf ?? []) as RJSFSchema[];
  if (
    branches.length === 0 ||
    !branches.every((branch) => branch.type === 'string')
  ) {
    return null;
  }
  const listed = branches.filter((branch) => Array.isArray(branch.enum));
  if (listed.length === 0 || listed.length === branches.length) {
    return null;
  }
  const values = listed.flatMap((branch) =>
    (branch.enum ?? []).filter(
      (value): value is string => typeof value === 'string'
    )
  );
  return [...new Set(values)];
}

/**
 * How the value of a scalar field is entered: one of the values that its
 * schema lists, its scalar type, or the scalar branch of its union with a
 * string.
 */
function valueKind(schema: RJSFSchema): ScalarKind | 'choice' {
  if (Array.isArray(schema.enum)) {
    return 'choice';
  }
  if (typeof schema.type === 'string' && SCALAR_KINDS.includes(schema.type)) {
    return schema.type as ScalarKind;
  }
  return scalarUnionKind(schema) ?? 'integer';
}

function isChoice(value: unknown): value is Choice {
  return (
    typeof value === 'string' ||
    typeof value === 'number' ||
    typeof value === 'boolean'
  );
}

function listedValues(schema: RJSFSchema): Choice[] {
  return (schema.enum ?? []).filter(isChoice);
}

// The option of a value that the list lacks; the others are indexes.
const KEPT_CHOICE = 'kept';

/**
 * value as a key of its own: equal values give equal keys, whatever copies
 * of them rjsf makes, and no value gives an empty key.
 */
export function valueKey(value: unknown): string {
  return value === undefined ? '' : JSON.stringify(value);
}

/**
 * The mode of a field that takes its value in several ways (`ModeToggle`).
 * It starts as derive gives it for the value, and `pick` sets the user's
 * choice. A value that the field did not send, as by undo, an edit of the
 * YAML or a refresh, gives the derived mode again, whether the field has
 * the focus or not. `sent` records each value that the field sends, so that
 * its own edits keep the mode under the cursor.
 */
export function useValueMode<M extends string>(
  value: unknown,
  derive: (value: unknown) => M
): { mode: M; pick: (mode: M) => void; sent: (value: unknown) => void } {
  const key = valueKey(value);
  const [state, setState] = useState(() => ({ key, mode: derive(value) }));
  let { mode } = state;
  if (state.key !== key) {
    mode = derive(value);
    setState({ key, mode });
  }
  return {
    mode,
    pick: (next) => setState((prev) => ({ ...prev, mode: next })),
    sent: (next) => setState((prev) => ({ ...prev, key: valueKey(next) })),
  };
}

/**
 * The buttons that switch a field between the ways it takes its value, each
 * a mode and its text.
 */
export function ModeToggle<M extends string>({
  modes,
  mode,
  disabled,
  className,
  onChange,
}: {
  modes: readonly (readonly [M, string])[];
  mode: M;
  disabled: boolean;
  className?: string;
  // A property, not a method: a method's parameter is bivariant and lets
  // TypeScript widen M to string at the callers.
  onChange: (mode: M) => void;
}): ReactElement {
  return (
    <div
      className={cn(
        'flex overflow-hidden rounded border border-border',
        className
      )}
      role="group"
    >
      {modes.map(([target, text]) => (
        <button
          key={target}
          type="button"
          aria-pressed={mode === target}
          disabled={disabled}
          onClick={() => onChange(target)}
          className={cn(
            'h-6 px-2 text-xs',
            mode === target
              ? 'bg-muted font-medium text-foreground'
              : 'text-muted-foreground'
          )}
        >
          <I18nText text={text} />
        </button>
      ))}
    </div>
  );
}

/**
 * The label and description of a field that renders its own. id, when
 * given, names the label's text, for an `aria-labelledby`.
 */
export function FieldLabel({
  id,
  label,
  required,
  description,
}: {
  id?: string;
  label: string;
  required?: boolean;
  description?: string;
}) {
  return (
    <>
      <div className="text-xs font-medium text-foreground">
        <span id={id}>{label}</span>
        {required ? <span className="text-destructive"> *</span> : null}
      </div>
      {description ? (
        <p className="text-xs text-muted-foreground">{description}</p>
      ) : null}
    </>
  );
}

const VALUE_MODES = [
  ['value', 'Value'],
  ['reference', 'Reference'],
] as const;

/**
 * The `ui:options` key of a field whose reference reaches its reader as
 * text, as an argument of an MCP tool does: the field says so.
 */
export const REFERENCE_AS_TEXT_OPTION = 'referenceAsText';

/** Says that a reference is sent as text, under a field that takes one. */
export function ReferenceAsTextNote(): ReactElement {
  return (
    <p className="text-xs text-muted-foreground">
      <I18nText text="A reference is sent as text." />
    </p>
  );
}

/**
 * rjsf field for a scalar that also takes a `${...}` reference: a toggle
 * between "Value" (a number input, a switch, or a list of the values that
 * the schema lists) and "Reference" (a `ReferenceInput`). The scalar is the
 * schema's type, or the scalar branch of its union with a string. The mode
 * follows the value (`useValueMode`): a string is a reference, unless it is
 * a listed value. A value that the list lacks shows as its own choice. A
 * mode change sends nothing until the user enters a value.
 */
export function ValueOrReferenceField(props: FieldProps): ReactElement {
  const {
    formData,
    onChange,
    fieldPathId,
    disabled,
    readonly,
    schema,
    uiSchema,
    name,
    required,
    registry,
  } = props;
  const { ts } = useI18n();
  const kind = valueKind(schema);
  const choices = kind === 'choice' ? listedValues(schema) : [];
  const { mode, pick, sent } = useValueMode<'value' | 'reference'>(
    formData,
    (value) => {
      if (kind === 'choice') {
        return value === undefined ||
          value === null ||
          choices.includes(value as Choice)
          ? 'value'
          : 'reference';
      }
      return typeof value === 'string' ? 'reference' : 'value';
    }
  );
  const locked = Boolean(disabled || readonly);
  const label = schema.title ?? name;
  const send = (value: unknown) => {
    sent(value);
    onChange(value, fieldPathId.path);
  };

  let input: ReactElement;
  if (mode === 'reference') {
    input = (
      <ReferenceInput
        id={fieldPathId.$id}
        aria-label={label}
        value={typeof formData === 'string' ? formData : ''}
        candidates={contextCandidates(registry.formContext)}
        disabled={locked}
        onChange={(text) => send(text === '' ? undefined : text)}
      />
    );
  } else if (kind === 'choice') {
    const index = choices.indexOf(formData as Choice);
    const kept = index < 0 && isChoice(formData) ? String(formData) : undefined;
    input = (
      <select
        id={fieldPathId.$id}
        aria-label={label}
        className={SELECT_CLASS}
        value={
          index < 0 ? (kept === undefined ? '' : KEPT_CHOICE) : String(index)
        }
        disabled={locked}
        onChange={(event) => {
          const picked = event.target.value;
          if (picked === KEPT_CHOICE) return;
          send(picked === '' ? undefined : choices[Number(picked)]);
        }}
      >
        <option value="">{ts('Not set')}</option>
        {kept === undefined ? null : (
          <option value={KEPT_CHOICE}>{kept}</option>
        )}
        {choices.map((choice, position) => (
          <option key={position} value={String(position)}>
            {String(choice)}
          </option>
        ))}
      </select>
    );
  } else if (kind === 'boolean') {
    input = (
      <Switch
        id={fieldPathId.$id}
        aria-label={label}
        checked={formData === true}
        disabled={locked}
        onCheckedChange={(checked) => send(checked)}
      />
    );
  } else {
    input = (
      <Input
        id={fieldPathId.$id}
        aria-label={label}
        type="number"
        className="h-7 px-2 text-xs"
        step={kind === 'integer' ? 1 : 'any'}
        value={typeof formData === 'number' ? String(formData) : ''}
        disabled={locked}
        onChange={(event) => {
          const text = event.target.value;
          // A number input accepts 1e3. A fraction in an integer field
          // stays as typed, and the step check reports it.
          const number = Number(text);
          send(text === '' || Number.isNaN(number) ? undefined : number);
        }}
      />
    );
  }

  return (
    <div className="space-y-1">
      <FieldLabel
        label={label}
        required={required}
        description={schema.description}
      />
      <div className="flex items-center gap-1">
        <ModeToggle
          modes={VALUE_MODES}
          mode={mode}
          disabled={locked}
          onChange={pick}
        />
        <div className="min-w-0 flex-1">{input}</div>
      </div>
      {mode === 'reference' &&
      getUiOptions(uiSchema)[REFERENCE_AS_TEXT_OPTION] === true ? (
        <ReferenceAsTextNote />
      ) : null}
    </div>
  );
}

/**
 * rjsf field for a property without a type, such as the `data` input of
 * `jq.filter`. A string value (or no value) takes a value or a reference;
 * another value shows as JSON and is edited in the YAML section.
 */
export function FreeValueField(props: FieldProps): ReactElement {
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
  const editable = formData === undefined || typeof formData === 'string';
  return (
    <div className="space-y-1">
      <FieldLabel
        label={label}
        required={required}
        description={schema.description}
      />
      {editable ? (
        <ReferenceInput
          id={fieldPathId.$id}
          aria-label={label}
          value={formData ?? ''}
          candidates={contextCandidates(registry.formContext)}
          disabled={Boolean(disabled || readonly)}
          onChange={(text) =>
            onChange(text === '' ? undefined : text, fieldPathId.path)
          }
        />
      ) : (
        <>
          <pre className="max-h-24 overflow-auto rounded bg-muted p-1 text-xs">
            {JSON.stringify(formData, null, 2)}
          </pre>
          <p className="text-xs text-muted-foreground">
            <I18nText text="Edit this field in YAML" />
          </p>
        </>
      )}
    </div>
  );
}

/**
 * rjsf field for a string that suggests the listed values of its union (see
 * `suggestedValues`) and takes any other text, such as a provider name that
 * is built-in or custom.
 */
export function SuggestedTextField(props: FieldProps): ReactElement {
  const {
    formData,
    onChange,
    fieldPathId,
    disabled,
    readonly,
    schema,
    name,
    required,
  } = props;
  const label = schema.title ?? name;
  return (
    <div className="space-y-1">
      <FieldLabel
        label={label}
        required={required}
        description={schema.description}
      />
      <AutocompleteInput
        id={fieldPathId.$id}
        aria-label={label}
        value={typeof formData === 'string' ? formData : ''}
        suggestions={suggestedValues(schema) ?? []}
        disabled={Boolean(disabled || readonly)}
        className="h-7 px-2 text-xs"
        onValueChange={(text) =>
          onChange(text === '' ? undefined : text, fieldPathId.path)
        }
      />
    </div>
  );
}
