// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { FieldProps } from '@rjsf/utils';
import { useId, useLayoutEffect, useRef, type ReactElement } from 'react';
import { ReferenceInput } from '@/features/visual-editor/references';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nText } from '@/i18n/I18nText';
import { findReferenceTokens } from '../../references/tokens';
import { SearchPicker, WaitingTrigger } from '../SearchPicker';
import { contextConnections } from './ConnectionField';
import { textOf, useFocusWithin } from './mcpFieldParts';
import { FieldWarnings, PlainField } from './modelParts';
import {
  effortLevels,
  effortWarnings,
  modelAliases,
  modelWarnings,
  usableChoice,
  useModelStep,
  type CatalogModel,
  type ModelStep,
} from './modelStep';
import { contextCandidates } from './ReferenceTextWidget';
import { fieldTitle, FieldLabel, SELECT_CLASS } from './ValueOrReference';

/** Whether the step takes a model connection, own or inherited. */
function takesConnection(step: ModelStep | null): step is ModelStep {
  return step !== null && step.consumer !== null && step.connection !== '';
}

/**
 * A line of the model list: a catalog model, an alias of the CLI, the
 * value, or a typed ID.
 */
type ModelRow =
  | { kind: 'listed'; model: CatalogModel }
  | { kind: 'alias'; id: string }
  | { kind: 'current'; id: string }
  | { kind: 'typed'; id: string };

function rowId(row: ModelRow): string {
  return row.kind === 'listed' ? row.model.id : row.id;
}

/** A model's display name, and its ID beside it when the two differ. */
function ModelLine({ row }: { row: ModelRow }): ReactElement {
  if (row.kind === 'typed') {
    return (
      <span className="min-w-0 flex-1 truncate text-foreground">
        <I18nText text="Use the name {name}" values={{ name: row.id }} />
      </span>
    );
  }
  const id = rowId(row);
  const name = row.kind === 'listed' ? (row.model.displayName ?? id) : id;
  return (
    <>
      <span
        className="min-w-0 truncate font-medium text-foreground"
        title={name}
      >
        {name}
      </span>
      {name !== id ? (
        <span
          className="min-w-0 flex-1 truncate text-muted-foreground"
          title={id}
        >
          {id}
        </span>
      ) : null}
    </>
  );
}

/**
 * The models of the step's connection by display name, then the aliases of
 * its CLI. A pick writes the model ID or the alias. A value that neither
 * lists stays first until another one is picked, and a typed ID or
 * reference can be used as it is.
 */
function ModelPicker({
  id,
  labelId,
  value,
  models,
  aliases,
  placeholder,
  locked,
  describedBy,
  onChange,
}: {
  id: string;
  labelId: string;
  value: string;
  models: CatalogModel[];
  aliases: string[];
  placeholder: string;
  locked: boolean;
  describedBy?: string;
  onChange(value: string | undefined): void;
}): ReactElement {
  const { ts } = useI18n();
  const valueId = useId();
  const listed = models.find((model) => model.id === value);
  const current: ModelRow | null = !value
    ? null
    : listed
      ? { kind: 'listed', model: listed }
      : aliases.includes(value)
        ? { kind: 'alias', id: value }
        : { kind: 'current', id: value };
  return (
    <SearchPicker<ModelRow>
      id={id}
      label={{ by: `${labelId} ${valueId}` }}
      value={
        <span id={valueId} className="flex min-w-0 flex-1 items-center gap-2">
          {current ? (
            <ModelLine row={current} />
          ) : (
            <span className="truncate text-muted-foreground">
              {placeholder}
            </span>
          )}
        </span>
      }
      disabled={locked}
      describedBy={describedBy}
      searchLabel={ts('Search models')}
      listLabel={ts('Models')}
      search={(query) => {
        const text = query.trim();
        const needle = text.toLowerCase();
        const rows: ModelRow[] = [];
        if (
          current?.kind === 'current' &&
          value.toLowerCase().includes(needle)
        ) {
          rows.push(current);
        }
        for (const model of models) {
          if (
            `${model.displayName ?? ''}\n${model.id}`
              .toLowerCase()
              .includes(needle)
          ) {
            rows.push({ kind: 'listed', model });
          }
        }
        for (const alias of aliases) {
          if (alias.toLowerCase().includes(needle)) {
            rows.push({ kind: 'alias', id: alias });
          }
        }
        if (
          text &&
          text !== value &&
          !models.some((m) => m.id === text) &&
          !aliases.includes(text)
        ) {
          rows.push({ kind: 'typed', id: text });
        }
        return rows;
      }}
      rowKey={(row) => `${row.kind}:${rowId(row)}`}
      renderRow={(row) => <ModelLine row={row} />}
      isCurrent={(row) => rowId(row) === value}
      onPick={(row) => {
        if (rowId(row) !== value) {
          onChange(rowId(row));
        }
      }}
      rowClassName="h-7"
      noMatch={<I18nText text="No matching models" />}
      clear={
        value
          ? { label: ts('Clear the model'), onClear: () => onChange(undefined) }
          : undefined
      }
    />
  );
}

/**
 * rjsf field for the `model` of a step of the Model section (Spec 093 Step
 * Forms). While the step takes a model connection, it suggests the models
 * of the connection's catalog by display name and the CLI's aliases, and
 * warns of a model that
 * the catalog or `allowed_models` lacks. A reference, a model without a
 * catalog, and the text box while it has the focus take text; a picked
 * reference moves the focus to the text box. A step that takes no
 * connection, and a model list, keep the field of the schema.
 */
export function ModelField(props: FieldProps): ReactElement {
  const { formData, onChange, fieldPathId, disabled, readonly, registry } =
    props;
  const { ts } = useI18n();
  const typing = useFocusWithin<HTMLDivElement>();
  const step = useModelStep(props, contextConnections(registry.formContext));
  const warningsId = useId();
  // A reference picked from the list is edited in the text box that
  // replaces the list, which takes the focus once it renders.
  const focusText = useRef(false);
  const controlId = fieldPathId.$id;
  useLayoutEffect(() => {
    const control = document.getElementById(controlId);
    if (
      focusText.current &&
      (control instanceof HTMLInputElement ||
        control instanceof HTMLTextAreaElement)
    ) {
      focusText.current = false;
      control.focus();
    }
  });
  const isText =
    formData === undefined ||
    typeof formData === 'string' ||
    typeof formData === 'number';
  if (!takesConnection(step) || !isText) {
    return <PlainField {...props} />;
  }
  const label = fieldTitle(props);
  const labelId = `${fieldPathId.$id}__label`;
  const locked = Boolean(disabled || readonly);
  const value = textOf(formData);
  const send = (next: string | undefined) => onChange(next, fieldPathId.path);
  const models = usableChoice(step)?.models ?? [];
  const aliases = usableChoice(step) ? modelAliases(step) : [];
  const placeholder = step.inheritedModel
    ? ts('Namespace default model ({model})', { model: step.inheritedModel })
    : ts('Choose a model');
  const warnings = modelWarnings(step);
  const describedBy = warnings.length > 0 ? warningsId : undefined;
  const pick = (next: string | undefined) => {
    focusText.current =
      next !== undefined && findReferenceTokens(next).length > 0;
    send(next);
  };

  let control: ReactElement;
  if (step.choices.state === 'loading') {
    control = (
      <WaitingTrigger
        id={fieldPathId.$id}
        labelId={labelId}
        value={value}
        waiting={<I18nText text="Loading models…" />}
      />
    );
  } else if (
    models.length + aliases.length > 0 &&
    !typing.focused &&
    findReferenceTokens(value).length === 0
  ) {
    control = (
      <ModelPicker
        id={fieldPathId.$id}
        labelId={labelId}
        value={value}
        models={models}
        aliases={aliases}
        placeholder={placeholder}
        locked={locked}
        describedBy={describedBy}
        onChange={pick}
      />
    );
  } else {
    control = (
      <div ref={typing.ref} onFocus={typing.onFocus} onBlur={typing.onBlur}>
        <ReferenceInput
          id={fieldPathId.$id}
          aria-label={label}
          aria-describedby={describedBy}
          value={value}
          placeholder={placeholder}
          candidates={contextCandidates(registry.formContext)}
          disabled={locked}
          onChange={(text) => send(text === '' ? undefined : text)}
        />
      </div>
    );
  }
  return (
    <div className="space-y-1">
      <FieldLabel
        id={labelId}
        label={label}
        required={props.required}
        description={props.schema.description}
      />
      {control}
      <FieldWarnings id={warningsId} warnings={warnings} />
    </div>
  );
}

// The option of a value that the levels lack; the others are the levels.
const KEPT_LEVEL = '\u0000kept';

/**
 * rjsf field for the `effort` of a CLI step of the Model section: the
 * levels that both the CLI and the step's model accept, and a warning for
 * a level that the model's catalog entry lacks. A value that the levels
 * lack shows as its own option. A step that takes no connection, and a
 * step whose choices failed to load, keep the field of the schema.
 */
export function EffortField(props: FieldProps): ReactElement {
  const { formData, onChange, fieldPathId, disabled, readonly, registry } =
    props;
  const { ts } = useI18n();
  const step = useModelStep(props, contextConnections(registry.formContext));
  const warningsId = useId();
  if (
    !takesConnection(step) ||
    step.choices.state === 'plain' ||
    step.choices.state === 'failed'
  ) {
    return <PlainField {...props} />;
  }
  const label = fieldTitle(props);
  const labelId = `${fieldPathId.$id}__label`;
  const value = textOf(formData);
  const levels = effortLevels(step);
  const kept = value !== '' && !levels.includes(value) ? value : undefined;
  const warnings = effortWarnings(step);

  const control =
    step.choices.state === 'loading' ? (
      <WaitingTrigger
        id={fieldPathId.$id}
        labelId={labelId}
        value={value}
        waiting={<I18nText text="Loading models…" />}
      />
    ) : (
      <select
        id={fieldPathId.$id}
        aria-labelledby={labelId}
        aria-describedby={warnings.length > 0 ? warningsId : undefined}
        className={SELECT_CLASS}
        value={kept === undefined ? value : KEPT_LEVEL}
        disabled={Boolean(disabled || readonly)}
        onChange={(event) => {
          const picked = event.target.value;
          if (picked === KEPT_LEVEL) return;
          onChange(picked === '' ? undefined : picked, fieldPathId.path);
        }}
      >
        <option value="">{ts('Not set')}</option>
        {kept === undefined ? null : <option value={KEPT_LEVEL}>{kept}</option>}
        {levels.map((level) => (
          <option key={level} value={level}>
            {level}
          </option>
        ))}
      </select>
    );
  return (
    <div className="space-y-1">
      <FieldLabel
        id={labelId}
        label={label}
        required={props.required}
        description={props.schema.description}
      />
      {control}
      <FieldWarnings id={warningsId} warnings={warnings} />
    </div>
  );
}
