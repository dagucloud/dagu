// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { getUiOptions, type FieldProps, type UiSchema } from '@rjsf/utils';
import { Check, ChevronDown, X } from 'lucide-react';
import {
  useId,
  useMemo,
  useRef,
  useState,
  type FocusEvent,
  type KeyboardEvent,
  type ReactElement,
} from 'react';
import { Link } from 'react-router-dom';
import { ConnectionStatus } from '@/api/v1/schema';
import { Badge } from '@/components/ui/badge';
import { Input } from '@/components/ui/input';
import {
  connectionFits,
  NO_CONNECTIONS,
  type ConnectionUse,
  type EditorConnectionHint,
  type EditorConnections,
} from '@/features/dags/components/dag-editor/connectionSchema';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nText } from '@/i18n/I18nText';
import { cn } from '@/lib/utils';
import {
  ConnectionStatusBadge,
  connectionPath,
  connectionsPath,
  PROVIDER_LABELS,
} from '@/pages/connections/shared';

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

/** A connection that the field can use: name, provider, account, status. */
function ConnectionLine({
  connection,
}: {
  connection: EditorConnectionHint;
}): ReactElement {
  return (
    <>
      <span className="shrink-0 font-medium text-foreground">
        {connection.name}
      </span>
      <span className="min-w-0 flex-1 truncate text-muted-foreground">
        {[providerLabel(connection), connection.account]
          .filter(Boolean)
          .join(' · ')}
      </span>
      <ConnectionStatusBadge status={connection.status} />
    </>
  );
}

/**
 * A value that the field cannot use: a connection of another provider, or
 * a name that the list does not have.
 */
function OtherLine({
  name,
  connection,
}: {
  name: string;
  connection?: EditorConnectionHint;
}): ReactElement {
  return (
    <>
      <span className="shrink-0 font-medium text-foreground">{name}</span>
      <span className="min-w-0 flex-1 truncate text-muted-foreground">
        {connection ? providerLabel(connection) : null}
      </span>
      <Badge variant="warning">
        <I18nText
          text={connection ? 'Not for this field' : 'Unknown connection'}
        />
      </Badge>
    </>
  );
}

function ChoiceLine({ choice }: { choice: Choice }): ReactElement {
  switch (choice.kind) {
    case 'listed':
      return <ConnectionLine connection={choice.connection} />;
    case 'current':
      return <OtherLine name={choice.name} connection={choice.connection} />;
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
 * Button with the current connection; it opens a search box and the list
 * of the connections that the field can use. Arrow keys move in the list,
 * Enter picks the active line and Escape closes the list. A value that the
 * field cannot use stays first in the list until another one is picked.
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
  const listId = useId();
  const valueId = useId();
  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState('');
  const [active, setActive] = useState(0);
  const button = useRef<HTMLButtonElement>(null);

  const usable = list.filter((connection) =>
    connectionFits(use, connection.provider)
  );
  const named = list.find((connection) => connection.name === value);
  const current: Choice | null = !value
    ? null
    : named && connectionFits(use, named.provider)
      ? { kind: 'listed', connection: named }
      : { kind: 'current', name: value, connection: named };
  const choices = choicesFor(current, usable, list, query, pattern);

  const show = () => {
    const index = choices.findIndex((choice) => choiceName(choice) === value);
    setActive(Math.max(index, 0));
    setOpen(true);
  };
  const hide = () => {
    setOpen(false);
    setQuery('');
  };
  const close = () => {
    hide();
    button.current?.focus();
  };
  const pick = (choice: Choice | undefined) => {
    if (!choice) {
      return;
    }
    close();
    if (choiceName(choice) !== value) {
      onChange(choiceName(choice));
    }
  };

  const onKeyDown = (event: KeyboardEvent<HTMLInputElement>) => {
    if (event.nativeEvent.isComposing) return;
    if (event.key === 'ArrowDown') {
      event.preventDefault();
      setActive((index) => Math.min(index + 1, choices.length - 1));
    } else if (event.key === 'ArrowUp') {
      event.preventDefault();
      setActive((index) => Math.max(index - 1, 0));
    } else if (event.key === 'Enter') {
      event.preventDefault();
      pick(choices[active]);
    } else if (event.key === 'Escape') {
      event.preventDefault();
      close();
    }
  };

  // The list closes when the focus leaves the field, as by a click outside.
  const onBlur = (event: FocusEvent<HTMLDivElement>) => {
    if (open && !event.currentTarget.contains(event.relatedTarget as Node)) {
      hide();
    }
  };

  const attention =
    current?.kind === 'listed' &&
    current.connection.status !== ConnectionStatus.connected;

  return (
    <div className="space-y-1" onBlur={onBlur}>
      <div className="flex items-center gap-1">
        <button
          ref={button}
          id={id}
          type="button"
          disabled={locked}
          aria-haspopup="listbox"
          aria-expanded={open}
          aria-labelledby={`${labelId} ${valueId}`}
          onClick={() => (open ? close() : show())}
          onKeyDown={(event) => {
            if (
              !open &&
              (event.key === 'ArrowDown' || event.key === 'ArrowUp')
            ) {
              event.preventDefault();
              show();
            }
          }}
          className="flex h-7 min-w-0 flex-1 items-center gap-2 rounded-md border border-input bg-card px-2 text-left text-xs disabled:cursor-not-allowed disabled:opacity-50"
        >
          <span id={valueId} className="flex min-w-0 flex-1 items-center gap-2">
            {current ? (
              <ChoiceLine choice={current} />
            ) : (
              <span className="truncate text-muted-foreground">
                <I18nText text="Choose a connection" />
              </span>
            )}
          </span>
          <ChevronDown className="size-3.5 shrink-0" aria-hidden />
        </button>
        {value && !locked && (
          <button
            type="button"
            aria-label={ts('Clear the connection')}
            title={ts('Clear the connection')}
            onClick={() => {
              onChange(undefined);
              close();
            }}
            className="flex size-7 shrink-0 items-center justify-center rounded-md text-muted-foreground hover:bg-muted hover:text-foreground"
          >
            <X className="size-3.5" aria-hidden />
          </button>
        )}
      </div>
      {attention && (
        <Link
          to={connectionPath(value, workspace)}
          target="_blank"
          rel="noreferrer"
          className="block text-xs text-primary hover:underline"
        >
          <I18nText text="Open the connection to fix it" />
        </Link>
      )}
      {open && (
        <div className="rounded-md border border-border bg-card p-1 shadow-sm">
          <Input
            autoFocus
            className="h-7 px-2 text-xs"
            role="combobox"
            aria-label={ts('Search connections')}
            aria-controls={listId}
            aria-expanded
            aria-autocomplete="list"
            aria-activedescendant={
              choices[active] ? `${listId}-${active}` : undefined
            }
            placeholder={ts('Search connections')}
            value={query}
            onChange={(event) => {
              setQuery(event.target.value);
              setActive(0);
            }}
            onKeyDown={onKeyDown}
          />
          <ul
            id={listId}
            role="listbox"
            aria-label={ts('Connections')}
            className="mt-1 max-h-64 overflow-auto"
          >
            {choices.map((choice, index) => (
              <li
                key={`${choice.kind}:${choiceName(choice)}`}
                id={`${listId}-${index}`}
                role="option"
                aria-selected={index === active}
                onMouseDown={(event) => event.preventDefault()}
                onMouseEnter={() => setActive(index)}
                onClick={() => pick(choice)}
                className={cn(
                  'flex h-7 cursor-pointer items-center gap-2 rounded px-2 text-xs',
                  index === active && 'bg-muted'
                )}
              >
                <Check
                  className={cn(
                    'size-3 shrink-0',
                    choiceName(choice) !== value && 'invisible'
                  )}
                  aria-hidden
                />
                <ChoiceLine choice={choice} />
              </li>
            ))}
          </ul>
          {usable.length === 0 ? (
            <p className="px-2 py-1 text-xs text-muted-foreground">
              <I18nText text="No connection that this field can use yet." />{' '}
              <Link
                to={connectionsPath(workspace)}
                target="_blank"
                rel="noreferrer"
                className="text-primary hover:underline"
              >
                <I18nText text="Open Connections" />
              </Link>
            </p>
          ) : (
            choices.length === 0 && (
              <p className="px-2 py-1 text-xs text-muted-foreground">
                <I18nText text="No matching connections" />
              </p>
            )
          )}
        </div>
      )}
    </div>
  );
}

/**
 * rjsf field for a field that names a connection: a picker of the listed
 * connections that the field can use (`connectionUiSchema`), each with its
 * provider, account and status. While the editor has no list, because
 * connections are off, the DAG is on a remote node, or the list is loading
 * or failed, the field takes the name as text. A cleared field sends no
 * value, so the key leaves the step.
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

  return (
    <div className="space-y-1">
      <div className="text-xs font-medium text-foreground">
        <span id={labelId}>{label}</span>
        {required ? <span className="text-destructive"> *</span> : null}
      </div>
      {schema.description ? (
        <p className="text-xs text-muted-foreground">{schema.description}</p>
      ) : null}
      {connections.state === 'ready' ? (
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
      ) : (
        <Input
          id={fieldPathId.$id}
          aria-label={label}
          className="h-7 px-2 text-xs"
          value={value}
          disabled={locked}
          onChange={(event) =>
            send(event.target.value === '' ? undefined : event.target.value)
          }
        />
      )}
    </div>
  );
}
