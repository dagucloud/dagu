// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { getUiOptions, type FieldProps, type UiSchema } from '@rjsf/utils';
import { ChevronDown } from 'lucide-react';
import { useId, useMemo, useState, type ReactElement } from 'react';
import { Link } from 'react-router-dom';
import { ConnectionStatus } from '@/api/v1/schema';
import { Badge } from '@/components/ui/badge';
import { Input } from '@/components/ui/input';
import { useRequestProject } from '@/contexts/ProjectContext';
import {
  connectionFits,
  NO_CONNECTIONS,
  type ConnectionUse,
  type EditorConnectionHint,
  type EditorConnections,
} from '@/features/dags/components/dag-editor/connectionSchema';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nText } from '@/i18n/I18nText';
import { projectLink } from '@/lib/project';
import {
  ConnectionStatusBadge,
  connectionPath,
  connectionsPath,
  PROVIDER_LABELS,
  useConnectionAccess,
} from '@/pages/connections/shared';
import { PICKER_TRIGGER_CLASS, SearchPicker } from '../SearchPicker';
import { FieldLabel } from './ValueOrReference';

const USE_OPTION = 'connectionUse';

/** The uiSchema entry of a connection field whose config gives it to use. */
export function connectionUiSchema(use: ConnectionUse): UiSchema {
  return { 'ui:field': 'Connection', 'ui:options': { [USE_OPTION]: use } };
}

/** Connections of the `formContext` of the parameters form. */
export function contextConnections(formContext: unknown): EditorConnections {
  return (
    (formContext as { connections?: EditorConnections } | undefined)
      ?.connections ?? NO_CONNECTIONS
  );
}

/** A line of the list: a connection, the value as it is, or a typed name. */
type Choice =
  | { kind: 'listed'; connection: EditorConnectionHint }
  | { kind: 'current'; name: string; connection?: EditorConnectionHint }
  | { kind: 'typed'; name: string };

function choiceName(choice: Choice): string {
  return choice.kind === 'listed' ? choice.connection.name : choice.name;
}

function providerLabel(connection: EditorConnectionHint): string {
  // A provider that a newer server adds shows as it is named.
  return PROVIDER_LABELS[connection.provider] ?? connection.provider;
}

function matches(connection: EditorConnectionHint, needle: string): boolean {
  return [connection.name, connection.account ?? '', providerLabel(connection)]
    .join('\n')
    .toLowerCase()
    .includes(needle);
}

/**
 * The lines of the list for query: the current value when the field cannot
 * use it, the usable connections that match, and the typed name when it is
 * a valid name that no connection has.
 */
function choicesFor(
  current: Choice | null,
  usable: EditorConnectionHint[],
  list: EditorConnectionHint[],
  query: string,
  pattern: RegExp | null
): Choice[] {
  const text = query.trim();
  const needle = text.toLowerCase();
  const choices: Choice[] = [];
  if (
    current?.kind === 'current' &&
    current.name.toLowerCase().includes(needle)
  ) {
    choices.push(current);
  }
  for (const connection of usable) {
    if (matches(connection, needle)) {
      choices.push({ kind: 'listed', connection });
    }
  }
  if (
    text &&
    pattern?.test(text) &&
    !list.some((connection) => connection.name === text) &&
    (current === null || choiceName(current) !== text)
  ) {
    choices.push({ kind: 'typed', name: text });
  }
  return choices;
}

/**
 * A line's name and what describes it. Every line keeps one height, so a
 * long name or account is cut short and shows whole on hover.
 */
function NameLine({
  name,
  detail,
}: {
  name: string;
  detail?: string;
}): ReactElement {
  return (
    <>
      <span
        className="min-w-0 truncate font-medium text-foreground"
        title={name}
      >
        {name}
      </span>
      <span
        className="min-w-0 flex-1 truncate text-muted-foreground"
        title={detail}
      >
        {detail}
      </span>
    </>
  );
}

function ChoiceLine({ choice }: { choice: Choice }): ReactElement {
  switch (choice.kind) {
    case 'listed': {
      const { connection } = choice;
      return (
        <>
          <NameLine
            name={connection.name}
            detail={[providerLabel(connection), connection.account]
              .filter(Boolean)
              .join(' · ')}
          />
          <ConnectionStatusBadge status={connection.status} />
        </>
      );
    }
    case 'current':
      // A connection of another provider, or a name that the list lacks.
      return (
        <>
          <NameLine
            name={choice.name}
            detail={choice.connection && providerLabel(choice.connection)}
          />
          <Badge variant="warning">
            <I18nText
              text={
                choice.connection ? 'Not for this field' : 'Unknown connection'
              }
            />
          </Badge>
        </>
      );
    case 'typed':
      return (
        <span className="min-w-0 flex-1 truncate text-foreground">
          <I18nText text="Use the name {name}" values={{ name: choice.name }} />
        </span>
      );
  }
}

interface ConnectionPickerProps {
  id: string;
  labelId: string;
  value: string;
  use: ConnectionUse;
  /** The pattern of a connection name, for a name that the list lacks. */
  pattern: RegExp | null;
  workspace: string;
  list: EditorConnectionHint[];
  locked: boolean;
  onChange(value: string | undefined): void;
}

/**
 * The connections that the field can use, each with its provider, account
 * and status. A value that the field cannot use stays first in the list
 * until another one is picked. The links to the connection pages, for a
 * user who can manage connections, open in a new tab of the editor's
 * project, so that the draft stays open.
 */
function ConnectionPicker({
  id,
  labelId,
  value,
  use,
  pattern,
  workspace,
  list,
  locked,
  onChange,
}: ConnectionPickerProps): ReactElement {
  const { ts } = useI18n();
  const valueId = useId();
  const project = useRequestProject();
  const { canManage } = useConnectionAccess(workspace);

  const usable = list.filter((connection) =>
    connectionFits(use, connection.provider)
  );
  const named = list.find((connection) => connection.name === value);
  const current: Choice | null = !value
    ? null
    : named && connectionFits(use, named.provider)
      ? { kind: 'listed', connection: named }
      : { kind: 'current', name: value, connection: named };
  const attention =
    canManage &&
    current?.kind === 'listed' &&
    current.connection.status !== ConnectionStatus.connected;

  return (
    <div className="space-y-1">
      <SearchPicker<Choice>
        id={id}
        label={{ by: `${labelId} ${valueId}` }}
        value={
          <span id={valueId} className="flex min-w-0 flex-1 items-center gap-2">
            {current ? (
              <ChoiceLine choice={current} />
            ) : (
              <span className="truncate text-muted-foreground">
                <I18nText text="Choose a connection" />
              </span>
            )}
          </span>
        }
        disabled={locked}
        searchLabel={ts('Search connections')}
        listLabel={ts('Connections')}
        search={(query) => choicesFor(current, usable, list, query, pattern)}
        rowKey={(choice) => `${choice.kind}:${choiceName(choice)}`}
        renderRow={(choice) => <ChoiceLine choice={choice} />}
        isCurrent={(choice) => choiceName(choice) === value}
        onPick={(choice) => {
          if (choiceName(choice) !== value) {
            onChange(choiceName(choice));
          }
        }}
        rowClassName="h-7"
        noMatch={
          usable.length > 0 ? <I18nText text="No matching connections" /> : null
        }
        footer={
          usable.length === 0 ? (
            <p className="px-2 py-1 text-xs text-muted-foreground">
              <I18nText text="No connection that this field can use yet." />
              {canManage && (
                <>
                  {' '}
                  <Link
                    to={projectLink(connectionsPath(workspace), project)}
                    target="_blank"
                    rel="noreferrer"
                    className="text-primary hover:underline"
                  >
                    <I18nText text="Open Connections" />
                  </Link>
                </>
              )}
            </p>
          ) : null
        }
        clear={
          value
            ? {
                label: ts('Clear the connection'),
                onClear: () => onChange(undefined),
              }
            : undefined
        }
      />
      {attention && (
        <Link
          to={projectLink(connectionPath(value, workspace), project)}
          target="_blank"
          rel="noreferrer"
          className="block text-xs text-primary hover:underline"
        >
          <I18nText text="Open the connection to fix it" />
        </Link>
      )}
    </div>
  );
}

/** The picker's trigger while the list loads: it shows the value and waits. */
function LoadingTrigger({
  id,
  labelId,
  value,
}: {
  id: string;
  labelId: string;
  value: string;
}): ReactElement {
  const valueId = useId();
  return (
    <button
      id={id}
      type="button"
      disabled
      aria-busy
      aria-haspopup="listbox"
      aria-labelledby={`${labelId} ${valueId}`}
      className={PICKER_TRIGGER_CLASS}
    >
      <span id={valueId} className="truncate text-muted-foreground">
        {value || <I18nText text="Loading connections…" />}
      </span>
      <ChevronDown className="ml-auto size-3.5 shrink-0" aria-hidden />
    </button>
  );
}

/**
 * rjsf field for a field that names a connection: a picker of the listed
 * connections that the field can use (`connectionUiSchema`). While the list
 * loads, the picker shows the value and waits. While the editor has no
 * list, because connections are off, the DAG is on a remote node, or the
 * list failed, the field takes the name as text, and keeps the text box
 * while it has the focus. A cleared field sends no value, so the key leaves
 * the step.
 */
export function ConnectionField(props: FieldProps): ReactElement {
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
    uiSchema,
  } = props;
  const label = schema.title ?? name;
  const labelId = `${fieldPathId.$id}__label`;
  const locked = Boolean(disabled || readonly);
  const value =
    typeof formData === 'string'
      ? formData
      : formData === undefined || formData === null
        ? ''
        : String(formData);
  const send = (next: string | undefined) => onChange(next, fieldPathId.path);
  const connections = contextConnections(registry.formContext);
  const use = getUiOptions(uiSchema)[USE_OPTION] as ConnectionUse;
  const pattern = useMemo(
    () => (schema.pattern ? new RegExp(schema.pattern) : null),
    [schema.pattern]
  );
  // A list that arrives while the text box has the focus waits until the
  // focus leaves, so the control does not change under the cursor.
  const [typing, setTyping] = useState(false);

  let control: ReactElement;
  if (connections.state === 'ready' && !typing) {
    control = (
      <ConnectionPicker
        id={fieldPathId.$id}
        labelId={labelId}
        value={value}
        use={use}
        pattern={pattern}
        workspace={connections.workspace}
        list={connections.list}
        locked={locked}
        onChange={send}
      />
    );
  } else if (connections.state === 'loading' && !typing) {
    control = (
      <LoadingTrigger id={fieldPathId.$id} labelId={labelId} value={value} />
    );
  } else {
    control = (
      <Input
        id={fieldPathId.$id}
        aria-labelledby={labelId}
        className="h-7 px-2 text-xs"
        value={value}
        disabled={locked}
        onFocus={() => setTyping(true)}
        onBlur={() => setTyping(false)}
        onChange={(event) =>
          send(event.target.value === '' ? undefined : event.target.value)
        }
      />
    );
  }

  return (
    <div className="space-y-1">
      <FieldLabel
        id={labelId}
        label={label}
        required={required}
        description={schema.description}
      />
      {control}
    </div>
  );
}
