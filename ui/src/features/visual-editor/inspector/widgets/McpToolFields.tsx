// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import type { FieldProps } from '@rjsf/utils';
import {
  useId,
  useState,
  type FocusEvent,
  type ReactElement,
  type ReactNode,
} from 'react';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import {
  namedServers,
  type ConnectionTool,
  type ConnectionToolServer,
} from '@/features/dags/components/dag-editor/connectionSchema';
import { ReferenceInput } from '@/features/visual-editor/references';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nText } from '@/i18n/I18nText';
import { isDestructiveTool, isReadOnlyTool } from '@/pages/connections/mcp';
import { SearchPicker, WaitingTrigger } from '../SearchPicker';
import {
  listedTools,
  mcpCallAt,
  serversInScope,
  showsServer,
  SERVER_PROPERTY,
  takesNoServer,
  type ListedTool,
  type McpCall,
} from './mcpCall';
import { contextCandidates } from './ReferenceTextWidget';
import { FieldLabel } from './ValueOrReference';

function textOf(formData: unknown): string {
  return typeof formData === 'string'
    ? formData
    : formData === undefined || formData === null
      ? ''
      : String(formData);
}

/**
 * Whether the focus leaves the element that handles event for another part
 * of the page.
 */
function leaves(event: FocusEvent<HTMLElement>): boolean {
  return !event.currentTarget.contains(event.relatedTarget as Node | null);
}

/** A field's label and description, and its control under them. */
function FieldFrame({
  labelId,
  props,
  children,
}: {
  labelId: string;
  props: FieldProps;
  children: ReactNode;
}): ReactElement {
  const { schema, name, required } = props;
  return (
    <div className="space-y-1">
      <FieldLabel
        id={labelId}
        label={schema.title ?? name}
        required={required}
        description={schema.description}
      />
      {children}
    </div>
  );
}

/** Why tools are missing, with a button that lists them again. */
function ListingError({
  children,
  retry,
}: {
  children: ReactNode;
  retry(): void;
}): ReactElement {
  return (
    <p className="whitespace-normal break-words text-xs text-error">
      {children}{' '}
      <Button
        type="button"
        variant="link"
        size="xs"
        className="h-auto px-0"
        onClick={retry}
      >
        <I18nText text="Try again" />
      </Button>
    </p>
  );
}

/** The servers whose tools failed to list, with their errors. */
function ServerErrors({
  servers,
  retry,
}: {
  servers: ConnectionToolServer[];
  retry(): void;
}): ReactElement {
  return (
    <>
      {servers.map((server) => (
        <ListingError key={server.server} retry={retry}>
          {server.server ? (
            <I18nText
              text="Couldn't list the tools of {server}: {error}"
              values={{ server: server.server, error: server.error ?? '' }}
            />
          ) : (
            <I18nText
              text="Couldn't list the tools: {error}"
              values={{ error: server.error ?? '' }}
            />
          )}
        </ListingError>
      ))}
    </>
  );
}

/** A line of the server list: a listed server, or the value as it is. */
type ServerChoice =
  | { kind: 'listed'; server: ConnectionToolServer }
  | { kind: 'current'; name: string };

function serverName(choice: ServerChoice): string {
  return choice.kind === 'listed' ? choice.server.server : choice.name;
}

function ServerLine({
  choice,
  unused,
}: {
  choice: ServerChoice;
  unused: boolean;
}): ReactElement {
  const name = serverName(choice);
  let mark: ReactNode = null;
  if (choice.kind === 'current') {
    mark = (
      <Badge variant="warning">
        <I18nText
          text={unused ? 'Not used by this connection' : 'Unknown server'}
        />
      </Badge>
    );
  } else if (choice.server.error) {
    mark = (
      <Badge variant="warning" title={choice.server.error}>
        <I18nText text="Tools not listed" />
      </Badge>
    );
  }
  return (
    <>
      <span
        className="min-w-0 flex-1 truncate font-medium text-foreground"
        title={name}
      >
        {name}
      </span>
      {mark}
    </>
  );
}

/**
 * The connection's servers. A value that the list lacks stays first in the
 * list, marked, until another one is picked; unused marks it for a call
 * that takes no server.
 */
function ServerPicker({
  id,
  labelId,
  value,
  servers,
  unused,
  locked,
  onChange,
}: {
  id: string;
  labelId: string;
  value: string;
  servers: ConnectionToolServer[];
  unused: boolean;
  locked: boolean;
  onChange(value: string | undefined): void;
}): ReactElement {
  const { ts } = useI18n();
  const valueId = useId();
  const listed = servers.find((server) => server.server === value);
  const current: ServerChoice | null = !value
    ? null
    : listed
      ? { kind: 'listed', server: listed }
      : { kind: 'current', name: value };
  const choices: ServerChoice[] = [
    ...(current?.kind === 'current' ? [current] : []),
    ...servers.map((server): ServerChoice => ({ kind: 'listed', server })),
  ];

  return (
    <SearchPicker<ServerChoice>
      id={id}
      label={{ by: `${labelId} ${valueId}` }}
      value={
        <span id={valueId} className="flex min-w-0 flex-1 items-center gap-2">
          {current ? (
            <ServerLine choice={current} unused={unused} />
          ) : (
            <span className="truncate text-muted-foreground">
              <I18nText text="Choose a server" />
            </span>
          )}
        </span>
      }
      disabled={locked}
      searchLabel={ts('Search servers')}
      listLabel={ts('Servers')}
      search={(query) => {
        const needle = query.trim().toLowerCase();
        return choices.filter((choice) =>
          serverName(choice).toLowerCase().includes(needle)
        );
      }}
      rowKey={(choice) => `${choice.kind}:${serverName(choice)}`}
      renderRow={(choice) => <ServerLine choice={choice} unused={unused} />}
      isCurrent={(choice) => serverName(choice) === value}
      onPick={(choice) => {
        if (serverName(choice) !== value) {
          onChange(serverName(choice));
        }
      }}
      rowClassName="h-7"
      noMatch={
        servers.length > 0 ? <I18nText text="No matching servers" /> : null
      }
      clear={
        value
          ? {
              label: ts('Clear the server'),
              onClear: () => onChange(undefined),
            }
          : undefined
      }
    />
  );
}

/**
 * rjsf field for the `server` of an mcp.call: a picker of the servers of
 * the call's connection. A call that takes no server, through an mcp
 * connection or a connection without MCP servers, shows the field only
 * while it names one, marked, so that it can be cleared. Without a list of
 * tools the field takes the name as text, as `ConnectionField` does.
 */
export function McpServerField(props: FieldProps): ReactElement | null {
  const { formData, onChange, fieldPathId, disabled, readonly, registry } =
    props;
  // A list that arrives while the text box has the focus waits until the
  // focus leaves, so the control does not change under the cursor.
  const [typing, setTyping] = useState(false);
  const call = mcpCallAt(registry.formContext, fieldPathId.path);
  if (!showsServer(call)) {
    return null;
  }
  const labelId = `${fieldPathId.$id}__label`;
  const locked = Boolean(disabled || readonly);
  const value = textOf(formData);
  const send = (next: string | undefined) => onChange(next, fieldPathId.path);
  const unused = takesNoServer(call);

  let control: ReactElement;
  if (!typing && (call.tools.state === 'ready' || unused)) {
    control = (
      <ServerPicker
        id={fieldPathId.$id}
        labelId={labelId}
        value={value}
        servers={
          call.tools.state === 'ready' && !unused
            ? namedServers(call.tools.servers)
            : []
        }
        unused={unused}
        locked={locked}
        onChange={send}
      />
    );
  } else if (!typing && call.tools.state === 'loading') {
    control = (
      <WaitingTrigger
        id={fieldPathId.$id}
        labelId={labelId}
        value={value}
        waiting={<I18nText text="Loading tools…" />}
      />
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
        onChange={(event) => send(event.target.value || undefined)}
      />
    );
  }
  return (
    <FieldFrame labelId={labelId} props={props}>
      {control}
    </FieldFrame>
  );
}

/** The marks of a tool that its MCP server annotates. */
function ToolMarks({ tool }: { tool: ConnectionTool }): ReactElement | null {
  if (isReadOnlyTool(tool)) {
    return (
      <Badge size="sm">
        <I18nText text="Read only" />
      </Badge>
    );
  }
  if (isDestructiveTool(tool)) {
    return (
      <Badge size="sm" variant="warning">
        <I18nText text="Destructive" />
      </Badge>
    );
  }
  return null;
}

/** A line of the tool list: a listed tool, the value as it is, or a typed name. */
type ToolChoice =
  | { kind: 'listed'; listed: ListedTool }
  | { kind: 'current'; name: string; unknown: boolean }
  | { kind: 'typed'; name: string };

function toolName(choice: ToolChoice): string {
  return choice.kind === 'listed' ? choice.listed.tool.name : choice.name;
}

function matches(listed: ListedTool, needle: string): boolean {
  return [listed.tool.name, listed.tool.description ?? '', listed.server]
    .join('\n')
    .toLowerCase()
    .includes(needle);
}

/**
 * A row of the tool list: the name, the server when the list holds several,
 * and the marks on the first line, and the description, cut short, on the
 * second.
 */
function ToolRow({
  choice,
  withServer,
}: {
  choice: ToolChoice;
  withServer: boolean;
}): ReactElement {
  if (choice.kind === 'typed') {
    return (
      <span className="min-w-0 flex-1 truncate text-foreground">
        <I18nText text="Use the name {name}" values={{ name: choice.name }} />
      </span>
    );
  }
  const name = toolName(choice);
  const listed = choice.kind === 'listed' ? choice.listed : null;
  const description = listed?.tool.description;
  return (
    <span className="flex min-w-0 flex-1 flex-col">
      <span className="flex min-w-0 items-center gap-2">
        <span
          className="min-w-0 truncate font-medium text-foreground"
          title={name}
        >
          {name}
        </span>
        {withServer && listed?.server ? (
          <span className="shrink-0 text-muted-foreground">
            {listed.server}
          </span>
        ) : null}
        {listed ? <ToolMarks tool={listed.tool} /> : null}
        {choice.kind === 'current' && choice.unknown ? (
          <Badge variant="warning">
            <I18nText text="Unknown tool" />
          </Badge>
        ) : null}
      </span>
      {description ? (
        <span className="truncate text-muted-foreground" title={description}>
          {description}
        </span>
      ) : null}
    </span>
  );
}

/**
 * The tools of the servers that the call can name (`serversInScope`), each
 * with its description and marks. A value that the list lacks stays first,
 * marked unknown unless a server failed to list, until another one is
 * picked. A typed name that no tool has can be used as it is. Picking a tool
 * of a named server names its server too while the call names none.
 */
function ToolPicker({
  id,
  labelId,
  call,
  servers,
  retry,
  locked,
  onPick,
}: {
  id: string;
  labelId: string;
  call: McpCall;
  servers: ConnectionToolServer[];
  retry(): void;
  locked: boolean;
  onPick(tool: string, server?: string): void;
}): ReactElement {
  const { ts } = useI18n();
  const valueId = useId();
  const inScope = serversInScope(servers, call.server);
  const tools = listedTools(inScope);
  const failed = inScope.filter((server) => server.error);
  const withServer = new Set(tools.map((listed) => listed.server)).size > 1;
  const named = tools.find((listed) => listed.tool.name === call.tool);
  const current: ToolChoice | null = !call.tool
    ? null
    : named
      ? { kind: 'listed', listed: named }
      : { kind: 'current', name: call.tool, unknown: failed.length === 0 };
  const description = named?.tool.description;

  return (
    <SearchPicker<ToolChoice>
      id={id}
      label={{ by: `${labelId} ${valueId}` }}
      value={
        <span id={valueId} className="flex min-w-0 flex-1 items-center gap-2">
          {current ? (
            <>
              <span
                className="min-w-0 flex-1 truncate font-medium text-foreground"
                title={call.tool}
              >
                {call.tool}
              </span>
              {named ? <ToolMarks tool={named.tool} /> : null}
              {current.kind === 'current' && current.unknown ? (
                <Badge variant="warning">
                  <I18nText text="Unknown tool" />
                </Badge>
              ) : null}
            </>
          ) : (
            <span className="truncate text-muted-foreground">
              <I18nText text="Choose a tool" />
            </span>
          )}
        </span>
      }
      disabled={locked}
      searchLabel={ts('Search tools')}
      listLabel={ts('Tools')}
      search={(query) => {
        const text = query.trim();
        const needle = text.toLowerCase();
        const choices: ToolChoice[] = [];
        if (
          current?.kind === 'current' &&
          current.name.toLowerCase().includes(needle)
        ) {
          choices.push(current);
        }
        for (const listed of tools) {
          if (matches(listed, needle)) {
            choices.push({ kind: 'listed', listed });
          }
        }
        if (
          text &&
          text !== call.tool &&
          !tools.some((listed) => listed.tool.name === text)
        ) {
          choices.push({ kind: 'typed', name: text });
        }
        return choices;
      }}
      rowKey={(choice) =>
        choice.kind === 'listed'
          ? `listed:${choice.listed.server}:${choice.listed.tool.name}`
          : `${choice.kind}:${choice.name}`
      }
      renderRow={(choice) => (
        <ToolRow choice={choice} withServer={withServer} />
      )}
      isCurrent={(choice) => toolName(choice) === call.tool}
      onPick={(choice) => {
        if (choice.kind === 'listed') {
          onPick(choice.listed.tool.name, choice.listed.server || undefined);
        } else if (choice.kind === 'typed') {
          onPick(choice.name);
        }
      }}
      rowClassName="py-1"
      noMatch={
        tools.length > 0 ? (
          <I18nText text="No matching tools" />
        ) : inScope.length > failed.length ? (
          <I18nText text="The service lists no tools." />
        ) : null
      }
      belowTrigger={
        description || failed.length > 0 ? (
          <>
            {description ? (
              <p
                className="line-clamp-2 whitespace-normal break-words text-xs text-muted-foreground"
                title={description}
              >
                {description}
              </p>
            ) : null}
            <ServerErrors servers={failed} retry={retry} />
          </>
        ) : null
      }
    />
  );
}

/**
 * rjsf field for the `tool` of an mcp.call: a picker of the tools that the
 * call's connection lists, while it lists them. Picking a tool of a named
 * server while the call names none names the server too, which its field
 * then shows. Without a list the field takes the name, or a reference, as
 * text; a failed list says so and can be read again.
 */
export function McpToolField(props: FieldProps): ReactElement {
  const {
    formData,
    onChange,
    fieldPathId,
    disabled,
    readonly,
    schema,
    name,
    registry,
  } = props;
  // A list that arrives while the text box has the focus waits until the
  // focus leaves, so the control does not change under the cursor.
  const [typing, setTyping] = useState(false);
  const call = mcpCallAt(registry.formContext, fieldPathId.path);
  const labelId = `${fieldPathId.$id}__label`;
  const locked = Boolean(disabled || readonly);
  const value = textOf(formData);

  let control: ReactElement;
  if (!typing && call.tools.state === 'ready') {
    control = (
      <ToolPicker
        id={fieldPathId.$id}
        labelId={labelId}
        call={call}
        servers={call.tools.servers}
        retry={call.tools.retry}
        locked={locked}
        onPick={(tool, server) => {
          if (server && !call.server) {
            onChange(server, [
              ...fieldPathId.path.slice(0, -1),
              SERVER_PROPERTY,
            ]);
          }
          if (tool !== call.tool) {
            onChange(tool, fieldPathId.path);
          }
        }}
      />
    );
  } else if (!typing && call.tools.state === 'loading') {
    control = (
      <WaitingTrigger
        id={fieldPathId.$id}
        labelId={labelId}
        value={value}
        waiting={<I18nText text="Loading tools…" />}
      />
    );
  } else {
    control = (
      <>
        <div
          onFocus={() => setTyping(true)}
          onBlur={(event) => {
            if (leaves(event)) setTyping(false);
          }}
        >
          <ReferenceInput
            id={fieldPathId.$id}
            aria-label={schema.title ?? name}
            value={value}
            candidates={contextCandidates(registry.formContext)}
            disabled={locked}
            onChange={(text) =>
              onChange(text === '' ? undefined : text, fieldPathId.path)
            }
          />
        </div>
        {call.tools.state === 'none' ? (
          <p className="text-xs text-muted-foreground">
            <I18nText text="This connection has no MCP services." />
          </p>
        ) : null}
        {call.tools.state === 'failed' ? (
          <ListingError retry={call.tools.retry}>
            <I18nText text="Couldn't list the tools of this connection." />
          </ListingError>
        ) : null}
      </>
    );
  }
  return (
    <FieldFrame labelId={labelId} props={props}>
      {control}
    </FieldFrame>
  );
}
