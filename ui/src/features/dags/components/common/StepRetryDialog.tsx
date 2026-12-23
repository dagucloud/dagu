// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { Button } from '@/components/ui/button';
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog';
import { useSimpleToast } from '@/components/ui/simple-toast';
import { Spinner } from '@/components/ui/spinner';
import { useConfig } from '@/contexts/ConfigContext';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { useClient } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nTemplate } from '@/i18n/I18nTemplate';
import { I18nText } from '@/i18n/I18nText';
import { Play, X } from 'lucide-react';
import { useContext, useRef, useState } from 'react';
import { components, NodeStatus, Status } from '../../../../api/v1/schema';
import { DAGContext } from '../../contexts/DAGContext';
import { FollowChildRetryContext } from '../../contexts/RootDAGRunContext';
import type { StepRetryGate } from '../../lib/stepStatusGate';

type Props = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  /** The run that holds the step. A child run retries through its root run. */
  dagRun: components['schemas']['DAGRunDetails'];
  stepName: string;
  failureId?: string;
  parallelChild?: StepRetryGate['parallelChild'];
  /** Disables the Retry button, for example while the run is running. */
  disabled?: boolean;
  /** Called after the retry starts. Without it, the DAG context refreshes. */
  onRetried?: () => void;
};

// The running attempt owns the graph, including edges inferred from outputs.
// The owner still checks eligibility when the operator confirms.
function RetryImpact({
  nodes,
  stepName,
  runningAttempt,
  includeDownstream,
}: {
  nodes: Props['dagRun']['nodes'];
  stepName: string;
  runningAttempt: boolean;
  includeDownstream: boolean;
}) {
  const children = new Map<string, string[]>();
  const running: string[] = [];
  for (const { step, status } of nodes) {
    if (runningAttempt && status === NodeStatus.Running)
      running.push(step.name);
    for (const parent of [
      ...(step.depends ?? []),
      ...(step.inferredDepends ?? []),
    ]) {
      const list = children.get(parent);
      if (list) list.push(step.name);
      else children.set(parent, [step.name]);
    }
  }
  const recheck = new Set([stepName]);
  for (const parent of recheck) {
    for (const child of children.get(parent) ?? []) recheck.add(child);
  }
  recheck.delete(stepName);

  if (!recheck.size && !running.length) return null;
  return (
    <dl className="max-h-[25vh] space-y-2 overflow-y-auto break-words rounded-md bg-muted p-3">
      {recheck.size > 0 && (
        <div>
          <dt className="text-xs text-muted-foreground">
            <I18nText
              text={
                runningAttempt
                  ? 'Recheck dependencies'
                  : includeDownstream
                    ? 'Retry downstream'
                    : 'Keep unchanged'
              }
            />
          </dt>
          <dd className="font-mono">{[...recheck].join(', ')}</dd>
        </div>
      )}
      {running.length > 0 && (
        <div>
          <dt className="text-xs text-muted-foreground">
            <I18nText text="Steps that keep running" />
          </dt>
          <dd className="font-mono">{running.join(', ')}</dd>
        </div>
      )}
    </dl>
  );
}

/**
 * Asks to retry one step, with the retry scope and the precondition bypass.
 * The options reset each time the dialog opens.
 */
export function StepRetryDialog({
  open,
  onOpenChange,
  dagRun,
  stepName,
  failureId,
  parallelChild,
  disabled = false,
  onRetried,
}: Props) {
  const client = useClient();
  const config = useConfig();
  const dagContext = useContext(DAGContext);
  const followChildRetry = useContext(FollowChildRetryContext);
  const remoteNode = useRemoteNode();
  const { showToast } = useSimpleToast();
  const { ts } = useI18n();
  const [includeDownstream, setIncludeDownstream] = useState(false);
  const [bypassPreconditions, setBypassPreconditions] = useState(false);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const pending = useRef(false);
  const current = {
    name: dagRun.name,
    id: dagRun.dagRunId,
    attemptId: dagRun.attemptId,
    stepName,
    remoteNode,
    running: dagRun.status === Status.Running,
    rootName: dagRun.rootDAGRunName,
    rootId: dagRun.rootDAGRunId,
    parallelChild,
    failureId: parallelChild ? dagRun.attemptId : failureId,
  };
  // Refreshing the run must never retarget an open confirmation.
  const [target, setTarget] = useState(current);
  const stale =
    target.name !== current.name ||
    target.id !== current.id ||
    target.attemptId !== current.attemptId ||
    target.stepName !== stepName ||
    target.remoteNode !== remoteNode ||
    target.running !== current.running ||
    target.rootName !== current.rootName ||
    target.rootId !== current.rootId ||
    target.parallelChild?.rootAttemptId !== parallelChild?.rootAttemptId ||
    target.parallelChild?.parentStep !== parallelChild?.parentStep ||
    target.failureId !== current.failureId ||
    (target.running && (!target.failureId || !target.attemptId || disabled));

  // Adjusted during render so a reopened dialog never shows the old options.
  const [prevOpen, setPrevOpen] = useState(open);
  if (prevOpen !== open) {
    setPrevOpen(open);
    setError(null);
    if (open) {
      setTarget(current);
      setIncludeDownstream(false);
      setBypassPreconditions(false);
    }
  }

  const isSubDAGRun =
    !!dagRun.rootDAGRunId &&
    !!dagRun.rootDAGRunName &&
    dagRun.rootDAGRunId !== dagRun.dagRunId;

  const handleRetry = async () => {
    if (!config.permissions.runDags || pending.current || stale || disabled)
      return;

    pending.current = true;
    setLoading(true);
    setError(null);
    try {
      if (target.running || target.parallelChild) {
        const child = target.parallelChild;
        const name = child ? target.rootName : target.name;
        const dagRunId = child ? target.rootId : target.id;
        const attemptId = child ? child.rootAttemptId : target.attemptId;
        if (
          !name ||
          !dagRunId ||
          !attemptId ||
          !target.failureId ||
          isSubDAGRun !== !!child
        )
          return;
        const { error } = await client.POST(
          '/dag-runs/{name}/{dagRunId}/attempts/{attemptId}/retry',
          {
            params: {
              path: {
                name,
                dagRunId,
                attemptId,
              },
              query: { remoteNode },
            },
            body: {
              stepName: target.stepName,
              failureId: target.failureId,
              ...(child && {
                child: {
                  parentStep: child.parentStep,
                  subDAGRunId: target.id,
                  includeDownstream,
                  bypassPreconditions,
                },
              }),
            },
          }
        );
        if (error) {
          setError(
            error.message ||
              ts('Retry not confirmed. Check the run before trying again.')
          );
        } else {
          if (child) {
            followChildRetry?.({
              ...child,
              runId: target.id,
              attemptId: target.failureId,
            });
          }
          onOpenChange(false);
          showToast(ts('Step retry accepted'));
        }
        return;
      }
      const retryDAGName = isSubDAGRun ? dagRun.rootDAGRunName : dagRun.name;
      const retryDAGRunId = isSubDAGRun ? dagRun.rootDAGRunId : dagRun.dagRunId;
      const { error: requestError } = await client.POST(
        '/dag-runs/{name}/{dagRunId}/retry',
        {
          params: {
            path: { name: retryDAGName, dagRunId: retryDAGRunId },
            query: { remoteNode },
          },
          body: {
            dagRunId: retryDAGRunId,
            stepName,
            ...(includeDownstream ? { includeDownstream: true } : {}),
            ...(bypassPreconditions ? { bypassPreconditions: true } : {}),
            ...(isSubDAGRun ? { subDAGRunId: dagRun.dagRunId } : {}),
          },
        }
      );
      if (requestError) {
        setError(requestError.message || 'Failed to retry DAG run');
        return;
      }
      onOpenChange(false);
      showToast('Step retry started');
      if (onRetried) {
        onRetried();
      } else {
        dagContext.refresh();
      }
    } catch (e) {
      const requestError = e as {
        data?: { message?: string };
        message?: string;
      };
      setError(
        requestError?.data?.message ||
          requestError.message ||
          'Failed to retry DAG run'
      );
    } finally {
      pending.current = false;
      setLoading(false);
      if (target.running || target.parallelChild) {
        if (onRetried) onRetried();
        else dagContext.refresh();
      }
    }
  };

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-h-[90dvh] overflow-y-auto">
        <DialogHeader>
          <DialogTitle>
            <I18nText text={'Retry this step?'} />
          </DialogTitle>
        </DialogHeader>
        <div className="py-2 text-sm space-y-3">
          <p>
            <I18nTemplate
              text="This will re-execute {step}. Are you sure?"
              values={{ step: <b>{target.stepName}</b> }}
            />
          </p>
          <p className="text-xs text-muted-foreground">
            <I18nTemplate
              text="Retries with the definition of run {id}"
              values={{
                id: (
                  <span className="font-mono">
                    {isSubDAGRun ? dagRun.rootDAGRunId : target.id}
                  </span>
                ),
              }}
            />
          </p>
          {stale && (
            <p role="alert">
              <I18nText
                text={
                  'This retry is no longer available. Close this dialog and check the run.'
                }
              />
            </p>
          )}
          <fieldset className="space-y-1.5">
            <legend className="text-xs text-muted-foreground">
              <I18nText text={'Retry scope'} />
            </legend>
            <label className="flex items-start gap-2 cursor-pointer">
              <input
                type="radio"
                name="retry-scope"
                className="mt-0.5"
                checked={!includeDownstream}
                onChange={() => setIncludeDownstream(false)}
              />
              <span>
                <span className="font-medium">
                  <I18nText text={'This step only'} />
                </span>
                <span className="block text-xs text-muted-foreground">
                  <I18nText
                    text={
                      target.running
                        ? 'Blocked steps can start once their dependencies are satisfied.'
                        : 'Downstream steps keep their current status. If any of them is aborted, the run does not succeed.'
                    }
                  />
                </span>
              </span>
            </label>
            <label className="flex items-start gap-2 cursor-pointer has-[:disabled]:cursor-not-allowed has-[:disabled]:opacity-60">
              <input
                type="radio"
                name="retry-scope"
                className="mt-0.5"
                disabled={target.running}
                checked={includeDownstream}
                onChange={() => setIncludeDownstream(true)}
              />
              <span>
                <span className="font-medium">
                  <I18nText text={'This step and all downstream steps'} />
                </span>
                <span className="block text-xs text-muted-foreground">
                  <I18nText
                    text={
                      'Reset this step and every reachable descendant. Unrelated branches are left unchanged.'
                    }
                  />
                </span>
              </span>
            </label>
          </fieldset>
          <label className="flex items-start gap-2 cursor-pointer has-[:disabled]:cursor-not-allowed has-[:disabled]:opacity-60">
            <input
              type="checkbox"
              disabled={target.running}
              className="mt-0.5"
              checked={bypassPreconditions}
              onChange={(e) => setBypassPreconditions(e.target.checked)}
            />
            <span>
              <span className="font-medium">
                <I18nText text={'Bypass step preconditions'} />
              </span>
              <span className="block text-xs text-muted-foreground">
                <I18nText
                  text={
                    'Skip precondition checks for the retried steps. Workflow-level preconditions still apply.'
                  }
                />
              </span>
            </span>
          </label>
          {open && !stale && (
            <RetryImpact
              nodes={dagRun.nodes}
              stepName={target.stepName}
              runningAttempt={target.running}
              includeDownstream={includeDownstream}
            />
          )}
          {target.running && (
            <p className="text-xs text-muted-foreground">
              <I18nText text="Only the failed step can be retried while the run is active. Preconditions still apply. External side effects are not rolled back." />
            </p>
          )}
          {error && <div className="text-error mt-2">{error}</div>}
        </div>
        <DialogFooter>
          <Button
            size="sm"
            variant="ghost"
            onClick={() => onOpenChange(false)}
            disabled={loading}
          >
            <X className="h-4 w-4" />
            <I18nText text={'Cancel'} />
          </Button>
          <Button
            size="sm"
            onClick={handleRetry}
            disabled={
              loading || stale || disabled || !config.permissions.runDags
            }
          >
            {loading ? (
              <Spinner className="size-4" />
            ) : (
              <Play className="h-4 w-4" />
            )}
            <I18nText text={'Retry'} />
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

export default StepRetryDialog;
