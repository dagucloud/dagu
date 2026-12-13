// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import type { FieldProps } from '@rjsf/utils';
import { useId, type ReactElement } from 'react';
import { Badge } from '@/components/ui/badge';
import {
  serversInScope,
  type ConnectionTool,
  type ScopedTool,
} from '@/features/dags/components/dag-editor/connectionSchema';
import { ReferenceInput } from '@/features/visual-editor/references';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nText } from '@/i18n/I18nText';
import { isDestructiveTool, isReadOnlyTool } from '@/pages/connections/mcp';
import { findReferenceTokens } from '../../references/tokens';
import { SearchPicker, WaitingTrigger } from '../SearchPicker';
import {
  callTools,
  namedTool,
  SERVER_PROPERTY,
  toolServers,
  useMcpCall,
  type McpCall,
} from './mcpCall';
import {
  FieldFrame,
  ListingErrors,
  textOf,
  useFocusWithin,
} from './mcpFieldParts';
import { contextCandidates } from './ReferenceTextWidget';

const NO_RETRY = () => undefined;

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
  | { kind: 'listed'; listed: ScopedTool }
  | { kind: 'current'; name: string; unknown: boolean }
  | { kind: 'typed'; name: string };

function toolName(choice: ToolChoice): string {
  return choice.kind === 'listed' ? choice.listed.tool.name : choice.name;
}

function matches(listed: ScopedTool, needle: string): boolean {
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
 * The tools that the call can name (`callTools`), each with its
 * description and marks. A value that the list lacks stays first, marked
 * unknown unless a server failed to list, until another one is picked. A
 * name that several servers list waits for the call to name its server,
 * which the field says. A typed name that no tool has can be used as it
 * is. Picking a tool of a named server names its server too while the call
 * names none.
 */
function ToolPicker({
  id,
  labelId,
  call,
  locked,
  onPick,
}: {
  id: string;
  labelId: string;
  call: McpCall & { tools: { state: 'ready' } };
  locked: boolean;
  onPick(tool: string, server?: string): void;
}): ReactElement {
  const { ts } = useI18n();
  const valueId = useId();
  const tools = callTools(call);
  const failed = serversInScope(call.tools.servers, call.server).filter(
    (server) => server.error
  );
  const withServer = new Set(tools.map((listed) => listed.server)).size > 1;
  const named = namedTool(call);
  const ambiguous = !named && toolServers(call).length > 1;
  const current: ToolChoice | null = !call.tool
    ? null
    : named
      ? { kind: 'listed', listed: named }
      : {
          kind: 'current',
          name: call.tool,
          unknown: !ambiguous && failed.length === 0,
        };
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
        // A name that several servers list is among their rows.
        if (
          current?.kind === 'current' &&
          !ambiguous &&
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
        ) : serversInScope(call.tools.servers, call.server).length >
          failed.length ? (
          <I18nText text="The service lists no tools." />
        ) : null
      }
      belowTrigger={
        <>
          {description ? (
            <p
              className="line-clamp-2 whitespace-normal break-words text-xs text-muted-foreground"
              title={description}
            >
              {description}
            </p>
          ) : null}
          {ambiguous ? (
            <p className="whitespace-normal break-words text-xs text-muted-foreground">
              <I18nText
                text="Several servers list {tool}. Choose a server."
                values={{ tool: call.tool }}
              />
            </p>
          ) : null}
          <ListingErrors
            messages={failed.map((server) =>
              server.server ? (
                <I18nText
                  text="Couldn't list the tools of {server}: {error}"
                  values={{ server: server.server, error: server.error ?? '' }}
                />
              ) : (
                <I18nText
                  text="Couldn't list the tools: {error}"
                  values={{ error: server.error ?? '' }}
                />
              )
            )}
            retry={call.tools.retry}
            retrying={call.tools.retrying}
            focusId={id}
          />
        </>
      }
    />
  );
}

/**
 * rjsf field for the `tool` of an mcp.call: a picker of the tools that the
 * call's connection lists, while it lists them. Picking a tool of a named
 * server while the call names none names the server too, which its field
 * then shows. Without a list, or for a value that holds a reference, the
 * field takes the name or a reference as text; a failed list says so and
 * can be read again.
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
  const typing = useFocusWithin<HTMLDivElement>();
  const call = useMcpCall(props);
  const labelId = `${fieldPathId.$id}__label`;
  const locked = Boolean(disabled || readonly);
  const value = textOf(formData);
  const { tools } = call;
  const asText = typing.focused || findReferenceTokens(value).length > 0;

  let control: ReactElement;
  if (!asText && tools.state === 'ready') {
    control = (
      <ToolPicker
        id={fieldPathId.$id}
        labelId={labelId}
        call={{ ...call, tools }}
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
  } else if (!asText && tools.state === 'loading') {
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
        <div ref={typing.ref} onFocus={typing.onFocus} onBlur={typing.onBlur}>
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
        {tools.state === 'none' ? (
          <p className="text-xs text-muted-foreground">
            <I18nText text="This connection has no MCP services." />
          </p>
        ) : null}
      </>
    );
  }
  return (
    <FieldFrame labelId={labelId} props={props}>
      {control}
      {/* Stays mounted, so that it can hand the focus to the picker. */}
      <ListingErrors
        messages={
          tools.state === 'failed'
            ? [
                <I18nText
                  key="failed"
                  text="Couldn't list the tools of this connection."
                />,
              ]
            : []
        }
        retry={tools.state === 'failed' ? tools.retry : NO_RETRY}
        retrying={tools.state === 'failed' && tools.retrying}
        focusId={fieldPathId.$id}
      />
    </FieldFrame>
  );
}
