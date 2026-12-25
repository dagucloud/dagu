// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useState } from 'react';

import { components, Stream } from '@/api/v1/schema';
import { InlineLoadError } from '@/components/PageStates';
import { Markdown } from '@/components/ui/markdown';
import {
  formatWorkerSelector,
  workerWait,
} from '@/features/dag-runs/components/common/runtimeConditions';
import { useClock } from '@/hooks/useClock';
import { useI18n } from '@/i18n/I18nProvider';
import { InlineLogViewer, useLiveStdout } from '../common/InlineLogViewer';

type DAGRunDetails = components['schemas']['DAGRunDetails'];
type NodeData = components['schemas']['Node'];

/** The executor of chat.completion, whose stdout is the text of the reply. */
const COMPLETION_EXECUTOR = 'chat';

interface ChatTurnProgressProps {
  dagRun: DAGRunDetails;
  node: NodeData;
  /** The turn started: the step has a log. */
  running: boolean;
}

/** The turn that answers the last message, until its reply is kept. */
export function ChatTurnProgress({
  dagRun,
  node,
  running,
}: ChatTurnProgressProps) {
  const { ts } = useI18n();
  const started = running ? Date.parse(node.startedAt) : NaN;
  const seconds = useClock(1000, (now) =>
    Number.isNaN(started) ? 0 : Math.max(0, Math.floor((now - started) / 1000))
  );
  const wait = running ? undefined : workerWait(dagRun);
  const selector = formatWorkerSelector(wait?.workerSelector);
  let state = ts('Working on the reply');
  if (wait)
    state = selector
      ? ts('Message saved. Waits for a worker with {selector}', { selector })
      : ts('Message saved. Waits for a worker');
  return (
    <div className="space-y-2">
      <div className="flex items-center gap-2.5 text-sm">
        <span
          aria-hidden="true"
          className="h-2 w-2 shrink-0 animate-pulse rounded-full bg-primary motion-reduce:animate-none"
        />
        <span role="status" className="font-semibold">
          {state}
        </span>
        {seconds > 0 && (
          <span className="text-xs tabular-nums text-muted-foreground">
            {seconds} s
          </span>
        )}
      </div>
      {running &&
        (node.step.executorConfig?.type === COMPLETION_EXECUTOR ? (
          <StreamedReply dagRun={dagRun} stepName={node.step.name} />
        ) : (
          <TurnLog dagRun={dagRun} stepName={node.step.name} />
        ))}
    </div>
  );
}

interface TurnOutputProps {
  dagRun: DAGRunDetails;
  stepName: string;
}

/** The reply of a chat.completion turn as the model writes it. */
function StreamedReply({ dagRun, stepName }: TurnOutputProps) {
  const { data, error, retry } = useLiveStdout({
    dagName: dagRun.name,
    dagRunId: dagRun.dagRunId,
    stepName,
    dagRun,
  });
  return (
    <>
      {data?.content && (
        <Markdown content={data.content} className="text-base" imagesAsLinks />
      )}
      {!!error && <InlineLoadError error={error} onRetry={retry} />}
    </>
  );
}

/** The log of an agent's turn, which is read only while it is open. */
function TurnLog({ dagRun, stepName }: TurnOutputProps) {
  const { ts } = useI18n();
  const [open, setOpen] = useState(false);
  return (
    <details onToggle={(event) => setOpen(event.currentTarget.open)}>
      <summary className="cursor-pointer text-xs text-muted-foreground">
        {ts('Show log')}
      </summary>
      {open && (
        <div className="mt-2">
          <InlineLogViewer
            dagName={dagRun.name}
            dagRunId={dagRun.dagRunId}
            stepName={stepName}
            stream={Stream.stdout}
            dagRun={dagRun}
            live
            sse
          />
        </div>
      )}
    </details>
  );
}
