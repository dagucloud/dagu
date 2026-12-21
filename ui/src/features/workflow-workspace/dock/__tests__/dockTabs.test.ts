// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { Status } from '@/api/v1/schema';
import type { RunViewFacts, RunViewTab } from '@/features/dags/lib/runViewTabs';
import type { DockTab } from '../../state/workspaceUrl';
import type { ApiDAGRunDetails } from '../../data/types';
import {
  dockFacts,
  dockTabBadges,
  defaultDockTab,
  dockTabsFor,
  fallbackDockTab,
  toDockTab,
} from '../dockTabs';

const BASE: RunViewFacts = {
  status: Status.Success,
  hasNodes: true,
  hasChatSteps: false,
  hasAgentSessions: false,
  agentWaiting: 0,
  hasAgentTasks: false,
  waitingApprovals: 0,
  hasHumanTaskWork: false,
  humanTasksWaiting: 0,
  chatsWaiting: 0,
  hasArtifacts: false,
};

describe('toDockTab', () => {
  it.each<[RunViewTab, DockTab]>([
    ['status', 'log'],
    ['agent', 'agent'],
    ['human-tasks', 'actions'],
    ['approval', 'actions'],
    ['timeline', 'timeline'],
    ['outputs', 'outputs'],
    ['artifacts', 'artifacts'],
    ['tasks', 'tasks'],
    ['chat', 'chat'],
  ])('maps %s to %s', (runTab, dockTab) => {
    expect(toDockTab(runTab)).toBe(dockTab);
  });

  it('maps spec to the Definition tab', () => {
    expect(toDockTab('spec')).toBe('definition');
  });
});

// parity:run-tabs-bar
// parity:overview-inner-tab-bar
describe('dockTabsFor', () => {
  it.each<[string, RunViewFacts | null, DockTab[]]>([
    ['never run', null, ['log']],
    [
      'finished run',
      BASE,
      ['log', 'timeline', 'history', 'outputs', 'definition'],
    ],
    [
      'not started',
      { ...BASE, status: Status.NotStarted },
      ['log', 'history', 'outputs', 'definition'],
    ],
    [
      'human tasks and approvals share one Actions tab',
      {
        ...BASE,
        status: Status.Waiting,
        hasHumanTaskWork: true,
        humanTasksWaiting: 1,
        waitingApprovals: 2,
      },
      ['log', 'actions', 'timeline', 'history', 'outputs', 'definition'],
    ],
    [
      'every view',
      {
        ...BASE,
        hasChatSteps: true,
        hasAgentSessions: true,
        hasAgentTasks: true,
        hasArtifacts: true,
        waitingApprovals: 1,
      },
      [
        'log',
        'agent',
        'actions',
        'timeline',
        'history',
        'outputs',
        'artifacts',
        'tasks',
        'chat',
        'definition',
      ],
    ],
  ])('%s', (_name, facts, tabs) => {
    expect(dockTabsFor(facts)).toEqual(tabs);
  });

  // History reads the run list, not the selected run: a pick that loads
  // another run keeps it in the strip, so its body stays mounted.
  it('keeps History while the selected run loads', () => {
    expect(dockTabsFor(null, { loading: true })).toEqual(['log', 'history']);
    expect(dockTabsFor(null, { loading: false })).toEqual(['log']);
  });

  // parity:run-approval-resume-alert
  // The Actions tab holds Retry resume, also without a waiting action.
  it('shows Actions for a failed approval resume', () => {
    const waiting = { ...BASE, status: Status.Waiting };
    expect(dockTabsFor({ ...waiting, approvalResumePending: true })).toEqual([
      'log',
      'actions',
      'timeline',
      'history',
      'outputs',
      'definition',
    ]);
    expect(
      dockTabsFor({
        ...waiting,
        hasAgentSessions: true,
        approvalResumePending: true,
      }).slice(0, 3)
    ).toEqual(['log', 'agent', 'actions']);
    expect(
      dockTabsFor({
        ...waiting,
        waitingApprovals: 1,
        approvalResumePending: true,
      }).filter((tab) => tab === 'actions')
    ).toHaveLength(1);
  });
});

describe('dockTabsFor agent run', () => {
  // parity:chg-agent-timeline-move
  it('shows Agent for an agent DAG run without agent sessions', () => {
    expect(dockTabsFor({ ...BASE, isAgentRun: true })).toEqual([
      'log',
      'agent',
      'timeline',
      'history',
      'outputs',
      'definition',
    ]);
    expect(
      dockTabsFor({
        ...BASE,
        status: Status.Waiting,
        isAgentRun: true,
        approvalResumePending: true,
      }).slice(0, 3)
    ).toEqual(['log', 'agent', 'actions']);
  });
});

describe('dockFacts', () => {
  const run = (
    status: Status,
    approvalResumePending: boolean,
    over: Partial<ApiDAGRunDetails> = {}
  ) =>
    ({
      dagRunId: 'r1',
      name: 'demo',
      status,
      nodes: [],
      approvalResumePending,
      ...over,
    }) as unknown as ApiDAGRunDetails;

  it('marks a run with agent events or agent tasks as an agent run', () => {
    const opts = { artifactEnabled: false };
    expect(dockFacts(run(Status.Success, false), opts).isAgentRun).toBe(false);
    expect(
      dockFacts(
        run(Status.Success, false, {
          agentEvents: [{}] as ApiDAGRunDetails['agentEvents'],
        }),
        opts
      ).isAgentRun
    ).toBe(true);
    expect(
      dockFacts(
        run(Status.Success, false, {
          agentTasks: [{}] as ApiDAGRunDetails['agentTasks'],
        }),
        opts
      ).isAgentRun
    ).toBe(true);
  });

  it('sets approvalResumePending for waiting or queued runs', () => {
    const opts = { artifactEnabled: false };
    expect(
      dockFacts(run(Status.Waiting, true), opts).approvalResumePending
    ).toBe(true);
    expect(
      dockFacts(run(Status.Queued, true), opts).approvalResumePending
    ).toBe(true);
    expect(
      dockFacts(run(Status.Queued, false), opts).approvalResumePending
    ).toBe(false);
    expect(
      dockFacts(run(Status.Running, true), opts).approvalResumePending
    ).toBe(false);
    expect(
      dockFacts(run(Status.Waiting, false), opts).approvalResumePending
    ).toBe(false);
  });
});

describe('dockTabBadges', () => {
  it('counts waiting agents and waiting manual actions', () => {
    expect(
      dockTabBadges({
        ...BASE,
        agentWaiting: 2,
        waitingApprovals: 1,
        humanTasksWaiting: 3,
      })
    ).toEqual({ agent: 2, actions: 4 });
  });

  it('counts a chat step that waits for a message as an action', () => {
    const facts = {
      ...BASE,
      status: Status.Waiting,
      hasChatSteps: true,
      chatsWaiting: 1,
    };
    expect(dockTabBadges(facts)).toEqual({ actions: 1 });
    expect(dockTabsFor(facts)).toContain('actions');
  });

  // A failed resume waits for its retry in the Actions tab.
  it('counts a failed resume as one action', () => {
    expect(
      dockTabBadges({
        ...BASE,
        hasHumanTaskWork: true,
        humanTaskResumePending: true,
      })
    ).toEqual({ actions: 1 });
    expect(dockTabBadges({ ...BASE, approvalResumePending: true })).toEqual({
      actions: 1,
    });
  });

  it('leaves out zero counts and never-run workflows', () => {
    expect(dockTabBadges(BASE)).toEqual({});
    expect(dockTabBadges(null)).toEqual({});
  });
});

// parity:overview-tab-unavailable-fallback
describe('fallbackDockTab', () => {
  it('keeps a visible tab and falls back to log otherwise', () => {
    expect(fallbackDockTab('timeline', ['log', 'timeline'])).toBe('timeline');
    expect(fallbackDockTab('agent', ['log', 'timeline'])).toBe('log');
    expect(fallbackDockTab('timeline', ['log'])).toBe('log');
  });
});

describe('defaultDockTab', () => {
  it('opens the log of a step or of a failed run, else the timeline', () => {
    expect(defaultDockTab({ stepShown: true, failed: false })).toBe('log');
    expect(defaultDockTab({ stepShown: false, failed: true })).toBe('log');
    expect(defaultDockTab({ stepShown: false, failed: false })).toBe(
      'timeline'
    );
  });
});

describe('dockTabsFor continuous run', () => {
  // The Continuous tab follows the Log tab, for a run with a continuous step only.
  it('shows Continuous after Log when a step is continuous', () => {
    expect(dockTabsFor({ ...BASE, hasContinuous: true })).toEqual([
      'log',
      'continuous',
      'timeline',
      'history',
      'outputs',
      'definition',
    ]);
    expect(dockTabsFor({ ...BASE, hasContinuous: false })).not.toContain(
      'continuous'
    );
    expect(dockTabsFor(BASE)).not.toContain('continuous');
  });

  it('reads the facts from the nodes of the run', () => {
    const details = (continuous: boolean) =>
      ({
        status: Status.Running,
        nodes: [{ step: { name: 'a' }, continuous }],
      }) as unknown as ApiDAGRunDetails;
    expect(
      dockFacts(details(true), { artifactEnabled: false }).hasContinuous
    ).toBe(true);
    expect(
      dockFacts(details(false), { artifactEnabled: false }).hasContinuous
    ).toBe(false);
  });
});

describe('dockTabsFor run with node runs', () => {
  // The Nodes tab follows the Log tab, for a run with a step with nodes that
  // recorded its node runs only.
  it('shows Nodes after Log', () => {
    expect(dockTabsFor({ ...BASE, hasNodeRuns: true })).toEqual([
      'log',
      'nodes',
      'timeline',
      'history',
      'outputs',
      'definition',
    ]);
    expect(dockTabsFor(BASE)).not.toContain('nodes');
  });

  it('reads the fact from the nodes of the run, handlers included', () => {
    const nodeRuns = {
      total: 1,
      notStarted: 0,
      running: 1,
      waiting: 0,
      succeeded: 0,
      failed: 0,
      aborted: 0,
      disabled: 0,
      removed: 0,
    };
    const facts = (extra: Record<string, unknown>) =>
      dockFacts(
        {
          status: Status.Running,
          nodes: [{ step: { name: 'a' } }],
          ...extra,
        } as unknown as ApiDAGRunDetails,
        { artifactEnabled: false }
      ).hasNodeRuns;
    expect(facts({})).toBe(false);
    expect(facts({ nodes: [{ step: { name: 'a' }, nodeRuns }] })).toBe(true);
    expect(facts({ onExit: { step: { name: 'onExit' }, nodeRuns } })).toBe(
      true
    );
  });
});
