// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import React from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  components,
  DAGRunConditionStatus,
  Status,
  StatusLabel,
} from '@/api/v1/schema';
import {
  NamespaceContext,
  type NamespaceContextValue,
} from '@/contexts/NamespaceContext';
import QueueRunsTable from '../QueueRunsTable';

vi.mock('@/contexts/ConfigContext', () => ({
  useConfig: () => ({ tzOffsetInSec: 0 }),
}));

afterEach(() => {
  cleanup();
});

describe('QueueRunsTable', () => {
  it('renders only the Runnable summary when a queued DAG-run also has detail conditions', () => {
    const queuedRun: components['schemas']['DAGRunSummary'] = {
      dagRunId: 'run-1',
      name: 'queued-dag',
      status: Status.Queued,
      statusLabel: StatusLabel.queued,
      startedAt: '-',
      finishedAt: '-',
      artifactsAvailable: false,
      autoRetryCount: 0,
      queuedAt: '2026-05-19T01:00:00Z',
      conditions: [
        {
          type: 'WorkerReady',
          status: DAGRunConditionStatus.Unknown,
          reason: 'WorkerStateUnknown',
          message: 'Worker availability is still being checked.',
          checkedAt: '2026-05-19T01:02:03Z',
        },
        {
          type: 'Runnable',
          status: DAGRunConditionStatus.False,
          reason: 'MaxConcurrencyReached',
          message:
            'The DAG-run cannot start because the queue active-run concurrency limit has been reached.',
          checkedAt: '2026-05-19T01:03:03Z',
        },
      ],
    };

    render(
      <QueueRunsTable
        items={[queuedRun]}
        onDAGRunClick={vi.fn()}
        showQueuedAt
      />
    );

    expect(screen.getByText('Cannot start')).toBeInTheDocument();
    expect(
      screen.getByText(
        'The DAG-run cannot start because the queue active-run concurrency limit has been reached.'
      )
    ).toBeInTheDocument();
    expect(screen.getByText(/Checked May 19, 01:03:03/)).toBeInTheDocument();
    expect(screen.queryByText('Worker not ready')).not.toBeInTheDocument();
    expect(
      screen.queryByText('Worker availability is still being checked.')
    ).not.toBeInTheDocument();
    expect(screen.queryByText('WorkerStateUnknown')).not.toBeInTheDocument();
  });

  it('falls back to a deterministic non-True condition when no Runnable condition is present', () => {
    const queuedRun: components['schemas']['DAGRunSummary'] = {
      dagRunId: 'run-2',
      name: 'queued-dag',
      status: Status.Queued,
      statusLabel: StatusLabel.queued,
      startedAt: '-',
      finishedAt: '-',
      artifactsAvailable: false,
      autoRetryCount: 0,
      queuedAt: '2026-05-19T01:00:00Z',
      conditions: [
        {
          type: 'WorkerReady',
          status: DAGRunConditionStatus.Unknown,
          reason: 'WorkerStateUnknown',
          message: 'Worker availability is still being checked.',
          checkedAt: '2026-05-19T01:02:03Z',
        },
        {
          type: 'ConcurrencyReady',
          status: DAGRunConditionStatus.False,
          reason: 'MaxConcurrencyReached',
          message: 'The queue active-run concurrency limit has been reached.',
          checkedAt: '2026-05-19T01:03:03Z',
        },
      ],
    };

    render(
      <QueueRunsTable
        items={[queuedRun]}
        onDAGRunClick={vi.fn()}
        showQueuedAt
      />
    );

    expect(screen.getByText('Concurrency not ready')).toBeInTheDocument();
    expect(
      screen.getByText(
        'The queue active-run concurrency limit has been reached.'
      )
    ).toBeInTheDocument();
    expect(screen.getByText(/Checked May 19, 01:03:03/)).toBeInTheDocument();
    expect(screen.queryByText('Worker not ready')).not.toBeInTheDocument();
    expect(
      screen.queryByText('Worker availability is still being checked.')
    ).not.toBeInTheDocument();
  });

  it('ignores satisfied Runnable summaries when choosing the queue row condition', () => {
    const queuedRun: components['schemas']['DAGRunSummary'] = {
      dagRunId: 'run-3',
      name: 'queued-dag',
      status: Status.Queued,
      statusLabel: StatusLabel.queued,
      startedAt: '-',
      finishedAt: '-',
      artifactsAvailable: false,
      autoRetryCount: 0,
      queuedAt: '2026-05-19T01:00:00Z',
      conditions: [
        {
          type: 'Runnable',
          status: DAGRunConditionStatus.True,
          reason: 'Ready',
          message: 'The DAG-run is ready to start.',
          checkedAt: '2026-05-19T01:02:03Z',
        },
        {
          type: 'WorkerReady',
          status: DAGRunConditionStatus.Unknown,
          reason: 'WorkerStateUnknown',
          message: 'Worker availability is still being checked.',
          checkedAt: '2026-05-19T01:03:03Z',
        },
      ],
    };

    render(
      <QueueRunsTable
        items={[queuedRun]}
        onDAGRunClick={vi.fn()}
        showQueuedAt
      />
    );

    expect(screen.getByText('Worker readiness unknown')).toBeInTheDocument();
    expect(
      screen.getByText('Worker availability is still being checked.')
    ).toBeInTheDocument();
    expect(
      screen.queryByText('The DAG-run is ready to start.')
    ).not.toBeInTheDocument();
  });

  it('labels Runnable Unknown summaries by reason instead of always showing startup text', () => {
    const queuedRun: components['schemas']['DAGRunSummary'] = {
      dagRunId: 'run-4',
      name: 'queued-dag',
      status: Status.Queued,
      statusLabel: StatusLabel.queued,
      startedAt: '-',
      finishedAt: '-',
      artifactsAvailable: false,
      autoRetryCount: 0,
      queuedAt: '2026-05-19T01:00:00Z',
      conditions: [
        {
          type: 'Runnable',
          status: DAGRunConditionStatus.Unknown,
          reason: 'AssignmentUnavailable',
          message:
            'Dagu cannot determine whether worker assignment can proceed.',
          checkedAt: '2026-05-19T01:03:03Z',
        },
      ],
    };

    render(
      <QueueRunsTable
        items={[queuedRun]}
        onDAGRunClick={vi.fn()}
        showQueuedAt
      />
    );

    expect(
      screen.getByText('Worker assignment unavailable')
    ).toBeInTheDocument();
    expect(screen.queryByText('Startup not observed')).not.toBeInTheDocument();
  });

  // A queued backfill run is marked, so it stands apart from live runs.
  it('marks a backfill run', () => {
    const run = (
      dagRunId: string,
      backfillId?: string
    ): components['schemas']['DAGRunSummary'] => ({
      dagRunId,
      name: 'etl',
      status: Status.Queued,
      statusLabel: StatusLabel.queued,
      startedAt: '-',
      finishedAt: '-',
      artifactsAvailable: false,
      autoRetryCount: 0,
      queuedAt: '2026-05-19T01:00:00Z',
      backfillId,
    });

    render(
      <QueueRunsTable
        items={[run('backfill-run', 'bf123456'), run('live-run')]}
        onDAGRunClick={vi.fn()}
        showQueuedAt
      />
    );

    const marks = screen.getAllByText('Backfill');
    expect(marks).toHaveLength(1);
    expect(marks[0]).toHaveAttribute('title', 'Backfill bf123456');
  });

  // A shared queue lists the runs of other namespaces too; the page cannot open
  // them, so their rows name the namespace instead.
  it('names the namespace of a run of another namespace and does not open it', () => {
    const run = (
      dagRunId: string,
      namespace?: string
    ): components['schemas']['DAGRunSummary'] => ({
      dagRunId,
      name: 'etl',
      status: Status.Queued,
      statusLabel: StatusLabel.queued,
      startedAt: '-',
      finishedAt: '-',
      artifactsAvailable: false,
      autoRetryCount: 0,
      queuedAt: '2026-05-19T01:00:00Z',
      namespace,
    });
    const onDAGRunClick = vi.fn();

    render(
      <QueueRunsTable
        items={[run('own-run', 'default'), run('other-run', 'payments')]}
        onDAGRunClick={onDAGRunClick}
        showQueuedAt
      />
    );

    const other = screen.getByText('other-run').closest('tr')!;
    expect(other).toHaveAttribute(
      'title',
      'This run belongs to namespace payments'
    );
    expect(screen.getByText('payments')).toBeInTheDocument();
    expect(screen.queryByText('default')).not.toBeInTheDocument();
    fireEvent.click(other);
    expect(onDAGRunClick).not.toHaveBeenCalled();

    fireEvent.click(screen.getByText('own-run').closest('tr')!);
    expect(onDAGRunClick).toHaveBeenCalledWith(
      expect.objectContaining({ dagRunId: 'own-run' }),
      expect.anything()
    );
  });

  // A remote node of a release with projects names the namespace project.
  it('names the namespace of a run of a remote node with projects', () => {
    const run = {
      dagRunId: 'other-run',
      name: 'etl',
      status: Status.Queued,
      statusLabel: StatusLabel.queued,
      startedAt: '-',
      finishedAt: '-',
      artifactsAvailable: false,
      autoRetryCount: 0,
      queuedAt: '2026-05-19T01:00:00Z',
      project: 'payments',
    } as components['schemas']['DAGRunSummary'];

    render(
      <QueueRunsTable items={[run]} onDAGRunClick={vi.fn()} showQueuedAt />
    );

    expect(screen.getByText('other-run').closest('tr')).toHaveAttribute(
      'title',
      'This run belongs to namespace payments'
    );
  });

  it('opens the runs of the selected namespace and names the default one', () => {
    const run = (dagRunId: string, namespace: string) =>
      ({
        dagRunId,
        name: 'etl',
        status: Status.Queued,
        statusLabel: StatusLabel.queued,
        startedAt: '-',
        finishedAt: '-',
        artifactsAvailable: false,
        autoRetryCount: 0,
        queuedAt: '2026-05-19T01:00:00Z',
        namespace,
      }) satisfies components['schemas']['DAGRunSummary'];
    const onDAGRunClick = vi.fn();
    const namespaces = {
      enabled: true,
      namespaces: [],
      loaded: true,
      error: null,
      namespace: 'payments',
      selectNamespace: () => undefined,
      refresh: () => undefined,
    } satisfies NamespaceContextValue;

    render(
      <NamespaceContext.Provider value={namespaces}>
        <QueueRunsTable
          items={[run('own-run', 'payments'), run('other-run', 'default')]}
          onDAGRunClick={onDAGRunClick}
          showQueuedAt
        />
      </NamespaceContext.Provider>
    );

    expect(screen.getByText('other-run').closest('tr')).toHaveAttribute(
      'title',
      'This run belongs to namespace default'
    );
    fireEvent.click(screen.getByText('own-run').closest('tr')!);
    expect(onDAGRunClick).toHaveBeenCalledWith(
      expect.objectContaining({ dagRunId: 'own-run' }),
      expect.anything()
    );
  });
});
