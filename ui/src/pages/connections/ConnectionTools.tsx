// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  ConnectionToolCallAnswerAction,
  ConnectionToolCallResponseStatus,
  ErrorCode,
  type components,
} from '@/api/v1/schema';
import { InlineLoadError } from '@/components/PageStates';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import ConfirmModal from '@/components/ui/confirm-dialog';
import { buildParamSchemaUiSchema } from '@/features/dags/components/dag-execution/paramSchemaForm';
import { schemaFormTemplates } from '@/features/dags/components/dag-execution/schemaFormTemplates';
import { schemaFormWidgets } from '@/features/dags/components/dag-execution/schemaFormWidgets';
import { useClient, useQuery } from '@/hooks/api';
import { useCopyFeedback } from '@/hooks/useCopyFeedback';
import { useI18n } from '@/i18n/I18nProvider';
import dayjs from '@/lib/dayjs';
import { RequestTimeoutError, fetchWithTimeout } from '@/lib/requestTimeout';
import type { JSONSchema } from '@/lib/schema-utils';
import type { IChangeEvent } from '@rjsf/core';
import Form from '@rjsf/shadcn';
import type { RJSFSchema, UiSchema } from '@rjsf/utils';
import validator from '@rjsf/validator-ajv8';
import {
  Check,
  ChevronDown,
  ChevronRight,
  Copy,
  Loader2,
  Play,
  RotateCcw,
} from 'lucide-react';
import React, { useEffect, useId, useMemo, useRef, useState } from 'react';
import { stringify } from 'yaml';
import { LOCAL_NODE } from './shared';

type ConnectionTool = components['schemas']['ConnectionTool'];
type ToolCallResponse = components['schemas']['ConnectionToolCallResponse'];
type ToolConfirmation = components['schemas']['ConnectionToolConfirmation'];
type ApiError = components['schemas']['Error'];
type FormData = Record<string, unknown>;

/**
 * A server form on show. answering is set while its answer is under way;
 * error tells why the last answer was refused.
 */
type ConfirmState = {
  kind: 'confirm';
  call: string;
  confirmation: ToolConfirmation;
  expiresAt?: string;
  answering?: boolean;
  error?: string;
};

/** Where a tool's call stands, as its panel shows it. */
type CallState =
  | { kind: 'idle' }
  | { kind: 'busy' }
  | ConfirmState
  | { kind: 'done'; output: Record<string, unknown> }
  // The call ended after a decline or cancel, before its answer arrived.
  | { kind: 'ended' }
  // again holds the arguments to call with once more, when the call is gone.
  | { kind: 'failed'; message: string; again?: FormData };

// A step ID matches ^[a-zA-Z][a-zA-Z0-9_]*$ with at most 40 characters, and
// is not a reserved word (internal/spec/validator.go).
const STEP_ID_PREFIX = 'call_';
const MAX_STEP_ID_LENGTH = 40;

// How long the server waits for a tool's output or next form (toolCallWait
// in internal/service/frontend/api/v1/connection_tool_calls.go), longer than
// the client's default write timeout. A call or an answer waits a little
// more, so the server's own timeout reaches the page.
const SERVER_CALL_WAIT_MS = 50_000;
const TOOL_CALL_TIMEOUT_MS = SERVER_CALL_WAIT_MS + 5_000;

/**
 * Lists the tools of each MCP service of a connection from its tool
 * catalog. The server lists a service again only when its catalog is older
 * than 10 minutes, once per host however many pages ask. Each tool opens a
 * form built from its input schema, to try the tool or copy it as a step.
 */
export function ConnectionTools({
  name,
  workspace,
}: {
  name: string;
  workspace: string;
}): React.ReactElement {
  const { ts } = useI18n();
  const { data, error, isLoading, mutate } = useQuery(
    '/connections/{name}/tools',
    {
      params: {
        path: { name },
        query: { workspace, remoteNode: LOCAL_NODE },
      },
    }
  );

  if (isLoading) {
    return (
      <p className="text-sm text-muted-foreground">{ts('Loading tools…')}</p>
    );
  }
  if (error && !data) {
    return <InlineLoadError error={error} onRetry={() => void mutate()} />;
  }
  const servers = data?.servers ?? [];
  if (servers.length === 0) {
    return (
      <p className="text-sm text-muted-foreground">
        {ts('This connection has no MCP services.')}
      </p>
    );
  }
  return (
    <div className="space-y-3">
      {servers.map((server) => (
        <section key={server.server} aria-label={server.server}>
          <div className="mb-1 flex items-baseline gap-2">
            <h3 className="text-sm font-semibold">{server.server}</h3>
            {server.listedAt && (
              <span className="text-xs text-muted-foreground">
                {ts('Listed {time}', {
                  time: dayjs(server.listedAt).format('MMM D, HH:mm'),
                })}
              </span>
            )}
          </div>
          {server.error ? (
            <p className="whitespace-normal break-words rounded-md bg-destructive/10 p-2 text-sm text-destructive">
              {server.error}
            </p>
          ) : server.tools.length === 0 ? (
            <p className="text-sm text-muted-foreground">
              {ts('The service lists no tools.')}
            </p>
          ) : (
            <ul className="divide-y divide-border rounded-md border border-border">
              {server.tools.map((tool) => (
                <ToolItem
                  key={tool.name}
                  connection={name}
                  workspace={workspace}
                  server={server.server}
                  tool={tool}
                />
              ))}
            </ul>
          )}
        </section>
      ))}
    </div>
  );
}

function ToolItem({
  connection,
  workspace,
  server,
  tool,
}: {
  connection: string;
  workspace: string;
  server: string;
  tool: ConnectionTool;
}): React.ReactElement {
  const { ts } = useI18n();
  const [open, setOpen] = useState(false);
  const Chevron = open ? ChevronDown : ChevronRight;
  return (
    <li className="px-2 py-1.5">
      <div className="flex items-center gap-2">
        <button
          type="button"
          aria-expanded={open}
          className="flex min-w-0 items-center gap-1 rounded-sm text-left focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
          onClick={() => setOpen((value) => !value)}
        >
          <Chevron className="h-3.5 w-3.5 shrink-0 text-muted-foreground" />
          <code className="min-w-0 whitespace-normal break-words text-xs font-medium">
            {tool.name}
          </code>
        </button>
        {isReadOnly(tool) && <Badge size="sm">{ts('Read only')}</Badge>}
      </div>
      {tool.description && (
        <p
          className={`mt-0.5 whitespace-normal break-words text-xs text-muted-foreground ${open ? '' : 'line-clamp-2'}`}
        >
          {tool.description}
        </p>
      )}
      {open && (
        <ToolPanel
          connection={connection}
          workspace={workspace}
          server={server}
          tool={tool}
        />
      )}
    </li>
  );
}

/**
 * The form of one tool, with Try it and Copy as step. A call that the MCP
 * server asks to confirm shows the server's form until it is answered; the
 * panel cancels a form left unanswered when it closes.
 */
function ToolPanel({
  connection,
  workspace,
  server,
  tool,
}: {
  connection: string;
  workspace: string;
  server: string;
  tool: ConnectionTool;
}): React.ReactElement {
  const client = useClient();
  const { ts } = useI18n();
  const formId = useId();
  const schema = useMemo(() => formSchema(tool.inputSchema), [tool]);
  const uiSchema = useFormUiSchema(schema);
  const [args, setArgs] = useState<FormData>({});
  // The arguments of a call that waits for the read-only question.
  const [asking, setAsking] = useState<FormData | null>(null);
  const [state, setState] = useState<CallState>({ kind: 'idle' });
  const { copied, copy } = useCopyFeedback();
  const query = { workspace, remoteNode: LOCAL_NODE };

  // The call ID of the form on show, cancelled if the panel closes first.
  const pending = useRef<string | null>(null);
  // The arguments of the latest call, to call with again once it is gone.
  const sentArgs = useRef<FormData>({});
  // Set once the panel closes; a form that arrives later is cancelled.
  const closed = useRef(false);
  // Ends the panel's requests when it closes, and with them their calls.
  const requests = useRef<AbortController | null>(null);
  useEffect(
    () => {
      closed.current = false;
      const controller = new AbortController();
      requests.current = controller;
      // A reload or a closed tab cancels the form on show, as a close does.
      // A page restored from the back/forward cache shows the call as ended.
      const onPageHide = () => {
        if (!pending.current) return;
        cancel(pending.current, true);
        setState({ kind: 'ended' });
      };
      window.addEventListener('pagehide', onPageHide);
      return () => {
        window.removeEventListener('pagehide', onPageHide);
        closed.current = true;
        controller.abort();
        if (pending.current) cancel(pending.current);
      };
    },
    // Only the panel's close ends its calls; its props do not change while
    // it is open.
    []
  );

  /** Cancels a form; keepalive lets the request outlive the page. */
  function cancel(id: string, keepalive = false) {
    pending.current = null;
    void client
      .POST('/connections/{name}/calls/{call}/confirmation', {
        params: { path: { name: connection, call: id }, query },
        body: { action: ConnectionToolCallAnswerAction.cancel },
        keepalive,
      })
      .catch(() => undefined);
  }

  /** Keeps a form's call ID until it is answered, or cancels it after close. */
  function hold(id: string) {
    if (closed.current) {
      cancel(id);
    } else {
      pending.current = id;
    }
  }

  /** What a call or an answer request adds to the client's defaults. */
  function requestOptions() {
    return {
      signal: requests.current?.signal,
      fetch: (request: Request) =>
        fetchWithTimeout(request, undefined, TOOL_CALL_TIMEOUT_MS),
    };
  }

  function errorText(err: unknown): string {
    if (err instanceof RequestTimeoutError) {
      return ts('The server did not answer in time.');
    }
    return err instanceof Error && err.message
      ? err.message
      : ts('The call failed.');
  }

  function settle(
    data: ToolCallResponse | undefined,
    error: ApiError | undefined
  ) {
    if (error || !data) {
      setState(
        error?.code === ErrorCode.call_not_found
          ? {
              kind: 'failed',
              message: ts(
                'This server no longer holds the call. It ended, or another server holds it.'
              ),
              again: sentArgs.current,
            }
          : {
              kind: 'failed',
              message: error?.message || ts('The call failed.'),
            }
      );
      return;
    }
    if (
      data.status === ConnectionToolCallResponseStatus.confirm &&
      data.call &&
      data.confirmation
    ) {
      hold(data.call);
      setState({
        kind: 'confirm',
        call: data.call,
        confirmation: data.confirmation,
        expiresAt: data.expiresAt,
      });
      return;
    }
    setState({ kind: 'done', output: data.output ?? {} });
  }

  async function call(sent: FormData) {
    sentArgs.current = sent;
    setState({ kind: 'busy' });
    try {
      const { data, error } = await client.POST(
        '/connections/{name}/tools/{tool}/call',
        {
          params: { path: { name: connection, tool: tool.name }, query },
          body: { ...(server ? { server } : {}), arguments: sent },
          ...requestOptions(),
        }
      );
      settle(data, error);
    } catch (err) {
      setState({ kind: 'failed', message: errorText(err) });
    }
  }

  async function answer(
    form: ConfirmState,
    action: ConnectionToolCallAnswerAction,
    content?: FormData
  ) {
    // The server retires the form's ID once it takes the answer.
    pending.current = null;
    setState({ ...form, answering: true, error: undefined });
    // A refused answer leaves the form waiting, so it can be answered again.
    const refused = (message: string) => {
      hold(form.call);
      setState({ ...form, answering: false, error: message });
    };
    try {
      const { data, error } = await client.POST(
        '/connections/{name}/calls/{call}/confirmation',
        {
          params: { path: { name: connection, call: form.call }, query },
          body: { action, ...(content ? { content } : {}) },
          ...requestOptions(),
        }
      );
      if (error && error.code !== ErrorCode.call_not_found) {
        refused(error.message || ts('The call failed.'));
        return;
      }
      // A declined or cancelled call that is already gone ended as asked.
      if (error && action !== ConnectionToolCallAnswerAction.accept) {
        setState({ kind: 'ended' });
        return;
      }
      settle(data, error);
    } catch (err) {
      refused(errorText(err));
    }
  }

  function tryIt(sent: FormData) {
    if (isReadOnly(tool)) {
      void call(sent);
    } else {
      setAsking(sent);
    }
  }

  const busy =
    state.kind === 'busy' || (state.kind === 'confirm' && !!state.answering);
  const waiting = busy || state.kind === 'confirm';
  return (
    <div className="mt-2 space-y-3 rounded-md bg-muted/40 p-2">
      <Form
        tagName="form"
        idPrefix={`tool-${formId}`}
        schema={schema}
        validator={validator}
        formData={args}
        uiSchema={uiSchema}
        templates={schemaFormTemplates}
        widgets={schemaFormWidgets}
        disabled={waiting}
        noHtml5Validate
        showErrorList={false}
        onChange={(event: IChangeEvent<FormData>) =>
          setArgs((event.formData ?? {}) as FormData)
        }
        onSubmit={(event: IChangeEvent<FormData>) =>
          tryIt((event.formData ?? {}) as FormData)
        }
      >
        <div className="flex flex-wrap justify-end gap-2 pt-1">
          <Button
            type="button"
            size="sm"
            onClick={() =>
              void copy(stepYaml(connection, server, tool.name, args))
            }
          >
            {copied ? (
              <Check className="h-4 w-4 text-success" />
            ) : (
              <Copy className="h-4 w-4" />
            )}
            {copied ? ts('Copied') : ts('Copy as step')}
          </Button>
          <Button type="submit" size="sm" variant="primary" disabled={waiting}>
            {busy ? (
              <Loader2 className="h-4 w-4 animate-spin" />
            ) : (
              <Play className="h-4 w-4" />
            )}
            {ts('Try it')}
          </Button>
        </div>
      </Form>

      {busy && (
        <p role="status" className="text-sm text-muted-foreground">
          {ts('Calling {tool}…', { tool: tool.name })}
        </p>
      )}
      {state.kind === 'confirm' && (
        <ConfirmationForm
          key={state.call}
          form={state}
          onAnswer={(action, content) => void answer(state, action, content)}
        />
      )}
      {state.kind === 'failed' && (
        <div
          role="alert"
          className="space-y-2 rounded-md bg-destructive/10 p-2 text-sm text-destructive"
        >
          <p className="whitespace-normal break-words">{state.message}</p>
          {state.again && (
            <Button size="sm" onClick={() => tryIt(state.again ?? {})}>
              <RotateCcw className="h-4 w-4" />
              {ts('Call again')}
            </Button>
          )}
        </div>
      )}
      {state.kind === 'ended' && (
        <p role="status" className="text-sm text-muted-foreground">
          {ts('The call has ended.')}
        </p>
      )}
      {state.kind === 'done' && <ToolOutput output={state.output} />}

      <ConfirmModal
        title={ts('Call {tool}?', { tool: tool.name })}
        buttonText={ts('Call')}
        visible={asking !== null}
        dismissModal={() => setAsking(null)}
        onSubmit={() => {
          const sent = asking ?? {};
          setAsking(null);
          void call(sent);
        }}
        initialFocus="cancel"
      >
        <p className="text-sm text-muted-foreground">
          {ts(
            '{tool} is not marked read-only, so the call may change data in the connected account.',
            { tool: tool.name }
          )}
        </p>
      </ConfirmModal>
    </div>
  );
}

/** The MCP server's confirmation request, answered once. */
function ConfirmationForm({
  form: { confirmation, expiresAt, answering = false, error },
  onAnswer,
}: {
  form: ConfirmState;
  onAnswer: (
    action: ConnectionToolCallAnswerAction,
    content?: FormData
  ) => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const formId = useId();
  const schema = useMemo(
    () => formSchema(confirmation.requestedSchema),
    [confirmation]
  );
  const uiSchema = useFormUiSchema(schema);
  const [content, setContent] = useState<FormData>({});
  return (
    <section
      aria-label={ts('Confirmation request')}
      className="space-y-2 rounded-md border border-warning/40 bg-warning/10 p-2 text-sm"
    >
      <p className="font-medium">
        {ts('The MCP server asks to confirm the action:')}
      </p>
      <p className="whitespace-pre-wrap break-words">{confirmation.message}</p>
      <Form
        tagName="form"
        idPrefix={`confirm-${formId}`}
        schema={schema}
        validator={validator}
        formData={content}
        uiSchema={uiSchema}
        templates={schemaFormTemplates}
        widgets={schemaFormWidgets}
        disabled={answering}
        noHtml5Validate
        showErrorList={false}
        onChange={(event: IChangeEvent<FormData>) =>
          setContent((event.formData ?? {}) as FormData)
        }
        onSubmit={(event: IChangeEvent<FormData>) =>
          onAnswer(
            ConnectionToolCallAnswerAction.accept,
            (event.formData ?? {}) as FormData
          )
        }
      >
        {error && (
          <p
            role="alert"
            className="mb-1 whitespace-normal break-words text-destructive"
          >
            {error}
          </p>
        )}
        <div className="flex flex-wrap items-center justify-end gap-2 pt-1">
          {expiresAt && (
            <span className="mr-auto text-xs text-muted-foreground">
              {ts('Answer by {time}.', {
                time: dayjs(expiresAt).format('HH:mm'),
              })}
            </span>
          )}
          <Button
            type="button"
            size="sm"
            variant="ghost"
            disabled={answering}
            onClick={() => onAnswer(ConnectionToolCallAnswerAction.cancel)}
          >
            {ts('Cancel')}
          </Button>
          <Button
            type="button"
            size="sm"
            disabled={answering}
            onClick={() => onAnswer(ConnectionToolCallAnswerAction.decline)}
          >
            {ts('Decline')}
          </Button>
          <Button
            type="submit"
            size="sm"
            variant="primary"
            disabled={answering}
          >
            {ts('Accept')}
          </Button>
        </div>
      </Form>
    </section>
  );
}

/**
 * What an mcp.call step writes to its output, as JSON text. React escapes
 * the text, and the box scrolls; the server bounds the output to 128 KiB.
 */
function ToolOutput({
  output,
}: {
  output: Record<string, unknown>;
}): React.ReactElement {
  const { ts } = useI18n();
  const failed = output.error !== undefined || output.is_error === true;
  return (
    <section aria-label={ts('Result')} className="space-y-1">
      <h4
        className={`text-xs font-medium ${failed ? 'text-destructive' : 'text-muted-foreground'}`}
      >
        {failed ? ts('The tool reported an error.') : ts('Result')}
      </h4>
      <pre className="max-h-80 overflow-auto whitespace-pre-wrap break-words rounded-md border border-border bg-card p-2 text-xs">
        {JSON.stringify(output, null, 2)}
      </pre>
    </section>
  );
}

function isReadOnly(tool: ConnectionTool): boolean {
  return tool.annotations?.readOnlyHint === true;
}

/**
 * A tool's or a form's JSON Schema as the schema form takes it. The form
 * validates with draft-07 and fails to compile a schema that names another
 * dialect, such as MCP's default draft 2020-12, so the dialect is dropped.
 * The form then ignores 2020-12 keywords such as prefixItems,
 * dependentRequired, and unevaluatedProperties; the MCP server still
 * validates the arguments.
 */
function formSchema(schema?: Record<string, unknown>): RJSFSchema {
  const copy: Record<string, unknown> = { type: 'object', ...schema };
  delete copy.$schema;
  return copy as RJSFSchema;
}

function useFormUiSchema(schema: RJSFSchema): UiSchema<FormData> {
  return useMemo<UiSchema<FormData>>(
    () => buildParamSchemaUiSchema(schema as JSONSchema),
    [schema]
  );
}

/** An mcp.call step in YAML that calls the tool with the arguments. */
function stepYaml(
  connection: string,
  server: string,
  tool: string,
  args: FormData
): string {
  const values = Object.entries(args).filter(([, v]) => v !== undefined);
  // The service keeps apart the steps of same-named tools of two services.
  const name = server ? `${server}_${tool}` : tool;
  const id = `${STEP_ID_PREFIX}${name.replace(/[^A-Za-z0-9_]/g, '_')}`.slice(
    0,
    MAX_STEP_ID_LENGTH
  );
  return stringify([
    {
      id,
      action: 'mcp.call',
      with: {
        connection,
        ...(server ? { server } : {}),
        tool,
        ...(values.length > 0
          ? { arguments: escapeDollars(Object.fromEntries(values)) }
          : {}),
      },
    },
  ]);
}

/**
 * The value with each `$` in its strings escaped for Dagu (Spec 003,
 * Escaped Dagu References), so a step sends the strings that Try it sent:
 * a run of backslashes before `$` is made odd, and Dagu drops its last one.
 * A run that is already odd has no exact form and keeps one more backslash.
 */
function escapeDollars(value: unknown): unknown {
  if (typeof value === 'string') {
    return value.replace(/(\\*)\$/g, (_, run: string) =>
      run.length % 2 === 0 ? `${run}\\$` : `${run}\\\\$`
    );
  }
  if (Array.isArray(value)) return value.map(escapeDollars);
  if (value !== null && typeof value === 'object') {
    return Object.fromEntries(
      Object.entries(value).map(([key, item]) => [key, escapeDollars(item)])
    );
  }
  return value;
}
