// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { toFieldPathId, type FieldProps } from '@rjsf/utils';
import {
  useEffect,
  useId,
  useRef,
  type ReactElement,
  type ReactNode,
} from 'react';
import { Badge } from '@/components/ui/badge';
import { Input } from '@/components/ui/input';
import {
  namedServers,
  type ConnectionToolServer,
} from '@/features/dags/components/dag-editor/connectionSchema';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nText } from '@/i18n/I18nText';
import { SearchPicker, WaitingTrigger } from '../SearchPicker';
import {
  needsServer,
  showsServer,
  takesNoServer,
  TOOL_PROPERTY,
  useMcpCall,
} from './mcpCall';
import { FieldFrame, textOf, useFocusWithin } from './mcpFieldParts';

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
 * the call's connection, marked required while the connection needs one
 * (`needsServer`). A call that takes no server, through an mcp connection
 * or a connection without MCP servers, shows the field only while it names
 * one, marked, so that it can be cleared; the focus then moves to the
 * tool. Without a list of tools the field takes the name as text, as
 * `ConnectionField` does.
 */
export function McpServerField(props: FieldProps): ReactElement | null {
  const { formData, onChange, fieldPathId, disabled, readonly, registry } =
    props;
  // A list that arrives while the text box has the focus waits until the
  // focus leaves, so the control does not change under the cursor.
  const typing = useFocusWithin<HTMLInputElement>();
  const call = useMcpCall(props);
  const toolId = toFieldPathId(
    TOOL_PROPERTY,
    registry.globalFormOptions,
    fieldPathId.path.slice(0, -1)
  ).$id;
  // The field hides once its server is cleared from a call that takes none.
  const focusTool = useRef(false);
  useEffect(() => {
    if (focusTool.current) {
      focusTool.current = false;
      document.getElementById(toolId)?.focus();
    }
  });
  if (!showsServer(call)) {
    return null;
  }
  const labelId = `${fieldPathId.$id}__label`;
  const locked = Boolean(disabled || readonly);
  const value = textOf(formData);
  const send = (next: string | undefined) => onChange(next, fieldPathId.path);
  const unused = takesNoServer(call);
  const required = needsServer(call);

  let control: ReactElement;
  if (!typing.focused && (call.tools.state === 'ready' || unused)) {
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
        onChange={(next) => {
          focusTool.current = unused && next === undefined;
          send(next);
        }}
      />
    );
  } else if (!typing.focused && call.tools.state === 'loading') {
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
        ref={typing.ref}
        id={fieldPathId.$id}
        aria-labelledby={labelId}
        className="h-7 px-2 text-xs"
        value={value}
        disabled={locked}
        onFocus={typing.onFocus}
        onBlur={typing.onBlur}
        onChange={(event) => send(event.target.value || undefined)}
      />
    );
  }
  return (
    <FieldFrame labelId={labelId} props={props} required={required}>
      {control}
      {required && !value && call.tool ? (
        <p className="text-xs text-muted-foreground">
          <I18nText text="This connection needs a server." />
        </p>
      ) : null}
    </FieldFrame>
  );
}
