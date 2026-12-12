// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { getUiOptions, type FieldProps, type UiSchema } from '@rjsf/utils';
import { ChevronDown, ExternalLink, Plus, PlugZap } from 'lucide-react';
import {
  useCallback,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type ReactElement,
} from 'react';
import { Link } from 'react-router-dom';
import { ConnectionStatus } from '@/api/v1/schema';
import { Badge } from '@/components/ui/badge';
import { Input } from '@/components/ui/input';
import { Spinner } from '@/components/ui/spinner';
import { useProjects, useRequestProject } from '@/contexts/ProjectContext';
import {
  connectionFits,
  NO_CONNECTIONS,
  type ConnectionUse,
  type EditorConnectionHint,
  type EditorConnections,
} from '@/features/dags/components/dag-editor/connectionSchema';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nTemplate } from '@/i18n/I18nTemplate';
import { I18nText } from '@/i18n/I18nText';
import { projectLink } from '@/lib/project';
import { cn } from '@/lib/utils';
import {
  ConnectionStatusBadge,
  connectionPath,
  connectRoute,
  GLOBAL_WORKSPACE,
  PROVIDER_LABELS,
  useConnectionAccess,
} from '@/pages/connections/shared';
import {
  PICKER_TRIGGER_CLASS,
  SearchPicker,
  type SearchPickerHandle,
} from '../SearchPicker';
import {
  useConnectionActions,
  type ConnectionActions,
  type ReadyConnections,
} from './ConnectionActions';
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

const LINK_CLASS = 'text-primary hover:underline';
const LINE_CLASS = 'flex flex-wrap items-center gap-x-3 gap-y-0.5 text-xs';
const ACTION_CLASS =
  'inline-flex items-center gap-1 text-primary hover:underline disabled:pointer-events-none disabled:opacity-50';

/** Why a user who cannot manage the connections has no action on them. */
function ManagersOnly(): ReactElement {
  const { enabled: projects } = useProjects();
  return (
    <I18nText
      text={
        projects
          ? 'Only a manager of this project adds or reconnects connections.'
          : 'Only a manager of this workspace adds or reconnects connections.'
      }
    />
  );
}

/**
 * The command that adds a model connection where the DAG reads its
 * connections: in its project while projects are on, else in its
 * workspace, which the CLI takes as global when the flag is left out.
 */
function addModelCommand(workspace: string, project: string): string {
  const command = 'dagu connection add model';
  if (project) {
    return `${command} --project ${project}`;
  }
  return workspace === GLOBAL_WORKSPACE
    ? command
    : `${command} --workspace ${workspace}`;
}

/**
 * The line under the trigger for a connection that is not connected: the
 * action that connects it, while it has one, a link to its page, and why it
 * is not connected. Every action closes the list first, so the trigger
 * gets the focus back. The controls name the connection, since the lines
 * of two connections can show at once.
 */
function ConnectLine({
  connection,
  message,
  actions,
  page,
}: {
  connection: EditorConnectionHint;
  /** What precedes the action, if anything. */
  message?: ReactElement;
  actions: ConnectionActions;
  page: string;
}): ReactElement {
  const { ts } = useI18n();
  const { name } = connection;
  const fetching = actions.fetching === name;
  const problem =
    actions.problem?.name === name ? actions.problem.message : null;
  const pending = connection.status === ConnectionStatus.pending;
  return (
    <div className="space-y-0.5 text-xs">
      <p className={LINE_CLASS}>
        {message}
        {connectRoute(connection) === null ? (
          // A broken connection is added again, and one that holds its own
          // credential changes its settings: both on its page.
          <Link
            to={page}
            target="_blank"
            rel="noreferrer"
            className={LINK_CLASS}
          >
            <I18nText text="Open the connection to fix it" />
          </Link>
        ) : (
          <>
            <button
              type="button"
              disabled={fetching}
              aria-label={ts(pending ? 'Connect {name}' : 'Reconnect {name}', {
                name,
              })}
              onClick={() => actions.connect(connection)}
              className={ACTION_CLASS}
            >
              {fetching ? (
                <Spinner className="size-3" />
              ) : (
                <PlugZap className="size-3" aria-hidden />
              )}
              <I18nText text={pending ? 'Connect' : 'Reconnect'} />
            </button>
            <Link
              to={page}
              target="_blank"
              rel="noreferrer"
              aria-label={ts('Open connection {name}', { name })}
              className={cn(ACTION_CLASS, 'text-muted-foreground')}
            >
              <ExternalLink className="size-3" aria-hidden />
              <I18nText text="Open connection" />
            </Link>
          </>
        )}
      </p>
      {problem ? (
        <p role="alert" className="break-words text-destructive">
          {problem}
        </p>
      ) : (
        connection.statusReason && (
          <p className="break-words text-muted-foreground">
            {connection.statusReason}
          </p>
        )
      )}
    </div>
  );
}

/**
 * The line under the trigger for a connection that the wizard added for
 * the field and that the field does not have yet: why, and what finishes
 * it. The field takes the connection once the list shows it connected.
 */
function AddedLine({
  name,
  list,
  actions,
  page,
}: {
  name: string;
  list: EditorConnectionHint[];
  actions: ConnectionActions;
  page: string;
}): ReactElement | null {
  const listed = list.find((connection) => connection.name === name);
  if (listed) {
    return listed.status === ConnectionStatus.connected ? null : (
      <ConnectLine
        connection={listed}
        message={
          <span className="text-muted-foreground">
            <I18nText
              text="{name} was added but is not connected yet."
              values={{ name }}
            />
          </span>
        }
        actions={actions}
        page={page}
      />
    );
  }
  return (
    <p className={cn(LINE_CLASS, 'text-muted-foreground')}>
      {actions.reading ? (
        <>
          <Spinner className="size-3" />
          <I18nText text="Loading connections…" />
        </>
      ) : (
        <>
          <I18nText
            text="{name} was added but is not listed yet."
            values={{ name }}
          />
          <button
            type="button"
            onClick={actions.readAgain}
            className={ACTION_CLASS}
          >
            <I18nText text="Try again" />
          </button>
        </>
      )}
    </p>
  );
}

interface ConnectionPickerProps {
  id: string;
  labelId: string;
  value: string;
  use: ConnectionUse;
  /** The pattern of a connection name, for a name that the list lacks. */
  pattern: RegExp | null;
  connections: ReadyConnections;
  locked: boolean;
  onChange(value: string | undefined): void;
}

/**
 * The connections that the field can use, each with its provider, account
 * and status. A value that the field cannot use stays first in the list
 * until another one is picked. A user who can manage the connections adds
 * one from the list, and connects or reconnects the value under the
 * trigger, in dialogs over the editor. Links to the connection pages open
 * in a new tab of the editor's project. Either way the draft stays open.
 */
function ConnectionPicker({
  id,
  labelId,
  value,
  use,
  pattern,
  connections,
  locked,
  onChange,
}: ConnectionPickerProps): ReactElement {
  const { ts } = useI18n();
  const valueId = useId();
  const project = useRequestProject();
  const { workspace, list } = connections;
  const { canManage } = useConnectionAccess(workspace);
  const manages = canManage && !locked;
  const picker = useRef<SearchPickerHandle>(null);
  const actions = useConnectionActions({
    use,
    connections,
    value,
    picker,
    select: onChange,
  });
  const page = (name: string) =>
    projectLink(connectionPath(name, workspace), project);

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
    current?.kind === 'listed' &&
    current.connection.status !== ConnectionStatus.connected
      ? current.connection
      : null;

  let fix: ReactElement | null = null;
  if (attention && manages) {
    fix = (
      <ConnectLine
        connection={attention}
        actions={actions}
        page={page(attention.name)}
      />
    );
  } else if (attention && canManage) {
    fix = (
      <Link
        to={page(attention.name)}
        target="_blank"
        rel="noreferrer"
        className={cn(LINK_CLASS, 'block text-xs')}
      >
        <I18nText text="Open the connection to fix it" />
      </Link>
    );
  } else if (attention && !locked) {
    fix = (
      <p className="text-xs text-muted-foreground">
        <ManagersOnly />
      </p>
    );
  }
  // An added connection that the field already names has the line of the
  // value, once the list names it too.
  const addedLine =
    manages && actions.added && actions.added !== attention?.name ? (
      <AddedLine
        name={actions.added}
        list={list}
        actions={actions}
        page={page(actions.added)}
      />
    ) : null;

  return (
    <>
      {/* Says that a connection connected in place, without a dialog. */}
      <p role="status" className="sr-only">
        {actions.announcement}
      </p>
      <SearchPicker<Choice>
        ref={picker}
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
          <>
            {usable.length === 0 && (
              <p className="px-2 py-1 text-xs text-muted-foreground">
                <I18nText text="No connection that this field can use yet." />
                {!canManage && (
                  <>
                    {' '}
                    <ManagersOnly />
                  </>
                )}
              </p>
            )}
            {canManage && (
              <div
                className={cn(
                  'mt-1',
                  usable.length > 0 && 'border-t border-border pt-1'
                )}
              >
                {actions.canAdd ? (
                  <button
                    type="button"
                    onClick={actions.add}
                    className="flex h-7 w-full items-center gap-2 rounded px-2 text-xs text-primary hover:bg-muted"
                  >
                    <Plus className="size-3" aria-hidden />
                    <I18nText text="New connection" />
                  </button>
                ) : (
                  // The wizard adds no model connection; the CLI does.
                  <p className="break-words px-2 py-1 text-xs text-muted-foreground">
                    <I18nTemplate
                      text="Add a model connection with {command}."
                      values={{
                        command: (
                          <code>{addModelCommand(workspace, project)}</code>
                        ),
                      }}
                    />
                  </p>
                )}
              </div>
            )}
          </>
        }
        belowTrigger={
          fix || addedLine ? (
            <>
              {fix}
              {addedLine}
            </>
          ) : undefined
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
      {actions.dialogs}
    </>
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
 * while it has the focus; a failed list can be read again. A cleared field
 * sends no value, so the key leaves the step.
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
  // Try again leaves once the list that it reads loads. When it had the
  // focus, the control takes it, rather than the page.
  const refocus = useRef(false);
  const onReadAgainLeave = useCallback((focused: boolean) => {
    refocus.current = focused;
  }, []);
  const controlId = fieldPathId.$id;
  useLayoutEffect(() => {
    if (refocus.current) {
      refocus.current = false;
      document.getElementById(controlId)?.focus();
    }
  });

  let control: ReactElement;
  if (connections.state === 'ready' && !typing) {
    control = (
      <ConnectionPicker
        id={fieldPathId.$id}
        labelId={labelId}
        value={value}
        use={use}
        pattern={pattern}
        connections={connections}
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
      {connections.state === 'failed' && (
        <ReadAgain
          refresh={connections.refresh}
          onLeave={onReadAgainLeave}
        />
      )}
    </div>
  );
}

/**
 * Says that the list failed to load, and reads it again on request. While
 * it reads, the button stays focusable, so the focus stays on it; as the
 * line leaves, it tells onLeave whether the button had the focus.
 */
function ReadAgain({
  refresh,
  onLeave,
}: {
  refresh(): Promise<void>;
  onLeave(focused: boolean): void;
}): ReactElement {
  const [reading, setReading] = useState(false);
  const button = useRef<HTMLButtonElement>(null);
  // A layout cleanup runs while the button is still in the page.
  useLayoutEffect(() => {
    const element = button.current;
    return () => onLeave(element !== null && element === document.activeElement);
  }, [onLeave]);
  return (
    <p className={cn(LINE_CLASS, 'text-muted-foreground')}>
      <I18nText text="Couldn't load the connections." />
      <button
        ref={button}
        type="button"
        aria-disabled={reading || undefined}
        onClick={() => {
          if (reading) return;
          setReading(true);
          void refresh().finally(() => setReading(false));
        }}
        className={cn(ACTION_CLASS, reading && 'pointer-events-none opacity-50')}
      >
        {reading && <Spinner className="size-3" />}
        <I18nText text="Try again" />
      </button>
    </p>
  );
}
