// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen } from '@testing-library/react';
import React from 'react';
import { MemoryRouter, useLocation } from 'react-router-dom';
import { describe, expect, it, vi } from 'vitest';
import {
  PlaintextReason,
  WorkerConnection,
  WorkerHealthStatus,
  WorkerVersionDrift,
  type components,
} from '@/api/v1/schema';
import { ConfigContext, type Config } from '@/contexts/ConfigContext';
import {
  NamespaceContext,
  type NamespaceContextValue,
} from '@/contexts/NamespaceContext';
import { UserPreferencesProvider } from '@/contexts/UserPreference';
import { I18nProvider } from '@/i18n/I18nProvider';
import WorkersSummary from '../WorkersSummary';

// The list renders without a signed-in user; Add worker is for admins only.
// The admin actions have their own tests in features/workers.
const auth = vi.hoisted(() => ({ admin: false }));
vi.mock('@/contexts/AuthContext', () => ({ useIsAdmin: () => auth.admin }));

// Add worker reads join readiness when it opens; the read never settles.
vi.mock('@/hooks/api', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/hooks/api')>()),
  useClient: () => ({ GET: () => new Promise(() => {}) }),
}));

type Worker = components['schemas']['Worker'];

function worker(
  labels: Record<string, string>,
  versionDrift = WorkerVersionDrift.none
): Worker {
  return {
    id: 'worker-1',
    labels,
    totalPollers: 4,
    busyPollers: 0,
    runningTasks: [],
    lastHeartbeatAt: new Date().toISOString(),
    healthStatus: WorkerHealthStatus.healthy,
    version: '2.27.0',
    versionDrift,
  };
}

function renderSummary(workers: Worker[], isLoading = false) {
  return render(
    <ConfigContext.Provider value={{ version: '2.28.0' } as Config}>
      <UserPreferencesProvider>
        <I18nProvider>
          <WorkersSummary workers={workers} isLoading={isLoading} />
        </I18nProvider>
      </UserPreferencesProvider>
    </ConfigContext.Provider>
  );
}

function Where() {
  const location = useLocation();
  return (
    <output data-testid="where">{location.pathname + location.search}</output>
  );
}

// Renders the list on a page of the default namespace while namespaces are on.
function renderInNamespace(workers: Worker[]) {
  const namespaces = {
    enabled: true,
    loaded: true,
    namespace: 'default',
    namespaces: [],
  } as unknown as NamespaceContextValue;
  return render(
    <MemoryRouter initialEntries={['/system-status']}>
      <ConfigContext.Provider value={{ version: '2.28.0' } as Config}>
        <NamespaceContext.Provider value={namespaces}>
          <UserPreferencesProvider>
            <I18nProvider>
              <WorkersSummary workers={workers} isLoading={false} />
              <Where />
            </I18nProvider>
          </UserPreferencesProvider>
        </NamespaceContext.Provider>
      </ConfigContext.Provider>
    </MemoryRouter>
  );
}

describe('WorkersSummary', () => {
  it('shows every worker label', () => {
    renderSummary([
      worker({
        pool: 'general',
        label1: 'test',
        label2: 'another-test',
        os: 'linux',
        arch: 'amd64',
      }),
    ]);

    for (const label of [
      'pool=general',
      'label1=test',
      'label2=another-test',
      'os=linux',
      'arch=amd64',
    ]) {
      expect(screen.getByText(label)).toBeInTheDocument();
    }
  });

  // Healthy workers carry no mark, so the one with a problem stands out.
  it('marks only the workers whose heartbeat is late', () => {
    renderSummary([
      worker({}),
      { ...worker({}), id: 'late', healthStatus: WorkerHealthStatus.warning },
      { ...worker({}), id: 'lost', healthStatus: WorkerHealthStatus.unhealthy },
    ]);

    expect(screen.getByText('worker-1').parentElement).toHaveTextContent(
      /^worker-1$/
    );
    expect(screen.getByText('late').parentElement).toHaveTextContent(
      'Late heartbeat'
    );
    expect(screen.getByText('lost').parentElement).toHaveTextContent(
      'Not responding'
    );
  });

  it('counts the workers on an older version than the server', () => {
    renderSummary([
      worker({}, WorkerVersionDrift.behind),
      { ...worker({}), id: 'worker-2' },
    ]);

    expect(screen.getByText('1 on an older version')).toBeInTheDocument();
  });

  it('leaves the count out when every worker matches the server', () => {
    renderSummary([worker({})]);

    expect(screen.queryByText(/on an older version/)).not.toBeInTheDocument();
  });

  // Zero counts before the first read would pass for measured ones.
  it('leaves the counts out until the list is read', () => {
    renderSummary([], true);

    expect(screen.getByText('Loading workers...')).toBeInTheDocument();
    expect(screen.queryByText('pollers')).not.toBeInTheDocument();
  });

  it('shows how each worker connects', () => {
    renderSummary([
      { ...worker({}), connection: WorkerConnection.certificate },
      { ...worker({}), id: 'worker-2', connection: WorkerConnection.tls },
      { ...worker({}), id: 'worker-3' },
    ]);

    expectConnection('Certificate');
    expectConnection('TLS');
    expectConnection('Connection not reported');
  });

  // Plaintext can be on purpose, as behind a service mesh, so the line names
  // the reason and the change to make, linked to the docs.
  it('names why a plaintext worker uses h2c and what to change', () => {
    renderSummary([
      {
        ...worker({}),
        connection: WorkerConnection.plaintext,
        plaintextReason: PlaintextReason.peer_insecure,
      },
      {
        ...worker({}),
        id: 'worker-2',
        connection: WorkerConnection.plaintext,
        plaintextReason: PlaintextReason.older_version,
      },
    ]);

    for (const link of screen.getAllByRole('link', { name: 'Plaintext' })) {
      expect(link).toHaveAttribute(
        'href',
        'https://docs.dagu.sh/server-admin/distributed/transport-security'
      );
    }
    expectConnection(/peer\.insecure: true in its config/);
    expectConnection('Remove peer.insecure: true to use TLS');
    expectConnection(/older version/);
    expectConnection('Upgrade it to use TLS');
  });

  // A worker older than namespaces takes only the default namespace's runs, so
  // the runs of other namespaces wait for another worker.
  it('marks a worker that gets only default-namespace runs', () => {
    renderSummary([
      { ...worker({}), defaultNamespaceOnly: true },
      { ...worker({}), id: 'worker-2' },
    ]);

    expect(
      screen.getAllByText('gets only default-namespace runs')
    ).toHaveLength(1);
  });

  // Workers run the tasks of every namespace, so a task names its namespace and
  // opens its run there, not in the page's namespace.
  it('opens the run of a task in its namespace', () => {
    renderInNamespace([
      {
        ...worker({}),
        runningTasks: [
          {
            dagName: 'etl',
            dagRunId: 'run-weather',
            namespace: 'weather',
            startedAt: new Date().toISOString(),
          },
          {
            dagName: 'etl',
            dagRunId: 'run-default',
            namespace: 'default',
            startedAt: new Date().toISOString(),
          },
        ],
      },
    ]);
    fireEvent.click(screen.getByText('worker-1'));

    expect(screen.getAllByText('weather')).toHaveLength(1);
    fireEvent.click(screen.getByText('run-weather'));
    expect(screen.getByTestId('where')).toHaveTextContent(
      '/dags/etl?remoteNode=local&run=run-weather&namespace=weather'
    );

    fireEvent.click(screen.getByText('run-default'));
    expect(screen.getByTestId('where')).toHaveTextContent(
      /^\/dags\/etl\?remoteNode=local&run=run-default$/
    );

    // A new tab keeps the task's namespace too.
    const open = vi.spyOn(window, 'open').mockReturnValue(null);
    try {
      fireEvent.click(screen.getByText('run-weather'), { metaKey: true });
      expect(open).toHaveBeenCalledWith(
        '/dags/etl?remoteNode=local&run=run-weather&namespace=weather',
        '_blank',
        'noopener'
      );
    } finally {
      open.mockRestore();
    }
  });

  // Only a worker takes an invite, so a worker without a TLS source is told
  // to restart with one, and an admin's line opens Add worker for it.
  it('sends a worker without a TLS source to Add worker', () => {
    const plaintext: Worker = {
      ...worker({}),
      connection: WorkerConnection.plaintext,
      plaintextReason: PlaintextReason.no_TLS_source,
    };
    const { unmount } = renderSummary([plaintext]);
    expectConnection('Restart it with an invite to use TLS');
    expect(
      screen.queryByRole('button', {
        name: 'Restart it with an invite to use TLS',
      })
    ).toBeNull();
    unmount();

    auth.admin = true;
    try {
      renderSummary([plaintext]);
      fireEvent.click(
        screen.getAllByRole('button', {
          name: 'Restart it with an invite to use TLS',
        })[0]!
      );
      expect(
        screen.getByRole('dialog', { name: 'Add worker' })
      ).toBeInTheDocument();
    } finally {
      auth.admin = false;
    }
  });
});

// The list renders each connection line twice, in the Connection column and
// under the worker ID, and its width shows one of them.
function expectConnection(text: string | RegExp) {
  expect(screen.getAllByText(text)).toHaveLength(2);
}
