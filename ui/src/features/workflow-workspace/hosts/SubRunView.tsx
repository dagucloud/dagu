// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  Archive,
  Bot,
  ChevronDown,
  ChevronUp,
  FileCode,
  GanttChart,
  GitBranch,
  History,
  Info,
  Link2,
  ListChecks,
  Maximize2,
  MessageSquare,
  Network,
  Package,
  ScrollText,
  X,
} from 'lucide-react';
import {
  lazy,
  Suspense,
  useContext,
  useId,
  useMemo,
  useState,
  type ReactElement,
} from 'react';
import { NodeStatus, Stream, type components } from '@/api/v1/schema';
import { CopyButton } from '@/components/ui/copy-button';
import { IconButton } from '@/components/ui/icon-button';
import StatusChip from '@/components/ui/status-chip';
import { Button } from '@/components/ui/button';
import { Dialog, DialogContent, DialogTitle } from '@/components/ui/dialog';
import { StepDetails } from '@/features/dags/components/step-details/StepDetails';
import { StepFactsLine } from '../step/StepFactsLine';
import { StepHistory } from '../history/StepHistory';
import { stepHistory } from '../history/stepHistoryModel';
import { TabStrip, tabStripTabId } from '@/components/ui/tab-strip';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { RunMetaLine } from '@/features/dag-runs/components/common/RunMetaLine';
import {
  RunError,
  RunNodeProgress,
  RunStatusMessage,
} from '@/features/dags/components/common/RunSummaryBlocks';
import { AgentTimeline } from '@/features/dags/components/agent/AgentTimeline';
import { TaskChecklistTab } from '@/features/dags/components/agent/TaskChecklistTab';
import { AgentSessionTab } from '@/features/dags/components/agent-session/AgentSessionTab';
import ArtifactsTab from '@/features/dags/components/artifacts/ArtifactsTab';
import { ChatHistoryTab } from '@/features/dags/components/chat-history/ChatHistoryTab';
import { useOpenSubRun } from '@/features/dags/components/common/SubRunStackModal';
import ExecutionLog from '@/features/dags/components/dag-execution/ExecutionLog';
import StepLog from '@/features/dags/components/dag-execution/StepLog';
import { runViewFacts } from '@/features/dags/lib/runViewTabs';
import { useCanvasOverlay } from '@/features/visual-editor/run/useRunOverlay';
import { useI18n } from '@/i18n/I18nProvider';
import { cn } from '@/lib/utils';
import type { ApiNode } from '../contracts';
import { useWorkflowShare } from '../bar/useWorkflowShare';
import { WorkspaceDataContext } from '../data/context';
import { hasNodeRuns, nodesByStep } from '../data/runFacts';
import { RunTimelineWithOpener } from '../dock/tabs/runTabBodies';
import { NodeRunsPanel } from '../nodes/NodeRunsPanel';
import { StepFactsContent, StepRunButtons } from '../step/StepFacts';
import {
  LogPageLink,
  runLogPageURL,
  stepLogPageURL,
} from '../step/StepLogPane';
import { StepManualActions } from '../step/StepManualActions';
import type { StepRunTarget } from '../step/StepRunView';
import { StepSubRunStrip } from '../step/StepSubRunStrip';
import {
  allSubRunsOf,
  useStepRunActions,
  useStepSubRunsOpener,
} from '../step/useStepRunActions';
import { Z } from '../zLayers';

const DetailsCanvas = lazy(
  () => import('@/features/visual-editor/DetailsCanvas')
);
const DAGSpecReadOnly = lazy(
  () => import('@/features/dags/components/dag-editor/DAGSpecReadOnly')
);

type DAGRunDetails = components['schemas']['DAGRunDetails'];
type DAGDetails = components['schemas']['DAGDetails'];

/** The definition that a run ran: its steps and its handlers. */
function dagOfRun(run: DAGRunDetails): DAGDetails {
  return {
    name: run.name,
    steps: run.nodes.map((node) => node.step),
    handlerOn: {
      init: run.onInit?.step,
      success: run.onSuccess?.step,
      failure: run.onFailure?.step,
      abort: run.onAbort?.step,
      exit: run.onExit?.step,
      wait: run.onWait?.step,
    },
  } as DAGDetails;
}

/**
 * A child run on the sub-run stack, in the form of the workflow page: the
 * facts of the run, its graph with the state of each step, and the facts,
 * actions and log of the picked step. Opening a step that has child runs (a double click or
 * Enter) opens them on the same stack.
 */
export function SubRunView({
  run,
  initialStep,
  onChanged,
}: {
  run: DAGRunDetails;
  /** A step to show when the run opens. */
  initialStep?: string;
  /** Called after a step action changed the run: the host reads it again. */
  onChanged?(): void;
}): ReactElement {
  const dag = useMemo(() => dagOfRun(run), [run]);
  const overlay = useCanvasOverlay(run);
  // A run that waits for a person opens on the step that waits.
  const [picked, setPicked] = useState<string | null>(
    () =>
      initialStep ??
      run.nodes.find((node) => node.status === NodeStatus.Waiting)?.step.name ??
      null
  );
  const subRuns = useStepSubRunsOpener();
  // The canvas draws the lifecycle handlers too: a click on one opens it.
  const nodeByStep = useMemo(() => nodesByStep(run), [run]);
  const nodeOf = (step: string) => nodeByStep.get(step);

  const openStep = (step: string) => {
    const node = nodeOf(step);
    if (node?.nodeRuns) openNodes();
    else if (node && allSubRunsOf(node).length > 0) subRuns.open(node, run);
    else setPicked(step);
  };

  const pickedNode = picked === null ? undefined : nodeOf(picked);
  const [activity, setActivity] = useState<ActivityView>({
    tab: 'timeline',
    open: true,
  });
  const openNodes = () => setActivity({ tab: 'nodes', open: true });

  return (
    <div className="flex h-full min-h-0 flex-col gap-3">
      <section className="flex flex-col gap-2">
        <div className="flex flex-wrap items-center gap-2">
          <StatusChip status={run.status} size="sm">
            {run.statusLabel}
          </StatusChip>
          <RunStatusMessage status={run.status} />
          <SubRunLink run={run} />
        </div>
        <RunMetaLine dagRun={run} />
        <RunNodeProgress nodes={run.nodes} />
        <RunError error={run.error} />
      </section>
      <div className="relative min-h-[240px] flex-1">
        <Suspense fallback={<div className="h-full rounded-md bg-muted/30" />}>
          <DetailsCanvas
            dag={dag}
            overlay={overlay}
            className="h-full min-h-0"
            onSelectStep={setPicked}
            onOpenStep={openStep}
          />
        </Suspense>
        {picked !== null && pickedNode && (
          <RunStepPane
            // Each step opens on its own tab and stream.
            key={picked}
            run={run}
            node={pickedNode}
            onClose={() => setPicked(null)}
            onChanged={onChanged}
            onOpenAgent={() => setActivity({ tab: 'agent', open: true })}
            onOpenNodes={openNodes}
          />
        )}
      </div>
      <SubRunActivity
        run={run}
        view={activity}
        onViewChange={setActivity}
        onChanged={onChanged}
      />
      {subRuns.picker}
    </div>
  );
}

/**
 * Copies the link that opens this run on the sub-run stack of its root run,
 * as the Copy link of a run in the bar.
 */
function SubRunLink({ run }: { run: DAGRunDetails }): ReactElement {
  const { ts } = useI18n();
  const { getRunLink } = useWorkflowShare(usePageFile(run));
  return (
    <CopyButton
      size="sm"
      icon={Link2}
      className="ml-auto"
      text={() =>
        getRunLink(
          {
            name: run.rootDAGRunName || run.name,
            dagRunId: run.rootDAGRunId || run.dagRunId,
          },
          run.dagRunId
        )
      }
      label={ts('Copy link to this run')}
      copiedLabel={ts('Link copied')}
    />
  );
}

/** The workflow file of the page, which the log pages of a child run name. */
function usePageFile(run: DAGRunDetails): string {
  return useContext(WorkspaceDataContext)?.fileName ?? run.name;
}

type ActivityTab =
  | 'timeline'
  | 'log'
  | 'nodes'
  | 'agent'
  | 'chat'
  | 'tasks'
  | 'artifacts'
  | 'definition';

interface ActivityView {
  tab: ActivityTab;
  open: boolean;
}

/**
 * The record of the run under its graph, as the Activity panel of the
 * workflow page: the timeline of its steps, its run log, the agent sessions,
 * chats and tasks that it has, its artifacts and the definition that it ran.
 * A child row of the timeline or of the agent timeline opens on the same
 * stack. The panel folds to its tab row.
 */
function SubRunActivity({
  run,
  view,
  onViewChange,
  onChanged,
}: {
  run: DAGRunDetails;
  view: ActivityView;
  onViewChange(view: ActivityView): void;
  onChanged?(): void;
}): ReactElement {
  const { ts } = useI18n();
  const fileName = usePageFile(run);
  const remoteNode = useRemoteNode();
  const openOnStack = useOpenSubRun();
  // As the Artifacts tab of the page: a child run that kept no artifacts
  // reads as empty, not as storage turned off.
  const artifactsEnabled =
    !!useContext(WorkspaceDataContext)?.dagData.dag?.artifacts?.enabled;
  const facts = runViewFacts(run, { artifactEnabled: artifactsEnabled });
  const events = run.agentEvents ?? [];
  const idPrefix = useId();
  const [agentStep, setAgentStep] = useState('');
  const tabs = [
    { id: 'timeline', label: ts('Timeline'), icon: GanttChart },
    { id: 'log', label: ts('Run log'), icon: ScrollText },
    ...(hasNodeRuns(run)
      ? [{ id: 'nodes', label: ts('Nodes'), icon: Network }]
      : []),
    ...(facts.hasAgentSessions || events.length > 0
      ? [{ id: 'agent', label: ts('Agent'), icon: Bot }]
      : []),
    ...(facts.hasChatSteps
      ? [{ id: 'chat', label: ts('Chat'), icon: MessageSquare }]
      : []),
    ...(facts.hasAgentTasks
      ? [{ id: 'tasks', label: ts('Tasks'), icon: ListChecks }]
      : []),
    { id: 'artifacts', label: ts('Artifacts'), icon: Archive },
    { id: 'definition', label: ts('Definition'), icon: FileCode },
  ];
  // A tab that the run no longer has shows the timeline.
  const tab = tabs.some((t) => t.id === view.tab) ? view.tab : 'timeline';
  const open = view.open;
  const setOpen = (next: boolean) => onViewChange({ tab, open: next });
  return (
    <section
      aria-label={ts('Activity')}
      className={cn(
        'flex shrink-0 flex-col rounded-md border border-border bg-card',
        open && 'h-[40%] min-h-[200px]'
      )}
    >
      <div className="flex shrink-0 items-center gap-1 border-b border-border pr-1">
        <TabStrip
          label={ts('Activity')}
          idPrefix={idPrefix}
          className="min-w-0 flex-1 px-2"
          tabs={tabs}
          value={tab}
          onChange={(id) =>
            onViewChange({ tab: id as ActivityTab, open: true })
          }
        />
        <IconButton
          icon={open ? ChevronDown : ChevronUp}
          size="sm"
          label={ts(open ? 'Hide activity' : 'Show activity')}
          onClick={() => setOpen(!open)}
        />
      </div>
      {open && (
        <div
          role="tabpanel"
          aria-labelledby={tabStripTabId(idPrefix, tab)}
          className="min-h-0 flex-1 overflow-auto"
        >
          {tab === 'timeline' && (
            <RunTimelineWithOpener details={run} className="p-2" />
          )}
          {tab === 'log' && (
            <div className="h-full min-h-0 p-2">
              <ExecutionLog
                name={run.name}
                dagRunId={run.dagRunId}
                dagRun={run}
                toolbarExtra={
                  <LogPageLink
                    to={runLogPageURL({ fileName, holder: run, remoteNode })}
                  />
                }
              />
            </div>
          )}
          {tab === 'nodes' && (
            <div className="p-2">
              <NodeRunsPanel details={run} />
            </div>
          )}
          {tab === 'agent' && (
            <div className="space-y-4 p-2">
              {events.length > 0 && (
                <AgentTimeline
                  events={events}
                  onOpenChildRun={(event) => {
                    if (!event.childDagRunId || !openOnStack) return;
                    openOnStack({
                      name: event.childDagName || event.name || 'child',
                      dagRunId: event.childDagRunId,
                    });
                  }}
                />
              )}
              <AgentSessionTab
                dagRun={run}
                onChanged={() => onChanged?.()}
                selectedStep={agentStep}
                onSelectedStepChange={setAgentStep}
              />
            </div>
          )}
          {tab === 'chat' && (
            <div className="p-2">
              <ChatHistoryTab dagRun={run} onChanged={() => onChanged?.()} />
            </div>
          )}
          {tab === 'tasks' && (
            <div className="p-2">
              <TaskChecklistTab tasks={run.agentTasks ?? []} />
            </div>
          )}
          {tab === 'artifacts' && (
            <ArtifactsTab
              dagRun={run}
              artifactEnabled={artifactsEnabled}
              className="h-full min-h-0"
              fillHeight
            />
          )}
          {tab === 'definition' && (
            <Suspense fallback={null}>
              <DAGSpecReadOnly
                dagName={run.rootDAGRunName || run.name}
                dagRunId={run.rootDAGRunId || run.dagRunId}
                subDAGRunId={run.dagRunId}
                className="p-2"
              />
            </Suspense>
          )}
        </div>
      )}
    </section>
  );
}

type PaneTab = 'details' | 'log' | 'history' | 'output';

/**
 * Retry and status stay above the tabs, with facts and approval in Details
 * and logs in Log. Only a step that waits for a person opens on Details.
 */
function RunStepPane({
  run,
  node,
  onClose,
  onChanged,
  onOpenAgent,
  onOpenNodes,
}: {
  run: DAGRunDetails;
  node: ApiNode;
  onClose(): void;
  onChanged?(): void;
  /** Shows the agent sessions of the run, where a waiting agent is answered. */
  onOpenAgent(): void;
  /** Shows the node runs of the run. */
  onOpenNodes(): void;
}): ReactElement {
  const { ts } = useI18n();
  const step = node.step.name;
  const fileName = usePageFile(run);
  const remoteNode = useRemoteNode();
  const idPrefix = useId();
  const actions = useStepRunActions({ holder: run, onChanged });
  const [showStep, setShowStep] = useState(false);
  const [tab, setTab] = useState<PaneTab>(
    node.status === NodeStatus.Waiting ? 'details' : 'log'
  );
  const [stream, setStream] = useState<Stream>(Stream.stdout);
  const target = useMemo<StepRunTarget>(
    () => ({ step, subRun: { dagName: run.name, subDAGRunId: run.dagRunId } }),
    [run.dagRunId, run.name, step]
  );
  const openLogs = (t: StepRunTarget) => {
    setStream(t.stream === 'stderr' ? Stream.stderr : Stream.stdout);
    setTab('log');
  };
  return (
    <aside
      aria-label={ts('Details of {step}', { step })}
      className={cn(
        'absolute inset-y-0 right-0 flex w-[min(32rem,60%)] flex-col rounded-r-md border-l border-border bg-card shadow-lg shadow-foreground/10',
        Z.canvasOverlay
      )}
    >
      <header className="flex h-10 shrink-0 items-center gap-2 border-b border-border px-3">
        <h3 className="min-w-0 flex-1 truncate text-sm font-semibold text-foreground">
          {step}
        </h3>
        <IconButton icon={X} size="sm" label={ts('Close')} onClick={onClose} />
      </header>
      <StepFactsLine node={node} />
      <StepRunButtons node={node} actions={actions}>
        {actions.can(step).subRuns && (
          <Button
            type="button"
            variant="outline"
            size="xs"
            onClick={(event) =>
              actions.openSubRun(step, {
                newTab: event.metaKey || event.ctrlKey,
              })
            }
          >
            <GitBranch aria-hidden="true" />
            {ts('Open sub-run')}
          </Button>
        )}
        <Button
          type="button"
          variant="outline"
          size="xs"
          onClick={() => setShowStep(true)}
        >
          <Maximize2 aria-hidden="true" />
          {ts('Open step')}
        </Button>
      </StepRunButtons>
      {showStep && (
        <Dialog open onOpenChange={setShowStep}>
          <DialogContent className="max-h-[85vh] overflow-auto">
            <DialogTitle>{step}</DialogTitle>
            <StepDetails step={node.step} />
          </DialogContent>
        </Dialog>
      )}
      {actions.dialogs}
      <TabStrip
        label={ts('Step')}
        idPrefix={idPrefix}
        className="shrink-0 border-b border-border px-2"
        tabs={[
          { id: 'details', label: ts('Details'), icon: Info },
          { id: 'log', label: ts('Log'), icon: ScrollText },
          { id: 'history', label: ts('History'), icon: History },
          { id: 'output', label: ts('Output'), icon: Package },
        ]}
        value={tab}
        onChange={(id) => setTab(id as PaneTab)}
      />
      <div
        role="tabpanel"
        aria-labelledby={tabStripTabId(idPrefix, tab)}
        className="min-h-0 flex-1 overflow-auto"
      >
        {tab === 'history' ? (
          <StepHistory
            step={step}
            entries={stepHistory([run], step, Date.now())}
            selectedId={run.dagRunId}
            onPick={() => setTab('details')}
            onLog={() => setTab('log')}
          />
        ) : tab === 'output' ? (
          <div className="space-y-2 p-3 text-xs">
            {/* Child runs expose declarations, not the root-only output values endpoint. */}
            {node.step.output || node.step.outputs?.length ? (
              <>
                <div>{ts('Declared outputs')}</div>
                {node.step.output && <code>{node.step.output}</code>}
                {node.step.outputs?.map((output) => (
                  <div key={output.name}>
                    <code>{output.name}</code> {output.type}
                  </div>
                ))}
              </>
            ) : (
              ts('No outputs in this run')
            )}
          </div>
        ) : tab === 'details' ? (
          <div className="space-y-3 p-3">
            <StepFactsContent
              externalToolbar
              actions={actions}
              target={target}
              holder={run}
              node={node}
              onOpenLogs={openLogs}
              onOpenNodes={onOpenNodes}
            />
            <StepManualActions
              holder={run}
              node={node}
              inSubRun
              onChanged={onChanged}
              onOpenAgent={onOpenAgent}
            />
          </div>
        ) : (
          <div className="flex h-full min-h-0 flex-col">
            <StepSubRunStrip
              node={node}
              holder={run}
              onOpenNodes={onOpenNodes}
            />
            <div className="min-h-0 flex-1">
              <StepLog
                dagName={run.name}
                dagRunId={run.dagRunId}
                stepName={step}
                dagRun={run}
                node={node}
                stream={stream}
                onStreamShown={setStream}
                toolbarExtra={
                  <LogPageLink
                    to={stepLogPageURL({
                      fileName,
                      holder: run,
                      remoteNode,
                      step,
                      stream,
                    })}
                  />
                }
              />
            </div>
          </div>
        )}
      </div>
    </aside>
  );
}
