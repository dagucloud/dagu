// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useState, type ReactNode } from 'react';
import { NodeStatus, Stream } from '@/api/v1/schema';
import { Button } from '@/components/ui/button';
import StepLog from '@/features/dags/components/dag-execution/StepLog';
import { useStepLogTail } from '@/features/dags/hooks/useStepLogTail';
import { useI18n } from '@/i18n/I18nProvider';
import { AnsiLine } from '@/lib/ansi';
import { readFailure } from '@/lib/queryErrors';
import { isActiveNodeStatus } from '@/lib/status-utils';
import { cn } from '@/lib/utils';
import type { ApiDAGRunDetails, ApiNode } from '../data/types';
import { LoadFailure } from './LoadFailure';

const TAIL_LINES = 20;

/** The last lines of the streams of a step, with a way to its full log. */
export function StepTail({
  details,
  step,
  live = isActiveNodeStatus(step.status),
  picker,
}: {
  /** The run that holds the step. */
  details: ApiDAGRunDetails;
  step: ApiNode;
  /** Whether the step still writes, when its status can be out of date. */
  live?: boolean;
  /** Chooses the step, next to the actions of its output. */
  picker?: ReactNode;
}) {
  const { ts } = useI18n();
  const [full, setFull] = useState(false);
  const source = {
    dagName: details.name,
    dagRunId: details.dagRunId,
    stepName: step.step.name,
    dagRun: details,
  };
  // With `log_output: merged` both streams are the same file.
  const merged = !!step.stdout && step.stdout === step.stderr;
  const stdout = useStepLogTail(source, {
    stream: Stream.stdout,
    tail: TAIL_LINES,
    live,
    enabled: !full,
  });
  const stderr = useStepLogTail(source, {
    stream: Stream.stderr,
    tail: TAIL_LINES,
    live,
    enabled: !full && !merged,
  });
  const logs = merged
    ? [{ label: 'stdout + stderr', log: stdout }]
    : [
        { label: 'stdout', log: stdout },
        { label: 'stderr', log: stderr },
      ];
  const empty = logs.every(
    ({ log }) => !log.data?.content && !readFailure(log.error)
  );
  return (
    <div className="space-y-1 text-xs">
      <div className="flex flex-wrap items-center gap-2">
        {picker}
        <span className="text-muted-foreground">
          {full
            ? ts('Full log')
            : ts('Last {count} lines per stream', { count: TAIL_LINES })}
        </span>
        <Button
          type="button"
          size="xs"
          variant="ghost"
          aria-expanded={full}
          onClick={() => setFull(!full)}
          className="ml-auto"
        >
          {ts(full ? 'Collapse' : 'Full log')}
        </Button>
      </div>
      {step.error && (
        <p className="break-words text-destructive">{step.error}</p>
      )}
      {full ? (
        <div className="h-96">
          <StepLog
            {...source}
            node={step}
            status={live ? NodeStatus.Running : step.status}
          />
        </div>
      ) : (
        <div className="rounded bg-muted/40 px-2 py-1 font-mono leading-5">
          {logs.map(({ label, log }) => (
            <div key={label}>
              {!!readFailure(log.error) && (
                <LoadFailure onRetry={log.retry}>
                  {ts('Could not load {stream}.', { stream: label })}
                </LoadFailure>
              )}
              {log.data?.content && (
                <div className="flex items-start gap-2">
                  <span
                    className={cn(
                      'shrink-0',
                      label === 'stderr'
                        ? 'text-destructive'
                        : 'text-muted-foreground'
                    )}
                  >
                    {label}
                  </span>
                  <pre className="min-w-0 flex-1 whitespace-pre-wrap break-all">
                    <AnsiLine text={log.data.content} />
                  </pre>
                </div>
              )}
            </div>
          ))}
          {empty && (
            <span className="text-muted-foreground">
              {ts(
                logs.some(({ log }) => log.isLoading)
                  ? 'Loading...'
                  : 'No output recorded.'
              )}
            </span>
          )}
        </div>
      )}
    </div>
  );
}
