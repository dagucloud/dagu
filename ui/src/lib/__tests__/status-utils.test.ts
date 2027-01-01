import { NodeStatus, Status, WaitKind, type components } from '@/api/v1/schema';
import { describe, expect, it } from 'vitest';
import {
  getNodeStatusIcon,
  getStatusClass,
  getStatusColors,
  isActiveNodeStatus,
  isLiveNodeStatus,
  isLiveRunStatus,
  isUnstartedNodeStatus,
  nodeStateText,
  nodeStatusText,
  runStatusText,
  statusLabelText,
} from '../status-utils';

type StepWait = components['schemas']['StepWait'];

describe('status-utils', () => {
  it('treats retrying as an active warning status', () => {
    expect(isActiveNodeStatus(NodeStatus.Retrying)).toBe(true);
    expect(getStatusClass(NodeStatus.Retrying)).toBe('status-warning');
    expect(getStatusColors(NodeStatus.Retrying)).toMatchObject({
      bgClass: 'bg-[var(--status-warning)]',
      animation: 'animate-pulse',
    });
  });

  // The time of a run or a step that waits for a person still counts.
  it('counts the time of a running or a waiting run and step', () => {
    expect(isLiveRunStatus(Status.Running)).toBe(true);
    expect(isLiveRunStatus(Status.Waiting)).toBe(true);
    expect(isLiveRunStatus(Status.Success)).toBe(false);
    expect(isLiveNodeStatus(NodeStatus.Waiting)).toBe(true);
    expect(isLiveNodeStatus(NodeStatus.Retrying)).toBe(true);
    expect(isLiveNodeStatus(NodeStatus.Success)).toBe(false);
  });

  // Nothing happens in a step on hold: no clock and no pulse.
  it('gives a step on hold a calm yellow', () => {
    expect(isLiveNodeStatus(NodeStatus.OnHold)).toBe(false);
    expect(isUnstartedNodeStatus(NodeStatus.OnHold)).toBe(true);
    expect(getStatusColors(NodeStatus.OnHold)).toMatchObject({
      bgClass: 'bg-[var(--status-hold)]',
      animation: '',
    });
  });

  it('tells the hold of a step with its status', () => {
    const ts = (text: string, values?: { name: string }) =>
      text.replace('{name}', values?.name ?? '');
    const hold = { by: 'alice', at: '2026-01-01T00:00:00Z' };
    const text = (status: NodeStatus) => nodeStateText({ status, hold }, ts);
    expect(text(NodeStatus.NotStarted)).toBe('Hold set by alice');
    expect(text(NodeStatus.OnHold)).toBe('On hold by alice');
    expect(text(NodeStatus.Aborted)).toBe('Aborted · Hold set by alice');
  });

  it('tells what a running step waits for', () => {
    const ts = (text: string, values?: { name: string }) =>
      text.replace('{name}', values?.name ?? '');
    const since = '2026-12-31T00:00:00Z';
    const text = (waitingFor: StepWait) =>
      nodeStateText({ status: NodeStatus.Running, waitingFor }, ts);
    expect(
      text({ kind: WaitKind.internet, reason: 'no answer within 10s', since })
    ).toBe('Running · Waiting for the internet');
    expect(
      text({
        kind: WaitKind.service,
        target: 'api.github.com',
        reason: 'connect: connection refused',
        since,
      })
    ).toBe('Running · Waiting for api.github.com');
    expect(
      text({
        kind: WaitKind.file,
        target: '/Volumes/nas/reports',
        reason: 'does not exist',
        since,
      })
    ).toBe('Running · Waiting for /Volumes/nas/reports');
  });

  it('exposes a distinct retrying icon', () => {
    expect(getNodeStatusIcon(NodeStatus.Retrying)).toBe('↻');
  });

  it('turns API status labels into readable text', () => {
    expect(statusLabelText('not_started')).toBe('Not started');
    expect(statusLabelText('partially_succeeded')).toBe('Partially succeeded');
    expect(statusLabelText('retrying')).toBe('Retrying');
    expect(statusLabelText('custom label')).toBe('custom label');
    expect(statusLabelText('__proto__')).toBe('__proto__');
    expect(statusLabelText('constructor')).toBe('constructor');
  });

  it('names run and step statuses the same way', () => {
    expect(runStatusText(Status.Success)).toBe('Succeeded');
    expect(runStatusText(Status.Queued)).toBe('Queued');
    expect(nodeStatusText(NodeStatus.Skipped)).toBe('Skipped');
    expect(nodeStatusText(NodeStatus.PartialSuccess)).toBe(
      'Partially succeeded'
    );
  });
});
