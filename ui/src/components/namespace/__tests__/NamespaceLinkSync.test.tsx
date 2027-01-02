// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import React from 'react';
import { MemoryRouter, useLocation, useNavigate } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { NamespaceState, UserRole } from '@/api/v1/schema';
import {
  NamespaceContext,
  type NamespaceContextValue,
} from '@/contexts/NamespaceContext';
import type { Namespace } from '@/lib/namespace';
import { NamespaceLinkSync } from '../NamespaceLinkSync';

const showToast = vi.hoisted(() => vi.fn());

vi.mock('@/components/ui/simple-toast', () => ({
  useSimpleToast: () => ({ showToast }),
}));

const INFRA: Namespace = {
  name: 'infra',
  displayName: 'Infrastructure',
  createdAt: '2026-01-01T00:00:00Z',
  state: NamespaceState.active,
  role: UserRole.viewer,
};

const DEFAULT: Namespace = {
  ...INFRA,
  name: 'default',
  displayName: 'default',
};

function Location(): React.ReactElement {
  const location = useLocation();
  return (
    <>
      <output data-testid="location">{`${location.pathname}${location.search}`}</output>
      <output data-testid="state">{JSON.stringify(location.state)}</output>
    </>
  );
}

function location(): string {
  return screen.getByTestId('location').textContent ?? '';
}

function renderLink(path: string, state?: unknown, selected = 'default') {
  const selectNamespace = vi.fn();
  const value: NamespaceContextValue = {
    namespaces: selected ? [DEFAULT, INFRA] : [],
    loaded: true,
    error: null,
    namespace: selected,
    selectNamespace,
    refresh: vi.fn(),
  };
  render(
    <MemoryRouter
      initialEntries={[
        state === undefined
          ? path
          : { pathname: path.split('?')[0], search: '', state },
      ]}
    >
      <NamespaceContext.Provider value={value}>
        <NamespaceLinkSync />
        <Location />
      </NamespaceContext.Provider>
    </MemoryRouter>
  );
  return { selectNamespace };
}

describe('NamespaceLinkSync', () => {
  beforeEach(() => {
    showToast.mockReset();
  });

  it('selects the namespace a link names', () => {
    const { selectNamespace } = renderLink('/dags/etl?namespace=Infra');
    expect(selectNamespace).toHaveBeenCalledWith('infra');
    expect(showToast).not.toHaveBeenCalled();
  });

  // Links of releases with projects name the namespace project.
  it('selects the namespace a link of a release with projects names', () => {
    const { selectNamespace } = renderLink('/dags/etl?project=Infra');
    expect(selectNamespace).toHaveBeenCalledWith('infra');
  });

  // A link opens the page in its namespace from the first render; selecting
  // it keeps it for the next visit.
  it('keeps the namespace of a link that the page opened in', () => {
    const { selectNamespace } = renderLink(
      '/dags/etl?namespace=infra',
      undefined,
      'infra'
    );
    expect(selectNamespace).toHaveBeenCalledWith('infra');
  });

  it('says so when the user cannot see the namespace a link names', () => {
    const { selectNamespace } = renderLink('/dags/etl?namespace=secret');
    expect(selectNamespace).not.toHaveBeenCalled();
    expect(showToast).toHaveBeenCalledTimes(1);
    expect(showToast.mock.calls[0]?.[0]).toContain('secret');
  });

  // A copied address opens the same workflow, never one of the same name in
  // the reader's own namespace.
  it('names the selected namespace in the address of a workflow page', async () => {
    renderLink('/dags/etl?run=r1');
    await waitFor(() =>
      expect(location()).toBe('/dags/etl?run=r1&namespace=default')
    );
  });

  // A skill of the same name in another namespace is another skill.
  it('names the selected namespace in the address of a skill', async () => {
    renderLink('/skills/pdf');
    await waitFor(() =>
      expect(location()).toBe('/skills/pdf?namespace=default')
    );
  });

  // A sandbox of the same name in another namespace is another sandbox.
  it('names the selected namespace in the address of a sandbox', async () => {
    renderLink('/sandboxes/dev');
    await waitFor(() =>
      expect(location()).toBe('/sandboxes/dev?namespace=default')
    );
  });

  // The namespace of the same name is not the deleted one.
  it('keeps the address of a sandbox of a deleted namespace', () => {
    renderLink('/sandboxes/dev?deletedNamespace=0b6d1a3e');
    expect(location()).toBe('/sandboxes/dev?deletedNamespace=0b6d1a3e');
  });

  // A saved view belongs to its namespace too.
  it('names the selected namespace in the address of a saved view', async () => {
    renderLink('/views/v1');
    await waitFor(() => expect(location()).toBe('/views/v1?namespace=default'));
  });

  // A list page that shows a saved view addresses the view, whose ID is its
  // own namespace's.
  it.each(['/dag-runs', '/dags', '/artifacts'])(
    'names the selected namespace in the address of %s with a saved view',
    async (list) => {
      renderLink(`${list}?view=v1`);
      await waitFor(() =>
        expect(location()).toBe(`${list}?view=v1&namespace=default`)
      );
    }
  );

  // Naming another namespace in its place would point the address at a page
  // of the same name there.
  it('keeps a link to a namespace the user cannot see', () => {
    renderLink('/wiki/runbook?namespace=secret');
    expect(location()).toBe('/wiki/runbook?namespace=secret');
    expect(showToast).toHaveBeenCalledTimes(1);
  });
  // A run opened over a list keeps the list behind it.
  it('keeps the state of the page it names the namespace in', async () => {
    renderLink('/dags/etl', { background: 'runs' });
    await waitFor(() => expect(location()).toBe('/dags/etl?namespace=default'));
    expect(screen.getByTestId('state')).toHaveTextContent(
      '"background":"runs"'
    );
  });

  // The router renders a new address later than the history has it. The
  // namespaces can load in between.
  it('keeps a change of the address that is not rendered yet', async () => {
    function Page(): React.ReactElement {
      const navigate = useNavigate();
      const [loaded, setLoaded] = React.useState(false);
      const closePanel = () => {
        navigate('/dags/etl', { replace: true });
        setLoaded(true);
      };
      return (
        <NamespaceContext.Provider
          value={{
            namespaces: [DEFAULT, INFRA],
            loaded,
            error: null,
            namespace: 'default',
            selectNamespace: vi.fn(),
            refresh: vi.fn(),
          }}
        >
          <NamespaceLinkSync />
          <Location />
          <button onClick={closePanel}>Close the panel</button>
        </NamespaceContext.Provider>
      );
    }
    render(
      <MemoryRouter initialEntries={['/dags/etl?ndv=docked']}>
        <Page />
      </MemoryRouter>
    );
    fireEvent.click(screen.getByRole('button'));
    await waitFor(() => expect(location()).toBe('/dags/etl?namespace=default'));
  });

  it('leaves the address of a list page as it is', () => {
    renderLink('/dags?view=all&labels=nightly');
    expect(location()).toBe('/dags?view=all&labels=nightly');
  });

  it('ignores a link on a node that lists no namespaces', () => {
    const { selectNamespace } = renderLink(
      '/dags/etl?namespace=infra',
      undefined,
      ''
    );
    expect(selectNamespace).not.toHaveBeenCalled();
    expect(showToast).not.toHaveBeenCalled();
  });
});
