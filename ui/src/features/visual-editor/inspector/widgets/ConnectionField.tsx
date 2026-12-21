// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { getUiOptions, type FieldProps, type UiSchema } from '@rjsf/utils';
import { ExternalLink, Plus, PlugZap } from 'lucide-react';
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
import {
  useNamespaces,
  useRequestNamespace,
} from '@/contexts/NamespaceContext';
import {
  connectionFits,
  NO_CONNECTIONS,
  type ConnectionUse,
  type EditorConnectionHint,
  type EditorConnections,
} from '@/features/dags/components/dag-editor/connectionSchema';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nText } from '@/i18n/I18nText';
import { namespaceLink } from '@/lib/namespace';
import { cn } from '@/lib/utils';
import {
  ConnectionStatusBadge,
  connectionPath,
  connectRoute,
  PROVIDER_LABELS,
  useConnectionAccess,
} from '@/pages/connections/shared';
import {
  SearchPicker,
  WaitingTrigger,
  type SearchPickerHandle,
} from '../SearchPicker';
import {
  useConnectionActions,
  type ConnectionActions,
  type ReadyConnections,
} from './ConnectionActions';
import type { InspectorFormContext } from './index';
import { FieldWarnings, PlainField } from './modelParts';
import {
  connectionWarnings,
  OLD_CHAT_KEYS,
  useModelStep,
  type Fallback,
  type ModelStep,
} from './modelStep';
import { fieldTitle, FieldLabel } from './ValueOrReference';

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

/** The `editAtOnce` of the form, which a form without it lacks. */
function contextEditAtOnce(
  formContext: unknown
): InspectorFormContext['editAtOnce'] | undefined {
  return (formContext as Partial<InspectorFormContext> | undefined)?.editAtOnce;
}

/**
 * A line of the list: what the step takes with no connection, a
 * connection, one that the step cannot use and why, the value as it is,
 * or a typed name.
 */
type Choice =
  | { kind: 'default'; text: string }
  | { kind: 'listed'; connection: EditorConnectionHint }
  | { kind: 'disabled'; connection: EditorConnectionHint; reason: string }
  | {
      kind: 'current';
      name: string;
      connection?: EditorConnectionHint;
      reason?: string;
    }
  | { kind: 'typed'; name: string };

function choiceName(choice: Choice): string {
  switch (choice.kind) {
    case 'default':
      return '';
    case 'listed':
    case 'disabled':
      return choice.connection.name;
    default:
      return choice.name;
  }
}

/**
 * What a connection field of a model step adds to its list. Only the
 * step's fresh model choices make a connection usable: none is while they
 * are read again.
 */
interface ModelPick {
  /**
   * The first line, what the step takes with no connection, or null when
   * the step needs one.
   */
  fallback: string | null;
  /** Whether the choices are fresh. */
  fresh: boolean;
  /** The connections that the step can use. */
  usable: ReadonlySet<string>;
  /** Why the step cannot use a connection, by name. */
  reasons: ReadonlyMap<string, string>;
}

/**
 * Whether a model step can use a connection: null while its choices are
 * stale or lack it.
 */
function modelAccepts(model: ModelPick, name: string): boolean | null {
  if (!model.fresh) {
    return null;
  }
  return model.usable.has(name) ? true : model.reasons.has(name) ? false : null;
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
 * The lines of the list for query: what a model step takes with no
 * connection, the current value when the field cannot use it, the usable
 * connections that match, those that a model step cannot use, and, but
 * for a model step, the typed name when it is a valid name that no
 * connection has.
 */
function choicesFor(
  current: Choice | null,
  usable: EditorConnectionHint[],
  list: EditorConnectionHint[],
  query: string,
  pattern: RegExp | null,
  model?: ModelPick
): Choice[] {
  const text = query.trim();
  const needle = text.toLowerCase();
  const choices: Choice[] = [];
  if (model?.fallback && model.fallback.toLowerCase().includes(needle)) {
    choices.push({ kind: 'default', text: model.fallback });
  }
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
  for (const connection of list) {
    const reason = model?.reasons.get(connection.name);
    if (
      reason &&
      connectionFits('model', connection.provider) &&
      matches(connection, needle)
    ) {
      choices.push({ kind: 'disabled', connection, reason });
    }
  }
  if (
    !model &&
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
    case 'default':
      return (
        <span className="min-w-0 flex-1 truncate text-muted-foreground">
          {choice.text}
        </span>
      );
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
          <ConnectionStatusBadge
            status={connection.status}
            provider={connection.provider}
          />
        </>
      );
    }
    case 'disabled':
      return <NameLine name={choice.connection.name} detail={choice.reason} />;
    case 'current':
      // A connection of another provider, one that the step cannot use, or
      // a name that the list lacks.
      return (
        <>
          <NameLine
            name={choice.name}
            detail={
              choice.reason ??
              (choice.connection && providerLabel(choice.connection))
            }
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
  const { enabled: namespaces } = useNamespaces();
  return (
    <I18nText
      text={
        namespaces
          ? 'Only a manager of this namespace adds or reconnects connections.'
          : 'Only a manager of this workspace adds or reconnects connections.'
      }
    />
  );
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
  /** For a model step: its first line and the connections it can use. */
  model?: ModelPick;
  /** The ids of the elements that describe the trigger, such as warnings. */
  describedBy?: string;
  onChange(value: string | undefined): void;
}

/**
 * The connections that the field can use, each with its provider, account
 * and status. A value that the field cannot use stays first in the list
 * until another one is picked. A user who can manage the connections adds
 * one from the list, and connects or reconnects the value under the
 * trigger, in dialogs over the editor. Links to the connection pages open
 * in a new tab of the editor's namespace. Either way the draft stays open.
 */
function ConnectionPicker({
  id,
  labelId,
  value,
  use,
  pattern,
  connections,
  locked,
  model,
  describedBy,
  onChange,
}: ConnectionPickerProps): ReactElement {
  const { ts } = useI18n();
  const valueId = useId();
  const namespace = useRequestNamespace();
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
    accepts: model ? (name) => modelAccepts(model, name) : undefined,
  });
  const page = (name: string) =>
    namespaceLink(connectionPath(name, workspace), namespace);

  const fits = (connection: EditorConnectionHint) =>
    connectionFits(use, connection.provider) &&
    (!model || model.usable.has(connection.name));
  const usable = list.filter(fits);
  const named = list.find((connection) => connection.name === value);
  const current: Choice | null = !value
    ? null
    : named && fits(named)
      ? { kind: 'listed', connection: named }
      : {
          kind: 'current',
          name: value,
          connection: named,
          reason: model?.reasons.get(value),
        };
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
                {model?.fallback ?? <I18nText text="Choose a connection" />}
              </span>
            )}
          </span>
        }
        disabled={locked}
        searchLabel={ts('Search connections')}
        listLabel={ts('Connections')}
        search={(query) =>
          choicesFor(current, usable, list, query, pattern, model)
        }
        rowKey={(choice) => `${choice.kind}:${choiceName(choice)}`}
        renderRow={(choice) => <ChoiceLine choice={choice} />}
        isCurrent={(choice) => choiceName(choice) === value}
        isDisabled={(choice) => choice.kind === 'disabled'}
        onPick={(choice) => {
          if (choiceName(choice) !== value) {
            onChange(choiceName(choice) || undefined);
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
            {canManage && actions.canAdd && (
              <div
                className={cn(
                  'mt-1',
                  usable.length > 0 && 'border-t border-border pt-1'
                )}
              >
                <button
                  type="button"
                  onClick={actions.add}
                  className="flex h-7 w-full items-center gap-2 rounded px-2 text-xs text-primary hover:bg-muted"
                >
                  <Plus className="size-3" aria-hidden />
                  <I18nText text="New connection" />
                </button>
              </div>
            )}
          </>
        }
        describedBy={describedBy}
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

/** The first line of a model step's list, by its fallback. */
function fallbackText(
  fallback: Fallback,
  ts: (text: string, values?: Record<string, string>) => string
): string | null {
  switch (fallback.kind) {
    case 'llm':
      return ts('Namespace default ({name})', { name: fallback.name });
    case 'sign-in':
      return ts("The CLI's own sign-in");
    case 'provider':
      return ts("No connection: the step's provider settings");
    case 'required':
      return null;
  }
}

function modelPickOf(
  step: ModelStep,
  ts: (text: string, values?: Record<string, string>) => string
): ModelPick {
  const usable = new Set<string>();
  const reasons = new Map<string, string>();
  const fresh = step.choices.state === 'ready' && step.choices.fresh;
  if (step.choices.state === 'ready') {
    for (const choice of step.choices.choices.connections) {
      if (choice.disabledReason) {
        reasons.set(choice.name, choice.disabledReason);
      } else if (fresh) {
        usable.add(choice.name);
      }
    }
  }
  return { fallback: fallbackText(step.fallback, ts), fresh, usable, reasons };
}

/**
 * rjsf field for a field that names a connection: a picker of the listed
 * connections that the field can use (`connectionUiSchema`). While the list
 * loads, the picker shows the value and waits. While the editor has no
 * list, because connections are off, the DAG is on a remote node, or the
 * list failed, the field takes the name as text, and keeps the text box
 * while it has the focus. A failed list can be read again, as can a list
 * whose read again failed, which shows the list read before. A cleared
 * field sends no value, so the key leaves the step.
 *
 * In the Model section of a step, the step's model choices decide the
 * list: it starts with what the step takes with no connection, offers the
 * connections that the choices let the step use, and lists the others
 * disabled, each with why. Without choices, the field takes the name as
 * text, and a failed read can be read again. A pick on a chat step
 * replaces its old keys in one edit; a chat step with a model list names
 * its connections in the list's entries, so its field is locked. A harness
 * step whose CLI has no adapter keeps the field of its schema.
 */
export function ConnectionField(props: FieldProps): ReactElement {
  const {
    formData,
    onChange,
    fieldPathId,
    disabled,
    readonly,
    schema,
    required,
    registry,
    uiSchema,
  } = props;
  const { ts } = useI18n();
  const label = fieldTitle(props);
  const warningsId = useId();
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
  const step = useModelStep(props, connections);
  // A pick of a connection on a chat step replaces its old keys, shown in
  // the form or not, in one edit. A cleared field keeps them.
  const editAtOnce = contextEditAtOnce(registry.formContext);
  const pick = (next: string | undefined) => {
    if (
      next === undefined ||
      step?.action !== 'chat.completion' ||
      !editAtOnce
    ) {
      send(next);
      return;
    }
    const parent = fieldPathId.path.slice(0, -1);
    editAtOnce([
      { path: fieldPathId.path, value: next },
      ...OLD_CHAT_KEYS.map((key) => ({
        path: [...parent, key],
        value: undefined,
      })),
    ]);
  };
  const use = getUiOptions(uiSchema)[USE_OPTION] as ConnectionUse;
  const pattern = useMemo(
    () => (schema.pattern ? new RegExp(schema.pattern) : null),
    [schema.pattern]
  );
  // A list that arrives while the text box has the focus waits until the
  // focus leaves, so the control does not change under the cursor.
  const [typing, setTyping] = useState(false);
  // Try again leaves once the list or the choices that it reads load. When
  // it had the focus, the control takes it, rather than the page.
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

  if (step?.consumer === null && step.action === 'harness.run') {
    return <PlainField {...props} />;
  }
  const warnings = step ? connectionWarnings(step, connections) : [];
  const describedBy = warnings.length > 0 ? warningsId : undefined;
  // A model step takes text, not the list, without its choices.
  const asText =
    typing ||
    step?.choices.state === 'plain' ||
    step?.choices.state === 'failed';

  let control: ReactElement;
  if (
    connections.state === 'ready' &&
    !asText &&
    step?.choices.state !== 'loading'
  ) {
    control = (
      <ConnectionPicker
        id={fieldPathId.$id}
        labelId={labelId}
        value={value}
        use={use}
        pattern={pattern}
        connections={connections}
        locked={locked || Boolean(step?.modelList)}
        model={step ? modelPickOf(step, ts) : undefined}
        describedBy={describedBy}
        onChange={pick}
      />
    );
  } else if (
    (connections.state === 'loading' || connections.state === 'ready') &&
    !asText
  ) {
    control = (
      <WaitingTrigger
        id={fieldPathId.$id}
        labelId={labelId}
        value={value}
        waiting={<I18nText text="Loading connections…" />}
      />
    );
  } else {
    control = (
      <Input
        id={fieldPathId.$id}
        aria-labelledby={labelId}
        aria-describedby={describedBy}
        className="h-7 px-2 text-xs"
        value={value}
        disabled={locked || Boolean(step?.modelList)}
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
      {step?.modelList && (
        <p className="text-xs text-muted-foreground">
          <I18nText text="Each entry of the model list names its own connection." />
        </p>
      )}
      <FieldWarnings id={warningsId} warnings={warnings} />
      {step?.choices.state === 'failed' && (
        <ReadAgain
          text="Couldn't load the model choices."
          refresh={step.choices.retry}
          onLeave={onReadAgainLeave}
        />
      )}
      {(connections.state === 'failed' ||
        (connections.state === 'ready' && connections.readFailed)) && (
        <ReadAgain
          text="Couldn't load the connections."
          refresh={connections.refresh}
          onLeave={onReadAgainLeave}
        />
      )}
    </div>
  );
}

/**
 * Says with text that a read failed, and reads again on request. While it
 * reads, the button stays focusable, so the focus stays on it; as the line
 * leaves, it tells onLeave whether the button had the focus.
 */
function ReadAgain({
  text,
  refresh,
  onLeave,
}: {
  text: string;
  refresh(): Promise<unknown>;
  onLeave(focused: boolean): void;
}): ReactElement {
  const [reading, setReading] = useState(false);
  const button = useRef<HTMLButtonElement>(null);
  // A layout cleanup runs while the button is still in the page.
  useLayoutEffect(() => {
    const element = button.current;
    return () =>
      onLeave(element !== null && element === document.activeElement);
  }, [onLeave]);
  return (
    <p className={cn(LINE_CLASS, 'text-muted-foreground')}>
      <I18nText text={text} />
      <button
        ref={button}
        type="button"
        aria-disabled={reading || undefined}
        onClick={() => {
          if (reading) return;
          setReading(true);
          void refresh().finally(() => setReading(false));
        }}
        className={cn(
          ACTION_CLASS,
          reading && 'pointer-events-none opacity-50'
        )}
      >
        {reading && <Spinner className="size-3" />}
        <I18nText text="Try again" />
      </button>
    </p>
  );
}
