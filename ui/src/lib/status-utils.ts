import {
  NodeStatus,
  NodeStatusLabel,
  Status,
  StatusLabel,
  WaitKind,
  type components,
} from '@/api/v1/schema';

const STATUS_LABEL_TEXT: Record<StatusLabel | NodeStatusLabel, string> = {
  not_started: 'Not started',
  running: 'Running',
  failed: 'Failed',
  aborted: 'Aborted',
  succeeded: 'Succeeded',
  queued: 'Queued',
  partially_succeeded: 'Partially succeeded',
  waiting: 'Waiting',
  rejected: 'Rejected',
  skipped: 'Skipped',
  retrying: 'Retrying',
  on_hold: 'On hold',
};

/**
 * Returns the English display text for an API status label such as
 * `partially_succeeded`. Unknown labels are returned unchanged.
 */
export function statusLabelText(label: string): string {
  return Object.prototype.hasOwnProperty.call(STATUS_LABEL_TEXT, label)
    ? STATUS_LABEL_TEXT[label as StatusLabel | NodeStatusLabel]
    : label;
}

const RUN_STATUS_LABELS: Record<Status, StatusLabel> = {
  [Status.NotStarted]: StatusLabel.not_started,
  [Status.Running]: StatusLabel.running,
  [Status.Failed]: StatusLabel.failed,
  [Status.Aborted]: StatusLabel.aborted,
  [Status.Success]: StatusLabel.succeeded,
  [Status.Queued]: StatusLabel.queued,
  [Status.PartialSuccess]: StatusLabel.partially_succeeded,
  [Status.Waiting]: StatusLabel.waiting,
  [Status.Rejected]: StatusLabel.rejected,
};

const NODE_STATUS_LABELS: Record<NodeStatus, NodeStatusLabel> = {
  [NodeStatus.NotStarted]: NodeStatusLabel.not_started,
  [NodeStatus.Running]: NodeStatusLabel.running,
  [NodeStatus.Failed]: NodeStatusLabel.failed,
  [NodeStatus.Aborted]: NodeStatusLabel.aborted,
  [NodeStatus.Success]: NodeStatusLabel.succeeded,
  [NodeStatus.Skipped]: NodeStatusLabel.skipped,
  [NodeStatus.PartialSuccess]: NodeStatusLabel.partially_succeeded,
  [NodeStatus.Waiting]: NodeStatusLabel.waiting,
  [NodeStatus.Rejected]: NodeStatusLabel.rejected,
  [NodeStatus.Retrying]: NodeStatusLabel.retrying,
  [NodeStatus.OnHold]: NodeStatusLabel.on_hold,
};

/** Returns the English display text for a DAG-run status. */
export function runStatusText(status: Status): string {
  const label = RUN_STATUS_LABELS[status];
  return label ? statusLabelText(label) : 'Unknown';
}

/** Returns the English display text for a step status. */
export function nodeStatusText(status: NodeStatus): string {
  const label = NODE_STATUS_LABELS[status];
  return label ? statusLabelText(label) : 'Unknown';
}

type NodeState = Pick<
  components['schemas']['Node'],
  'status' | 'hold' | 'waitingFor'
>;
type Translate = (text: string, values?: { name: string }) => string;

/** Tells who holds a held step, which is on hold once the run reaches it. */
export function holdText({ status, hold }: NodeState, ts: Translate): string {
  const text = status === NodeStatus.OnHold ? 'On hold' : 'Hold set';
  return hold?.by ? ts(`${text} by {name}`, { name: hold.by }) : ts(text);
}

type StepWait = components['schemas']['StepWait'];

/** Names the condition of its wait_for that a step or a run waits for. */
export function waitText(wait: StepWait, ts: Translate): string {
  return wait.kind === WaitKind.internet
    ? ts('Waiting for the internet')
    : ts('Waiting for {name}', { name: wait.target ?? '' });
}

/** Adds what a running step or run waits for to the text of its status. */
export function withWaitText(
  status: string,
  wait: StepWait | undefined,
  ts: Translate
): string {
  return wait ? `${status} · ${waitText(wait, ts)}` : status;
}

/**
 * Tells the status of a step, and what a running step waits for. The hold
 * of a step that has not ended stands for its status.
 */
export function nodeStateText(node: NodeState, ts: Translate): string {
  const status = ts(nodeStatusText(node.status));
  if (node.waitingFor) {
    return withWaitText(status, node.waitingFor, ts);
  }
  if (!node.hold) return status;
  const hold = holdText(node, ts);
  return isUnstartedNodeStatus(node.status) ? hold : `${status} · ${hold}`;
}

/** A step that has not started: the run did not reach it, or it is on hold. */
export function isUnstartedNodeStatus(status?: NodeStatus): boolean {
  return status === NodeStatus.NotStarted || status === NodeStatus.OnHold;
}

export function isActiveNodeStatus(status?: NodeStatus): boolean {
  return status === NodeStatus.Running || status === NodeStatus.Retrying;
}

/**
 * A run whose time still counts: it runs, or it waits for a person. A
 * waiting run has a finish time from the moment it paused, which is not its
 * end.
 */
export function isLiveRunStatus(status?: Status): boolean {
  return status === Status.Running || status === Status.Waiting;
}

/** A step whose time still counts: it runs, or it waits for a person. */
export function isLiveNodeStatus(status?: NodeStatus): boolean {
  return isActiveNodeStatus(status) || status === NodeStatus.Waiting;
}

/**
 * Get Tailwind CSS utility class for Status or NodeStatus enum.
 * Uses utility classes defined in global.css.
 *
 * @param status - The Status or NodeStatus enum value
 * @returns The corresponding CSS utility class name
 */
export function getStatusClass(status?: Status | NodeStatus): string {
  switch (status) {
    case Status.Success:
    case NodeStatus.Success:
      return 'status-success';

    case Status.Failed:
    case Status.Rejected:
    case NodeStatus.Failed:
    case NodeStatus.Rejected:
      return 'status-failed';

    case Status.Running:
    case NodeStatus.Running:
      return 'status-running';

    case NodeStatus.Retrying:
      return 'status-warning';

    case Status.Queued:
    case Status.NotStarted:
    case NodeStatus.NotStarted:
    case NodeStatus.Skipped:
      return 'status-neutral';

    case Status.PartialSuccess:
    case Status.Waiting:
    case NodeStatus.PartialSuccess:
    case NodeStatus.Waiting:
      return 'status-warning';

    case Status.Aborted:
    case NodeStatus.Aborted:
      return 'status-aborted';

    case NodeStatus.OnHold:
      return 'status-hold';

    default:
      return 'status-muted';
  }
}

/**
 * Get separate background, text, border, and animation classes for status.
 * Useful for components that need granular control over styling.
 *
 * @param status - The Status or NodeStatus enum value
 * @returns Object with bgClass, textClass, borderClass, and animation
 */
export function getStatusColors(status?: Status | NodeStatus): {
  bgClass: string;
  textClass: string;
  borderClass: string;
  animation: string;
} {
  const baseClass = getStatusClass(status);
  const isPulsingWarning =
    status === Status.Waiting ||
    status === NodeStatus.Waiting ||
    status === NodeStatus.Retrying;

  switch (baseClass) {
    case 'status-success':
      return {
        bgClass: 'bg-[var(--status-success)]',
        textClass: 'text-[var(--status-success)]',
        borderClass: 'border-[var(--status-success)]',
        animation: '',
      };

    case 'status-failed':
      return {
        bgClass: 'bg-[var(--status-error)]',
        textClass: 'text-[var(--status-error)]',
        borderClass: 'border-[var(--status-error)]',
        animation: '',
      };

    case 'status-running':
      return {
        bgClass: 'bg-[var(--status-running)]',
        textClass: 'text-[var(--status-running)]',
        borderClass: 'border-[var(--status-running)]',
        animation: '',
      };

    case 'status-neutral':
      return {
        bgClass: 'bg-[var(--status-neutral)]',
        textClass: 'text-[var(--status-neutral)]',
        borderClass: 'border-[var(--status-neutral)]',
        animation: '',
      };

    case 'status-warning':
      return {
        bgClass: 'bg-[var(--status-warning)]',
        textClass: 'text-[var(--status-warning)]',
        borderClass: 'border-[var(--status-warning)]',
        animation: isPulsingWarning ? 'animate-pulse' : '',
      };

    case 'status-aborted':
      return {
        bgClass: 'bg-[var(--status-aborted)]',
        textClass: 'text-[var(--status-aborted)]',
        borderClass: 'border-[var(--status-aborted)]',
        animation: '',
      };

    case 'status-hold':
      return {
        bgClass: 'bg-[var(--status-hold)]',
        textClass: 'text-[var(--status-hold-text)]',
        borderClass: 'border-[var(--status-hold)]',
        animation: '',
      };

    default:
      return {
        bgClass: 'bg-[var(--status-neutral)]',
        textClass: 'text-[var(--status-neutral)]',
        borderClass: 'border-[var(--status-neutral)]',
        animation: '',
      };
  }
}

/**
 * Get the display icon for a NodeStatus value.
 *
 * @param status - The NodeStatus enum value
 * @returns Unicode character representing the status
 */
export function getNodeStatusIcon(status: NodeStatus): string {
  switch (status) {
    case NodeStatus.Success:
      return '✓';
    case NodeStatus.Failed:
      return '✕';
    case NodeStatus.Rejected:
      return '⊘';
    case NodeStatus.Retrying:
      return '↻';
    case NodeStatus.NotStarted:
      return '○';
    case NodeStatus.Skipped:
      return '―';
    case NodeStatus.PartialSuccess:
      return '◐';
    case NodeStatus.Waiting:
      return '□';
    case NodeStatus.Aborted:
      return '■';
    case NodeStatus.Running:
      return ''; // Running uses BrailleSpinner
    default:
      return '○';
  }
}
