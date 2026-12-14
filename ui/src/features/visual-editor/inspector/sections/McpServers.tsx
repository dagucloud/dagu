// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { X } from 'lucide-react';
import { useEffect, useId, type ReactElement } from 'react';
import { ConnectionProviderName } from '@/api/v1/schema';
import { Button } from '@/components/ui/button';
import { Checkbox } from '@/components/ui/checkbox';
import { Switch } from '@/components/ui/switch';
import {
  listedConnections,
  type EditorConnectionHint,
} from '@/features/dags/components/dag-editor/connectionSchema';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nText } from '@/i18n/I18nText';
import type { EditorConnections, ValidationIssue } from '../../contracts';
import { FieldIssues } from '../FieldIssues';
import { SearchPicker, WaitingTrigger } from '../SearchPicker';
import type { FieldChange } from '../types';
import { ListingErrors } from '../widgets/mcpFieldParts';
import type { ModelAction } from '../widgets/modelStep';
import {
  addEntry,
  MCP_SERVERS_PROPERTY,
  offerTool,
  readEntries,
  removeEntry,
  runUnattended,
  takesMcpServers,
  toolRows,
  type ConnectionEntry,
  type McpServerEntry,
  type ToolRow,
} from './mcpServerEntries';

export interface McpServersSectionProps {
  action: ModelAction;
  /** The step's `mcp_servers`. */
  value: unknown;
  connections: EditorConnections;
  readOnly: boolean;
  /** The issues of `with.mcp_servers` and the fields under it. */
  issues: ValidationIssue[];
  /** Writes changes of the step's `with` as one edit. */
  edit(changes: FieldChange[]): void;
}

function isMcp(connection: EditorConnectionHint): boolean {
  return connection.provider === ConnectionProviderName.mcp;
}

/** One tool of an entry: a check box that offers it, and its toggle. */
function ToolLine({
  row,
  description,
  locked,
  onOffer,
  onUnattended,
}: {
  row: ToolRow;
  description?: string;
  locked: boolean;
  onOffer(offered: boolean): void;
  onUnattended(unattended: boolean): void;
}): ReactElement {
  const nameId = useId();
  const toggleId = useId();
  return (
    <li className="flex flex-wrap items-center gap-x-2 gap-y-0.5">
      <Checkbox
        checked={row.offered}
        disabled={locked}
        aria-labelledby={nameId}
        onCheckedChange={(checked) => onOffer(checked === true)}
      />
      <span
        id={nameId}
        className="min-w-0 flex-1 truncate font-mono text-xs text-foreground"
        title={description}
      >
        {row.name}
      </span>
      {row.listed ? null : (
        <span className="text-xs text-warning">
          <I18nText text="Unknown tool" />
        </span>
      )}
      {/* Each tool of an mcp connection is a write tool (Spec 095 Tools). */}
      <span className="flex items-center gap-1">
        <span id={toggleId} className="text-xs text-muted-foreground">
          <I18nText text="Run without a person" />
        </span>
        <Switch
          checked={row.unattended}
          disabled={locked || !row.offered}
          aria-labelledby={`${toggleId} ${nameId}`}
          onCheckedChange={onUnattended}
        />
      </span>
    </li>
  );
}

/** The tools of an entry, as its connection's catalog lists them. */
function EntryTools({
  index,
  entry,
  connection,
  locked,
  retry,
  focusId,
  edit,
}: {
  index: number;
  entry: ConnectionEntry;
  connection: EditorConnectionHint;
  locked: boolean;
  retry(): void;
  focusId: string;
  edit(changes: FieldChange[]): void;
}): ReactElement {
  const { tools } = connection;
  if (tools.state === 'unread' || tools.state === 'loading') {
    return (
      <p className="text-xs text-muted-foreground">
        <I18nText text="Loading tools…" />
      </p>
    );
  }
  // An mcp connection has one server, which the listing names "".
  const server = tools.state === 'ready' ? tools.servers[0] : undefined;
  const failed =
    tools.state === 'failed'
      ? [
          <I18nText
            key="failed"
            text="Couldn't list the tools of this connection."
          />,
        ]
      : server?.error
        ? [
            <I18nText
              key="failed"
              text="Couldn't list the tools: {error}"
              values={{ error: server.error }}
            />,
          ]
        : [];
  const listed = server && !server.error ? server.tools : [];
  const catalog = listed.map((tool) => tool.name);
  const rows = failed.length === 0 ? toolRows(entry, catalog) : [];
  return (
    <>
      {rows.length > 0 ? (
        <ul className="space-y-1">
          {rows.map((row) => (
            <ToolLine
              key={row.name}
              row={row}
              description={
                listed.find((tool) => tool.name === row.name)?.description
              }
              locked={locked}
              onOffer={(offered) =>
                edit(offerTool(index, entry, catalog, row.name, offered))
              }
              onUnattended={(unattended) =>
                edit(runUnattended(index, entry, row.name, unattended))
              }
            />
          ))}
        </ul>
      ) : failed.length === 0 ? (
        <p className="text-xs text-muted-foreground">
          <I18nText text="The service lists no tools." />
        </p>
      ) : null}
      <ListingErrors
        messages={failed}
        retry={retry}
        retrying={
          (tools.state === 'failed' || tools.state === 'ready') &&
          Boolean(tools.retrying)
        }
        focusId={focusId}
      />
    </>
  );
}

/** An entry of `mcp_servers`: its name, a button that removes it, and its tools. */
function EntryCard({
  index,
  entry,
  connections,
  locked,
  remove,
  edit,
}: {
  index: number;
  entry: McpServerEntry;
  connections: EditorConnections;
  locked: boolean;
  remove(): void;
  edit(changes: FieldChange[]): void;
}): ReactElement {
  const { ts } = useI18n();
  const removeId = useId();
  const name =
    entry.kind === 'connection'
      ? entry.connection
      : typeof entry.raw === 'string'
        ? entry.raw
        : JSON.stringify(entry.raw);
  const connection =
    entry.kind === 'connection'
      ? listedConnections(connections).find(
          (listed) => listed.name === entry.connection
        )
      : undefined;
  let body: ReactElement | null = null;
  if (entry.kind === 'other') {
    body = (
      <p className="text-xs text-muted-foreground">
        <I18nText text="Edit this in YAML" />
      </p>
    );
  } else if (connections.state === 'ready') {
    body =
      connection && isMcp(connection) ? (
        <EntryTools
          index={index}
          entry={entry}
          connection={connection}
          locked={locked}
          retry={() => void connections.refresh()}
          focusId={removeId}
          edit={edit}
        />
      ) : (
        <p className="text-xs text-warning">
          <I18nText text="Unknown connection" />
        </p>
      );
  }
  return (
    <li
      className="space-y-1 rounded-md border border-border p-2"
      data-field-path={`with.${MCP_SERVERS_PROPERTY}[${index}]`}
    >
      <div className="flex items-center gap-2">
        <span
          className="min-w-0 flex-1 truncate font-mono text-xs font-medium text-foreground"
          title={name}
        >
          {name}
        </span>
        <Button
          id={removeId}
          type="button"
          variant="ghost"
          size="icon-sm"
          disabled={locked}
          aria-label={ts('Remove {key}', { key: name })}
          onClick={remove}
        >
          <X />
        </Button>
      </div>
      {body}
    </li>
  );
}

/** The picker of the project's mcp connections that the step does not name yet. */
function AddServer({
  connections,
  named,
  locked,
  onPick,
}: {
  connections: EditorConnections;
  named: string[];
  locked: boolean;
  onPick(name: string): void;
}): ReactElement | null {
  const { ts } = useI18n();
  const labelId = useId();
  const placeholder = ts('Add an MCP server');
  switch (connections.state) {
    case 'unavailable':
      return null;
    case 'loading':
      return (
        <WaitingTrigger
          id={labelId}
          labelId={labelId}
          value=""
          waiting={placeholder}
        />
      );
    case 'failed':
      return (
        <ListingErrors
          messages={[
            <I18nText key="failed" text="Couldn't load the connections." />,
          ]}
          retry={() => void connections.refresh()}
          retrying={false}
          focusId={labelId}
        />
      );
  }
  const offered = connections.list.filter(
    (connection) => isMcp(connection) && !named.includes(connection.name)
  );
  return (
    <SearchPicker<EditorConnectionHint>
      id={labelId}
      label={{ text: placeholder }}
      value={
        <span className="truncate text-muted-foreground">{placeholder}</span>
      }
      disabled={locked}
      searchLabel={ts('Search connections')}
      listLabel={ts('Connections')}
      search={(query) => {
        const needle = query.trim().toLowerCase();
        return offered.filter((connection) => connection.name.includes(needle));
      }}
      rowKey={(connection) => connection.name}
      renderRow={(connection) => (
        <span className="min-w-0 flex-1 truncate text-foreground">
          {connection.name}
        </span>
      )}
      isCurrent={() => false}
      onPick={(connection) => onPick(connection.name)}
      rowClassName="h-7"
      noMatch={<I18nText text="No matching connections" />}
    />
  );
}

/**
 * The MCP servers of an AI step (Spec 095 Step Forms): an entry for each
 * that `mcp_servers` names, with the tools of its connection's catalog, a
 * check box that offers each one and a toggle that runs it without a
 * person, and a picker that adds one of the project's mcp connections. A
 * step that cannot name MCP servers in this version says so and offers no
 * picker. An entry that names no mcp connection, such as a Google preset,
 * is edited in YAML.
 */
export function McpServersSection({
  action,
  value,
  connections,
  readOnly,
  issues,
  edit,
}: McpServersSectionProps): ReactElement {
  const takes = takesMcpServers(action);
  const entries = takes ? readEntries(value) : [];
  // The catalogs of the entries' connections, read once each.
  const unread = listedConnections(connections)
    .filter(
      (connection) =>
        connection.tools.state === 'unread' &&
        entries?.some(
          (entry) =>
            entry.kind === 'connection' && entry.connection === connection.name
        )
    )
    .map((connection) => connection.name)
    .join('\n');
  useEffect(() => {
    if (unread && connections.state === 'ready') {
      for (const name of unread.split('\n')) {
        connections.readTools(name);
      }
    }
  }, [connections, unread]);

  let body: ReactElement;
  if (!takes) {
    body = (
      <p className="text-xs text-muted-foreground">
        <I18nText
          text="{action} steps cannot use MCP servers in this version of Dagu."
          values={{ action }}
        />
      </p>
    );
  } else if (entries === null) {
    body = (
      <p className="text-xs text-muted-foreground">
        <I18nText text="Edit this in YAML" />
      </p>
    );
  } else {
    const named = entries.flatMap((entry) =>
      entry.kind === 'connection' ? [entry.connection] : []
    );
    body = (
      <>
        {entries.length > 0 ? (
          <ul className="space-y-1">
            {entries.map((entry, index) => (
              <EntryCard
                key={index}
                index={index}
                entry={entry}
                connections={connections}
                locked={readOnly}
                remove={() => edit(removeEntry(entries.length, index))}
                edit={edit}
              />
            ))}
          </ul>
        ) : null}
        <AddServer
          connections={connections}
          named={named}
          locked={readOnly}
          onPick={(name) => edit(addEntry(entries.length, name))}
        />
      </>
    );
  }
  return (
    <div className="space-y-1" data-field-path={`with.${MCP_SERVERS_PROPERTY}`}>
      <div className="text-xs font-medium text-muted-foreground">
        <I18nText text="MCP servers" />
      </div>
      {body}
      <FieldIssues issues={issues} />
    </div>
  );
}
