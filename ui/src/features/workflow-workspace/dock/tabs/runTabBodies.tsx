// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useChatPanel } from '../../canvas/ChatPanelContext';
import {
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  type ComponentType,
  type MouseEvent,
  type ReactNode,
  type KeyboardEvent,
} from 'react';
import { NodeStatus, Status, type components } from '@/api/v1/schema';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { HeldContent } from '@/components/HeldContent';
import { useClock } from '@/hooks/useClock';
import { useLastReady } from '@/hooks/useLastReady';
import DAGRunOutputs from '@/features/dag-runs/components/dag-run-details/DAGRunOutputs';
import { buildDAGRunPageURL } from '@/features/dag-runs/lib/dagRunUrls';
import { AgentTimeline } from '@/features/dags/components/agent/AgentTimeline';
import { TaskChecklistTab } from '@/features/dags/components/agent/TaskChecklistTab';
import { AgentSessionTab } from '@/features/dags/components/agent-session/AgentSessionTab';
import { ApprovalResumeAlert } from '@/features/dags/components/approval/ApprovalResumeAlert';
import { ApprovalTab } from '@/features/dags/components/approval/ApprovalTab';
import ArtifactsTab from '@/features/dags/components/artifacts/ArtifactsTab';
import {
  ChatHistoryTab,
  hasChatHistory,
} from '@/features/dags/components/chat-history/ChatHistoryTab';
import {
  ChatStepConversation,
  WaitingChatSteps,
} from '@/features/dags/components/chat-history/ChatStepConversation';
import {
  SubRunOpenProvider,
  useOpenSubRun,
  type SubRunStackEntry,
} from '@/features/dags/components/common/SubRunStackModal';
import { RunError } from '@/features/dags/components/common/RunSummaryBlocks';
import ExecutionLog from '@/features/dags/components/dag-execution/ExecutionLog';
import { HumanTaskResumeAlert } from '@/features/dags/components/human-task/HumanTaskResumeAlert';
import { HumanTasksTab } from '@/features/dags/components/human-task/HumanTasksTab';
import TimelineChart from '@/features/dags/components/visualization/TimelineChart';
import { getManualActionState } from '@/features/dag-runs/lib/manualActionState';
import { useLogRead } from '@/features/dags/hooks/useLogRead';
import { isSubDAGRun } from '@/features/dags/hooks/useStepLogQuery';
import { useStepOutputs } from '@/features/visual-editor/api/useStepOutputs';
import { isRunActive } from '@/features/visual-editor/run/stepRunInfo';
import { useCaptureStepOutputs } from '@/features/visual-editor/run/useCaptureStepOutputs';
import { useI18n } from '@/i18n/I18nProvider';
import { Button } from '@/components/ui/button';
import { PanelMessage } from '@/components/ui/panel-message';
import { isUnstartedNodeStatus } from '@/lib/status-utils';
import { useDock } from '../DockContext';
import { CachedLogs, cachedSteps } from '../CachedLogs';
import { useDockHidden } from '../FreezeWhenHidden';
import { StepFailureBanner } from '../StepFailure';
import { useDockStep } from '../useDockStep';
import type { ApiNode } from '../../contracts';
import { hasNodeRuns } from '../../data/runFacts';
import { ContinuousPanel } from '../../continuous/ContinuousPanel';
import { RunCommandOutput, StepCommandOutput } from '../../nodes/CommandOutput';
import { NodeRunsPanel } from '../../nodes/NodeRunsPanel';
import { pickContinuousNode } from '../../continuous/continuousNode';
import { useWorkspaceUrl } from '../../state/workspaceUrl';
import { StepForeach, isForeachStep } from '../../step/StepForeach';
import { LogPageLink, runLogPageURL, toStream } from '../../step/StepLogPane';
import {
  StepManualActions,
  SubRunWaitingNotice,
  WaitingSubRuns,
} from '../../step/StepManualActions';
import { StepDeclared } from '../../step/StepDeclared';
import { StepOutputRows } from '../../step/StepOutputRows';
import { StepRunView, type StepRunTarget } from '../../step/StepRunView';
import { StepSubRunStrip } from '../../step/StepSubRunStrip';
import { AgentRunSummary } from './AgentRunSummary';
import { logTargetFromUrl } from './logTarget';
import { scopeDetailsToStep } from './stepScope';
import type { DockTabBodyProps, RunTabProps } from './types';
import { useRequestNamespace } from '@/contexts/NamespaceContext';
import { namespaceLink } from '@/lib/namespace';

type AgentEvent = components['schemas']['AgentEvent'];

const SCROLL = 'h-full min-h-0 overflow-auto p-3';

/** The centred message of a tab that has nothing to show yet. */
export function RunTabEmpty({ children }: { children: ReactNode }) {
  return (
    <PanelMessage
      tone="muted"
      align="center"
      className="flex h-full min-h-24 items-center justify-center"
    >
      {children}
    </PanelMessage>
  );
}

/**
 * Gives a run tab the details of the selected run. The key is the run ID, so
 * the tab mounts again when another run is selected. A host that shows one
 * step gives `step`: the tab then reads the run as that step sees it
 * (scopeDetailsToStep), so that no tab shows another step.
 */
function runTab(
  Inner: ComponentType<RunTabProps>,
  name: string
): ComponentType<DockTabBodyProps> {
  function RunTab(props: DockTabBodyProps) {
    const { ts } = useI18n();
    const { step } = props;
    const runDetails = props.run.details;
    const details = useMemo(
      () =>
        runDetails && step ? scopeDetailsToStep(runDetails, step) : runDetails,
      [runDetails, step]
    );
    if (!details) {
      return (
        <RunTabEmpty>
          {ts(
            props.run.hasRun
              ? 'Loading run...'
              : 'This workflow has not run yet.'
          )}
        </RunTabEmpty>
      );
    }
    return (
      <Inner
        key={props.run.ref?.runId ?? details.dagRunId}
        {...props}
        details={details}
      />
    );
  }
  RunTab.displayName = name;
  return RunTab;
}

/**
 * The timeline of a run. Child rows open on the sub-run stack of the
 * workspace; with Ctrl or Cmd they open the run page in a new tab.
 * TimelineChart reads the opener from the context, so this view puts a
 * modifier-aware opener in front of it.
 */
export function RunTimelineWithOpener({
  details,
  className,
}: {
  details: RunTabProps['details'];
  className?: string;
}) {
  const openOnStack = useOpenSubRun();
  const remoteNode = useRemoteNode();
  const namespace = useRequestNamespace();
  const hidden = useDockHidden();
  const newTab = useRef(false);
  const note = (event: MouseEvent | KeyboardEvent) => {
    newTab.current = event.ctrlKey || event.metaKey;
  };
  const open = useCallback(
    (entry: SubRunStackEntry) => {
      if (!newTab.current && openOnStack) {
        openOnStack(entry);
        return;
      }
      window.open(
        namespaceLink(
          buildDAGRunPageURL({
            rootDAGRunName: details.rootDAGRunName || details.name,
            rootDAGRunId: details.rootDAGRunId || details.dagRunId,
            subDAGRunId: entry.dagRunId,
            remoteNode,
          }),
          namespace
        ),
        '_blank'
      );
    },
    [details, openOnStack, namespace, remoteNode]
  );
  return (
    <div className={className} onClickCapture={note} onKeyDownCapture={note}>
      <SubRunOpenProvider value={openOnStack ? open : null}>
        <TimelineChart status={details} visible={!hidden} />
      </SubRunOpenProvider>
    </div>
  );
}

function TimelineBody({ details }: RunTabProps) {
  return <RunTimelineWithOpener details={details} className={SCROLL} />;
}

/** How long after its end a run may still write its outputs. */
const OUTPUTS_SETTLE_MS = 15_000;

/**
 * True for 15 s after the run ended, never while it is active: a run writes
 * its outputs at its end. The shared clock ticks inside that window only, so
 * the value turns false when it closes.
 */
function useEndedRecently(details: RunTabProps['details']): boolean {
  const active = isRunActive(details);
  const finished = Date.parse(details.finishedAt ?? '');
  const recent = (now: number) =>
    !active && Number.isFinite(finished) && now - finished < OUTPUTS_SETTLE_MS;
  return useClock(recent(Date.now()) ? 1000 : null, recent);
}

/**
 * A host that shows one step: a step that did not run in this run (not
 * started, skipped, or not in the run) has no output, so the tab shows what
 * its definition declares.
 */
function stepHasNoOutput(run: RunTabProps['run'], step: string): boolean {
  const status = run.nodeByStep.get(step)?.status;
  return (
    status === undefined ||
    isUnstartedNodeStatus(status) ||
    status === NodeStatus.Skipped
  );
}

/**
 * The Output tab of a step of a sub-run. The API has no route for the
 * outputs of one step of a sub-run, and the list of the run holds the
 * outputs of other steps.
 */
export function SubRunStepOutputs() {
  const { ts } = useI18n();
  return (
    <PanelMessage tone="muted" align="start" className="p-0">
      {ts('The outputs of a step of a sub-run are not available here.')}
    </PanelMessage>
  );
}

/** The outputs of one step that ran. Only a root run has the route. */
function StepOutputsBody({
  details,
  step,
  status,
  fileName,
}: {
  details: RunTabProps['details'];
  step: string;
  status: NodeStatus | undefined;
  fileName: string;
}) {
  const { ts } = useI18n();
  const readable = !isSubDAGRun(details);
  const { data, error, mutate } = useStepOutputs(
    details.name,
    readable ? details.dagRunId : null,
    readable ? step : null
  );
  // A step writes its outputs as it ends, so a read while it ran found none:
  // they are read again each time its status changes.
  const readAtStatus = useRef(status);
  useEffect(() => {
    if (readAtStatus.current === status) return;
    readAtStatus.current = status;
    void mutate();
  }, [status, mutate]);
  // The outputs that this tab shows go to the cache of the browser.
  useCaptureStepOutputs({
    fileName: readable ? fileName : undefined,
    dagName: details.name,
    runId: readable ? details.dagRunId : null,
    step,
    data,
  });
  if (!readable) return <SubRunStepOutputs />;
  if (error && !data) {
    return (
      <PanelMessage tone="error" align="start" className="p-0">
        {ts('Could not load {thing}', {
          thing: ts('the outputs of this step'),
        })}
      </PanelMessage>
    );
  }
  if (!data) {
    return (
      <PanelMessage tone="muted" align="start" className="p-0">
        {ts('Loading outputs...')}
      </PanelMessage>
    );
  }
  if (data.outputs.length === 0 && !data.outputVariable) {
    return (
      <PanelMessage tone="muted" align="start" className="p-0">
        {ts('No outputs in this run')}
      </PanelMessage>
    );
  }
  return (
    <StepOutputRows
      outputVariable={data.outputVariable}
      outputs={data.outputs}
    />
  );
}

function RunOutputsList({ details }: { details: RunTabProps['details'] }) {
  const pollWhileEmpty = useEndedRecently(details);
  return (
    <>
      {/* The outputs load once: they load again when the status changes,
          as a running run has none yet. */}
      <DAGRunOutputs
        key={details.status}
        dagName={details.name}
        dagRunId={details.dagRunId}
        padded={false}
        bare
        prettyValues
        pollWhileEmpty={pollWhileEmpty}
      />
    </>
  );
}

function OutputsBody({ run, details, step, fileName }: RunTabProps) {
  if (step && stepHasNoOutput(run, step)) {
    return (
      <div className={SCROLL}>
        <StepDeclared step={step} node={run.nodeByStep.get(step)} />
      </div>
    );
  }
  return (
    <div className={SCROLL}>
      {step ? (
        <StepOutputsBody
          details={details}
          step={step}
          status={run.nodeByStep.get(step)?.status}
          fileName={fileName}
        />
      ) : (
        <RunOutputsList details={details} />
      )}
    </div>
  );
}

function ArtifactsBody({ details, dag, step }: RunTabProps) {
  // The artifacts of a run are not tied to a step: a step view has no such tab.
  if (step) return null;
  return (
    <ArtifactsTab
      dagRun={details}
      artifactEnabled={!!dag.artifacts?.enabled}
      className="h-full min-h-0"
      fillHeight
    />
  );
}

/** Human tasks and approval gates of the run, as one tab. */
function ActionsBody({ run, details, step }: RunTabProps) {
  const { ts } = useI18n();
  const chatPanel = useChatPanel();
  const {
    hasHumanTaskWork,
    waitingApprovalNodes,
    waitingHumanTaskNodes,
    waitingSubRunNodes,
    waitingChatNodes,
  } = getManualActionState(details);
  if (step) {
    // A host that shows one step: the cards of this step only. An agent that
    // waits is answered in the Agent tab of the same strip, so the link of
    // StepManualActions to the dock is off (inSubRun).
    const waits = [
      ...waitingApprovalNodes,
      ...waitingHumanTaskNodes,
      ...waitingSubRunNodes,
    ].some((n) => n.step.name === step);
    const chat = waitingChatNodes.find((n) => n.step.name === step);
    const waiting = details.status === Status.Waiting;
    const resumePending =
      (waiting || details.status === Status.Queued) &&
      details.approvalResumePending;
    const taskResumePending = waiting && details.humanTaskResumePending;
    if (!waits && !chat && !resumePending && !taskResumePending) {
      return <RunTabEmpty>{ts('This step needs no action.')}</RunTabEmpty>;
    }
    return (
      <div className={`${SCROLL} space-y-4`}>
        {resumePending && <ApprovalResumeAlert dagRun={details} />}
        {taskResumePending && (
          <HumanTaskResumeAlert dagRun={details} onChanged={run.refresh} />
        )}
        <StepManualActions
          holder={details}
          node={run.nodeByStep.get(step)}
          inSubRun
        />
        {chat && (
          <ChatStepConversation
            dagRun={details}
            node={chat}
            onChanged={() => void run.refresh()}
          />
        )}
      </div>
    );
  }
  return (
    <div className={`${SCROLL} space-y-4`}>
      {(details.status === Status.Waiting ||
        details.status === Status.Queued) &&
        details.approvalResumePending && (
          <ApprovalResumeAlert dagRun={details} />
        )}
      {hasHumanTaskWork && (
        <HumanTasksTab dagRun={details} onChanged={run.refresh} bare />
      )}
      {waitingApprovalNodes.length > 0 && (
        <ApprovalTab
          dagRun={details}
          dagName={details.name}
          bare
          onChanged={() => void run.refresh()}
        />
      )}
      {/* A chat has one place: the right column where the page has it. */}
      {chatPanel.available &&
        !isSubDAGRun(details) &&
        waitingChatNodes.map((node) => (
          <div
            key={node.step.name}
            className="flex items-center justify-between gap-2 text-sm"
          >
            <span>
              {ts('{step} is waiting for your reply.', {
                step: node.step.name,
              })}
            </span>
            <Button
              type="button"
              size="sm"
              variant="outline"
              onClick={() => chatPanel.open(node.step.name)}
            >
              {ts('Reply')}
            </Button>
          </div>
        ))}
      {(!chatPanel.available || isSubDAGRun(details)) &&
        waitingChatNodes.length > 0 && (
          <WaitingChatSteps
            dagRun={details}
            bare
            onChanged={() => void run.refresh()}
          />
        )}
      {/* The actions that wait in the runs that the steps called. */}
      {waitingSubRunNodes.map((node) => (
        <WaitingSubRuns
          key={node.step.name}
          holder={details}
          node={node}
          onChanged={() => void run.refresh()}
          fallback={<SubRunWaitingNotice holder={details} node={node} named />}
        />
      ))}
    </div>
  );
}

/** The step named by ?step when it has an agent session, else null. */
function sessionStep(
  details: RunTabProps['details'],
  step: string | null
): string | null {
  if (step === null) return null;
  const found = details.nodes?.some(
    (node) => node.step.name === step && !!node.agentSession
  );
  return found ? step : null;
}

/** The transcript of a chat or agent step that started. */
function StepChat({
  details,
  step,
}: {
  details: RunTabProps['details'];
  step: string;
}) {
  const { ts } = useI18n();
  const node = details.nodes?.find((n) => n.step.name === step);
  if (!node || !hasChatHistory(node)) return null;
  if (isUnstartedNodeStatus(node.status)) return null;
  return (
    <section className="space-y-1" aria-label={ts('Chat')}>
      <div className="text-xs font-medium text-muted-foreground">
        {ts('Chat')}
      </div>
      <ChatHistoryTab dagRun={details} stepName={step} />
    </section>
  );
}

/**
 * The decision timeline of an agent run above its sessions. A host that
 * shows one step opens its session and adds its transcript.
 */
function AgentBody({ run, details, step }: RunTabProps) {
  const [url] = useWorkspaceUrl();
  const openOnStack = useOpenSubRun();
  const focus = step ?? url.step;
  const linked = sessionStep(details, focus);
  const [selected, setSelected] = useState(linked ?? '');
  const [seenStep, setSeenStep] = useState(focus);
  if (focus !== seenStep) {
    setSeenStep(focus);
    if (linked) setSelected(linked);
  }

  const events = details.agentEvents ?? [];
  const openChild = useCallback(
    (event: AgentEvent) => {
      if (!event.childDagRunId || !openOnStack) return;
      openOnStack({
        name: event.childDagName || event.name || 'child',
        dagRunId: event.childDagRunId,
      });
    },
    [openOnStack]
  );

  return (
    <div className={`${SCROLL} space-y-4`}>
      {step && <StepChat details={details} step={step} />}
      <AgentRunSummary details={details} />
      {events.length > 0 && (
        <AgentTimeline events={events} onOpenChildRun={openChild} />
      )}
      <AgentSessionTab
        dagRun={details}
        onChanged={run.refresh}
        selectedStep={selected}
        onSelectedStepChange={setSelected}
      />
    </div>
  );
}

function ChatBody({ run, details, step }: RunTabProps) {
  const own = step
    ? details.nodes?.find((n) => n.step.name === step)
    : undefined;
  return (
    <div className={SCROLL}>
      <ChatHistoryTab
        dagRun={details}
        stepName={own && hasChatHistory(own) ? step : undefined}
        onChanged={() => void run.refresh()}
      />
    </div>
  );
}

function TasksBody({ details, step }: RunTabProps) {
  // The tasks of an agent run are not tied to a step: a step view has no such tab.
  if (step) return null;
  return (
    <div className={SCROLL}>
      <TaskChecklistTab tasks={details.agentTasks ?? []} />
    </div>
  );
}

/**
 * The continuous step of the run: the selected step when it is continuous,
 * else the first one. A sub-run has no route for the samples.
 */
function ContinuousBody({ details, step }: RunTabProps) {
  const { ts } = useI18n();
  const dockStep = useDockStep();
  const node = pickContinuousNode(details, step ?? dockStep);
  if (!node) return <RunTabEmpty>{ts('No samples yet')}</RunTabEmpty>;
  if (isSubDAGRun(details)) {
    return (
      <RunTabEmpty>
        {ts('The samples of a step of a sub-run are not available here.')}
      </RunTabEmpty>
    );
  }
  return (
    <ContinuousPanel
      // One panel for each step: the window and the selection start again.
      key={node.step.name}
      name={details.name}
      runId={details.dagRunId}
      node={node}
      active={isRunActive(details)}
      startedAt={details.startedAt}
    />
  );
}

/**
 * The node runs of the run, one row per node. The column of the shown or
 * selected step is marked. The table holds every step with nodes, so it reads
 * the whole run, not the run scoped to the shown step.
 */
function NodesBody({ run, details, step }: RunTabProps) {
  const dockStep = useDockStep();
  return (
    <div className={SCROLL}>
      <NodeRunsPanel
        details={run.details ?? details}
        step={step ?? dockStep ?? undefined}
      />
    </div>
  );
}

/**
 * The step log that ?step names, or the step that the auto-open chose. A
 * failed step opens on stderr, where the text of the failure is, and a step
 * with nodes on the output of its hosts. Without a step, the scheduler log and
 * the command output of the run.
 */
function LogBody(props: RunTabProps) {
  const { run, details, step } = props;
  const [url] = useWorkspaceUrl();
  const { autoStep } = useDock();
  // A host that shows one step names it, and the URL does not choose.
  const linked = step ? { step } : logTargetFromUrl(url, details);
  const auto =
    linked === null && autoStep && run.nodeByStep.has(autoStep.step)
      ? autoStep
      : null;
  const chosen: StepRunTarget | null =
    linked ?? (auto ? { ...auto, stream: auto.stream ?? 'stderr' } : null);
  const node = chosen ? run.nodeByStep.get(chosen.step) : undefined;
  const ownLog = !chosen?.subRun && !chosen?.foreach;
  const onNodes = ownLog && !!node?.nodeRuns;
  const target: StepRunTarget | null =
    chosen && onNodes
      ? { ...chosen, stream: linked?.stream }
      : chosen && !chosen.stream && ownLog && node?.status === NodeStatus.Failed
        ? { ...chosen, stream: 'stderr' }
        : chosen;

  // The log before stays until the one that opens is read. The viewer of a
  // sub run or of a foreach item, and the output of hosts, read on their own.
  const logKey = JSON.stringify(target && { ...target, stream: undefined });
  const [shownKey, setShownKey] = useState(logKey);
  const opening = logKey !== shownKey;
  const waits =
    opening && (target ? !!node && ownLog && !onNodes : !hasNodeRuns(details));
  const read = useLogRead(
    details,
    target && { name: target.step, stream: toStream(target.stream) },
    waits
  );
  const ready = !waits || read;
  if (opening && ready) setShownKey(logKey);
  const next = { ...props, target, node, onNodes };
  const shown = useLastReady(next, ready);
  return (
    <HeldContent held={shown !== next} className="h-full min-h-0">
      <ShownLog {...shown} />
    </HeldContent>
  );
}

/** The log of target, or of the run without one. */
function ShownLog({
  details,
  step,
  fileName,
  selectTab,
  target,
  node,
  onNodes,
}: RunTabProps & {
  target: StepRunTarget | null;
  /** The node of the step of target in the run. */
  node: ApiNode | undefined;
  /** The step has the output of its hosts. */
  onNodes: boolean;
}) {
  const { ts } = useI18n();
  const remoteNode = useRemoteNode();
  const [, setUrl] = useWorkspaceUrl();
  const { openStep } = useDock();
  if (target) {
    if (!node) {
      return (
        <RunTabEmpty>
          {ts('This step did not run in the selected run.')}
        </RunTabEmpty>
      );
    }
    const foreachItems = !target.foreach && isForeachStep(node);
    const stepLog = (
      <StepRunView
        // The stream is not in the key: the viewer switches it in place,
        // and a remount would empty the log while the other stream loads.
        key={JSON.stringify({ ...target, stream: undefined })}
        target={target}
        variant="logs"
      />
    );
    return (
      <div className="flex h-full min-h-0 flex-col">
        {/* The error is the one of a step of this run, not of a sub run. */}
        {!target.subRun && (
          <StepFailureBanner
            step={target.step}
            // The log of a foreach item is the log of a body step, not the
            // stderr of the step that the banner describes.
            stream={target.foreach ? undefined : target.stream}
            className="shrink-0"
          />
        )}
        {!target.subRun && !target.foreach && (
          <StepSubRunStrip
            node={node}
            holder={details}
            onOpenNodes={selectTab ? () => selectTab('nodes') : undefined}
          />
        )}
        {foreachItems &&
          (step ? (
            // The node view lists the items, with their failures, over the
            // raw output of the step; a body step log opens in the panel.
            <div className="max-h-[50%] shrink-0 overflow-auto border-b px-3 py-2">
              <StepForeach
                node={node}
                holder={details}
                onOpenLogs={(t) => openStep(t)}
              />
            </div>
          ) : (
            // The log of a foreach step is its raw output: the items, with
            // their failures, are in the node view.
            <div className="flex shrink-0 items-center gap-2 border-b px-3 py-1 text-xs text-muted-foreground">
              <span>{ts('This step runs once for each item.')}</span>
              <Button
                type="button"
                variant="ghost"
                size="xs"
                onClick={() =>
                  setUrl(
                    { step: target.step, ndv: 'expanded' },
                    { replace: true }
                  )
                }
              >
                {ts('View items')}
              </Button>
            </div>
          ))}
        <div className="min-h-0 flex-1">
          {onNodes ? (
            <StepCommandOutput
              key={target.step}
              details={details}
              step={node}
              stream={target.stream}
            >
              {stepLog}
            </StepCommandOutput>
          ) : (
            stepLog
          )}
        </div>
      </div>
    );
  }
  return (
    <div className="flex h-full min-h-0 flex-col">
      {/* A run that failed outside its steps has its reason here only: no
          step names it, and the log can be empty. */}
      {details.error && (
        <div className="max-h-[50%] shrink-0 overflow-auto px-3 pt-2">
          <RunError error={details.error} />
        </div>
      )}
      {/* The padding keeps the first row clear of the panel edges; the log
          scrolls inside this box. The facts of the run are in the run
          header. */}
      <div
        data-testid="ww-run-log"
        className="min-h-0 flex-1 overflow-hidden px-3 pb-2 pt-2"
      >
        <RunCommandOutput details={details}>
          <ExecutionLog
            name={details.name}
            dagRunId={details.dagRunId}
            dagRun={details}
            toolbarExtra={
              <LogPageLink
                to={runLogPageURL({ fileName, holder: details, remoteNode })}
              />
            }
            // The reused steps ran before the run: the log puts their lines
            // before its own, or after them when the newest line is at the top.
            cachedLines={
              cachedSteps(details).length > 0
                ? (mode) => <CachedLogs details={details} mode={mode} />
                : undefined
            }
          />
        </RunCommandOutput>
      </div>
    </div>
  );
}

export const TimelineTab = runTab(TimelineBody, 'TimelineTab');
export const OutputsTab = runTab(OutputsBody, 'OutputsTab');
export const ArtifactsDockTab = runTab(ArtifactsBody, 'ArtifactsDockTab');
export const ActionsTab = runTab(ActionsBody, 'ActionsTab');
export const AgentTab = runTab(AgentBody, 'AgentTab');
export const ChatTab = runTab(ChatBody, 'ChatTab');
export const TasksTab = runTab(TasksBody, 'TasksTab');
export const ContinuousTab = runTab(ContinuousBody, 'ContinuousTab');
export const NodesTab = runTab(NodesBody, 'NodesTab');
export const LogTab = runTab(LogBody, 'LogTab');
