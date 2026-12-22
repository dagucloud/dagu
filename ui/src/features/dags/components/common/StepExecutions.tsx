// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useState } from 'react';
import { components, NodeStatus, Status } from '@/api/v1/schema';
import { Button } from '@/components/ui/button';
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
  DialogFooter,
} from '@/components/ui/dialog';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { useClient } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';

type Run = components['schemas']['DAGRunDetails'];
type Node = components['schemas']['Node'];
type Scope = components['schemas']['ClearScope'];
type Execution = components['schemas']['StepExecution'];
type Props = { run: Run; node: Node; canRun: boolean; refresh: () => void };

function requestError(e: unknown, fallback: string) {
  const error = e as { data?: { message?: string }; message?: string };
  return error?.data?.message || error?.message || fallback;
}

export function StepExecutions({ run, node, canRun, refresh }: Props) {
  const { ts } = useI18n();
  const [dialog, setDialog] = useState<'clear' | 'history' | null>(null);
  if (
    !run.attemptId ||
    (run.rootDAGRunId && run.rootDAGRunId !== run.dagRunId) ||
    run.ephemeral
  )
    return null;
  const canClear =
    canRun &&
    !run.retryDisabled &&
    (!run.workerId || run.workerId === 'local') &&
    !(
      run.status === Status.Failed &&
      run.autoRetryCount < (run.autoRetryLimit ?? 0)
    ) &&
    [
      Status.Running,
      Status.Success,
      Status.PartialSuccess,
      Status.Failed,
    ].includes(run.status) &&
    !!node.executionId &&
    !node.build &&
    [NodeStatus.Success, NodeStatus.Failed].includes(node.status);
  const close = () => setDialog(null);
  return (
    <div
      className="inline-flex flex-wrap items-center gap-1"
      onClick={(e) => e.stopPropagation()}
    >
      {node.staleInputs && (
        <span className="text-xs font-medium text-amber-700 dark:text-amber-400">
          {ts('Result uses previous inputs')}
        </span>
      )}
      {canClear && (
        <Button
          type="button"
          size="xs"
          variant="outline"
          onClick={() => setDialog('clear')}
        >
          {ts('Clear')}
        </Button>
      )}
      <Button
        type="button"
        size="xs"
        variant="ghost"
        onClick={() => setDialog('history')}
      >
        {ts('Executions')}
      </Button>
      {dialog && (
        <Dialog open onOpenChange={close}>
          <DialogContent className="max-h-[85vh] overflow-y-auto sm:max-w-xl">
            <DialogHeader>
              <DialogTitle>
                {dialog === 'clear' ? ts('Clear step') : ts('Executions')} ·{' '}
                {node.step.name}
              </DialogTitle>
            </DialogHeader>
            {dialog === 'clear' ? (
              canClear ? (
                <ClearForm
                  key={`${run.dagRunId}:${run.attemptId}:${run.status}:${node.executionId}`}
                  run={run}
                  node={node}
                  close={close}
                  refresh={refresh}
                />
              ) : (
                <p role="alert">
                  {ts('This execution is no longer available.')}
                </p>
              )
            ) : (
              <History
                key={`${run.dagRunId}:${node.step.name}`}
                run={run}
                node={node}
              />
            )}
          </DialogContent>
        </Dialog>
      )}
    </div>
  );
}

function ClearForm({
  run,
  node,
  close,
  refresh,
}: Omit<Props, 'canRun'> & { close: () => void }) {
  const { ts } = useI18n();
  const client = useClient();
  const remoteNode = useRemoteNode();
  const [include, setInclude] = useState(false);
  const [scope, setScope] = useState<Scope>();
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState('');
  async function request(includeDownstream: boolean, confirmation?: string) {
    setLoading(true);
    setError('');
    setScope(undefined);
    try {
      const { data, error } = await client.POST(
        '/dag-runs/{name}/{dagRunId}/attempts/{attemptId}/clear',
        {
          params: {
            path: {
              name: run.name,
              dagRunId: run.dagRunId,
              attemptId: run.attemptId!,
            },
            query: { remoteNode },
          },
          body: {
            stepName: node.step.name,
            executionId: node.executionId!,
            includeDownstream,
            confirmation,
          },
        }
      );
      if (error || !data) {
        setError(error?.message || ts('Clear unavailable'));
        return;
      }
      if (confirmation) {
        close();
        refresh();
      } else setScope(data);
    } catch (e) {
      setError(requestError(e, ts('Clear unavailable')));
    } finally {
      setLoading(false);
    }
  }
  return (
    <>
      <p className="text-sm">
        {run.status === Status.Running
          ? ts(
              'The current process accepts Clear in this attempt. If it exits before saving the new state, recovery uses the last snapshot and does not automatically replay this request.'
            )
          : ts(
              'Clear starts a new attempt of the same run. The original attempt stays unchanged.'
            )}{' '}
        {ts(
          'External effects such as payments or notifications may happen twice and cannot be undone.'
        )}
      </p>
      <label className="flex gap-2 items-center text-sm">
        <input
          type="checkbox"
          checked={include}
          disabled={loading}
          onChange={(e) => {
            setInclude(e.target.checked);
            void request(e.target.checked);
          }}
        />
        {ts('Include downstream')}
      </label>
      {scope && (
        <div className="space-y-2 text-sm break-words">
          <p>
            <strong>{ts('Clear')}:</strong> {scope.clear.join(', ')}
          </p>
          {!!scope.lifecycle?.length && (
            <p>
              <strong>{ts('DAG checks and hooks that may run again')}:</strong>{' '}
              {scope.lifecycle.join(', ')}
            </p>
          )}
          {scope.recheck.length > 0 && (
            <p>
              <strong>{ts('Recheck dependencies')}:</strong>{' '}
              {scope.recheck.join(', ')}
            </p>
          )}
          {scope.keep.length > 0 && (
            <p className="text-warning">
              <strong>{ts('Keep old results')}:</strong> {scope.keep.join(', ')}
              .{' '}
              {ts(
                'These steps will still show results from the previous execution.'
              )}
            </p>
          )}
        </div>
      )}
      {error && (
        <p role="alert" className="text-sm text-error">
          {error}
        </p>
      )}
      <DialogFooter>
        <Button variant="outline" onClick={close} disabled={loading}>
          {ts('Cancel')}
        </Button>
        <Button
          disabled={loading}
          onClick={() => void request(include, scope?.confirmation)}
        >
          {scope ? ts('Confirm clear') : ts('Preview scope')}
        </Button>
      </DialogFooter>
    </>
  );
}

function History({ run, node }: Pick<Props, 'run' | 'node'>) {
  const { ts } = useI18n();
  const remoteNode = useRemoteNode();
  const client = useClient();
  const [records, setRecords] = useState<Execution[]>();
  const [log, setLog] = useState<{
    execution: Execution;
    stderr: boolean;
    content: string;
    next?: number;
  }>();
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const path = {
    name: run.name,
    dagRunId: run.dagRunId,
    stepName: node.step.name,
  };
  async function load(execution?: Execution, stderr = false, offset = 0) {
    setBusy(true);
    setError('');
    if (!offset) setLog(undefined);
    try {
      const { data, error } = await client.GET(
        '/dag-runs/{name}/{dagRunId}/steps/{stepName}/executions',
        {
          params: {
            path,
            query: {
              remoteNode,
              attemptId: execution?.attemptId,
              executionId: execution?.executionId,
              stderr,
              offset,
            },
          },
        }
      );
      if (error || !data) {
        setError(error?.message || ts('Execution unavailable'));
        return;
      }
      if (execution)
        setLog({
          execution,
          stderr,
          content: data.content ?? '',
          next: data.nextOffset,
        });
      else setRecords(data.executions ?? []);
    } catch (e) {
      setError(requestError(e, ts('Execution unavailable')));
    } finally {
      setBusy(false);
    }
  }
  return (
    <>
      {!records && (
        <Button disabled={busy} onClick={() => void load()}>
          {ts('Load executions')}
        </Button>
      )}
      {records?.length === 0 && <p>{ts('No recorded executions')}</p>}
      {records?.map((record) => (
        <div
          key={record.executionId}
          className="space-y-1 text-xs border-b pb-2"
        >
          <p>
            {new Date(record.startedAt).toLocaleString()} ·{' '}
            {record.failed ? ts('Failed') : ts('Success')} · {ts('Exit code')}{' '}
            {record.exitCode}
          </p>
          <p className="font-mono break-all text-muted-foreground">
            {ts('Attempt')} {record.attemptId} · {record.executionId}
          </p>
          <Button
            size="xs"
            variant="outline"
            disabled={busy}
            onClick={() => void load(record)}
          >
            {record.merged ? ts('Merged log') : 'stdout'}
          </Button>
          {!record.merged && (
            <Button
              size="xs"
              variant="outline"
              disabled={busy}
              onClick={() => void load(record, true)}
            >
              stderr
            </Button>
          )}
          {log?.execution === record && (
            <>
              <pre className="max-h-64 overflow-auto whitespace-pre-wrap break-all bg-muted p-2">
                {log.content || ts('Empty log')}
              </pre>
              {(log.next ?? 0) > 0 && (
                <Button
                  size="xs"
                  disabled={busy}
                  onClick={() => void load(record, log.stderr, log.next)}
                >
                  {ts('Next page')}
                </Button>
              )}
            </>
          )}
        </div>
      ))}
      {error && <p role="alert">{error}</p>}
    </>
  );
}
