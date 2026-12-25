// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { describe, expect, it } from 'vitest';
import { NamespaceContext } from '@/contexts/NamespaceContext';
import { namespacesOn, WithNamespacesOn } from '@/test/namespaces';
import { NamespaceLinkGate } from '../NamespaceLinkGate';

function renderGate(path: string) {
  render(
    <MemoryRouter initialEntries={[path]}>
      <WithNamespacesOn>
        <NamespaceLinkGate>
          <p>resource of the selected namespace</p>
        </NamespaceLinkGate>
      </WithNamespacesOn>
    </MemoryRouter>
  );
}

describe('NamespaceLinkGate', () => {
  // A link to a resource of a namespace the user cannot see shows no resource
  // of the same name in the selected namespace, which the user could run.
  it.each([
    ['a workflow', '/dags/forecast?namespace=weather', '/dags'],
    ['a run', '/dags/forecast?run=r1&namespace=weather', '/dags'],
    ['a run page', '/dag-runs/forecast/r1?namespace=weather', '/dag-runs'],
    ['a wiki page', '/wiki/runbook?namespace=weather', '/wiki'],
    ['a queue', '/queues/nightly?namespace=weather', '/queues'],
    ['a connection', '/connections/tracker?namespace=weather', '/connections'],
    // The router matches paths without regard to case.
    ['a workflow in another case', '/DAGS/forecast?namespace=weather', '/dags'],
  ])('stands in for %s of a namespace the user cannot see', (_, path, list) => {
    renderGate(path);

    expect(screen.queryByText('resource of the selected namespace')).toBeNull();
    expect(
      screen.getByRole('heading', { name: 'Namespace not found' })
    ).toBeVisible();
    expect(
      screen.getByText(
        'Namespace "weather" does not exist, or you have no role in it.'
      )
    ).toBeVisible();
    expect(screen.getByRole('link', { name: 'Open Payments' })).toHaveAttribute(
      'href',
      `${list}?namespace=payments`
    );
  });

  // Until the list answers, the page waits rather than read the resource.
  it('shows nothing of a resource until the namespaces are known', () => {
    render(
      <MemoryRouter initialEntries={['/dags/forecast?namespace=weather']}>
        <NamespaceContext.Provider
          value={{ ...namespacesOn, namespaces: [], loaded: false }}
        >
          <NamespaceLinkGate>
            <p>resource of the selected namespace</p>
          </NamespaceLinkGate>
        </NamespaceContext.Provider>
      </MemoryRouter>
    );
    expect(screen.queryByText('resource of the selected namespace')).toBeNull();
  });

  it('says the namespace was not found to a user with no namespace', () => {
    render(
      <MemoryRouter initialEntries={['/dags/forecast?namespace=weather']}>
        <NamespaceContext.Provider
          value={{ ...namespacesOn, namespaces: [], namespace: 'weather' }}
        >
          <NamespaceLinkGate>
            <p>resource of the selected namespace</p>
          </NamespaceLinkGate>
        </NamespaceContext.Provider>
      </MemoryRouter>
    );
    expect(
      screen.getByRole('heading', { name: 'Namespace not found' })
    ).toBeVisible();
    expect(screen.queryByRole('link')).toBeNull();
  });

  it('shows a resource of a namespace the user can see', () => {
    renderGate('/dags/forecast?namespace=Payments');
    expect(
      screen.getByText('resource of the selected namespace')
    ).toBeVisible();
  });

  // A list shows the selected namespace's list, with the toast of the link.
  it('shows a list page whatever its link names', () => {
    renderGate('/dags?namespace=weather');
    expect(
      screen.getByText('resource of the selected namespace')
    ).toBeVisible();
  });

  // The requests there name no namespace, which addresses the default one.
  it('shows the resource on a node that lists no namespaces', () => {
    render(
      <MemoryRouter initialEntries={['/dags/forecast?namespace=default']}>
        <NamespaceContext.Provider
          value={{ ...namespacesOn, namespaces: [], namespace: '' }}
        >
          <NamespaceLinkGate>
            <p>resource of the default namespace</p>
          </NamespaceLinkGate>
        </NamespaceContext.Provider>
      </MemoryRouter>
    );
    expect(screen.getByText('resource of the default namespace')).toBeVisible();
  });
});
