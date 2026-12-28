// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import React from 'react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { NamespaceState, UserRole } from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import type { Namespace } from '@/lib/namespace';
import {
  CreateNamespaceDialog,
  DeleteNamespaceDialog,
  DeleteStateDialog,
  DisplayNameDialog,
  RestoreNamespaceDialog,
} from '../NamespaceDialogs';

const client = vi.hoisted(() => ({
  POST: vi.fn(),
  PATCH: vi.fn(),
  DELETE: vi.fn(),
}));

vi.mock('@/hooks/api', () => ({
  useClient: () => client,
}));

function namespace(name: string, displayName = name): Namespace {
  return {
    name,
    displayName,
    createdAt: '2026-01-01T00:00:00Z',
    state: NamespaceState.active,
    role: UserRole.admin,
  };
}

const OPS = namespace('ops', 'Operations');

function withNode(children: React.ReactNode) {
  return (
    <AppBarContext.Provider value={{ selectedRemoteNode: 'local' } as never}>
      {children}
    </AppBarContext.Provider>
  );
}

function renderCreate(namespaces: Namespace[] = [namespace('default'), OPS]) {
  const onClose = vi.fn();
  const onCreated = vi.fn();
  render(
    withNode(
      <CreateNamespaceDialog
        open
        namespaces={namespaces}
        onClose={onClose}
        onCreated={onCreated}
      />
    )
  );
  return { onClose, onCreated };
}

function nameField(): HTMLInputElement {
  return screen.getByRole('textbox', { name: 'Name' });
}

function displayNameField(): HTMLInputElement {
  return screen.getByRole('textbox', { name: 'Display name' });
}

describe('CreateNamespaceDialog', () => {
  beforeEach(() => {
    client.POST.mockReset();
  });

  it('suggests a name as the display name is typed', async () => {
    const user = userEvent.setup();
    renderCreate();
    await user.type(displayNameField(), 'Payments Team');
    expect(nameField()).toHaveValue('payments-team');
    expect(
      screen.getByText(
        /the namespace’s directory use the name\. It cannot change later\./
      )
    ).toBeVisible();
  });

  it('keeps a typed name when the display name changes', async () => {
    const user = userEvent.setup();
    renderCreate();
    await user.type(displayNameField(), 'Pay');
    await user.clear(nameField());
    await user.type(nameField(), 'billing');
    await user.type(displayNameField(), 'ments');
    expect(nameField()).toHaveValue('billing');
  });

  it('asks for a name when the display name gives none', async () => {
    const user = userEvent.setup();
    renderCreate();
    await user.type(displayNameField(), '天気予報');
    expect(nameField()).toHaveValue('');
    expect(
      screen.getByText(
        'The display name has no ASCII letters or digits to make a name from. Type a name.'
      )
    ).toBeVisible();

    await user.type(nameField(), 'weather');
    client.POST.mockResolvedValue({ data: namespace('weather', '天気予報') });
    await user.click(screen.getByRole('button', { name: 'Create namespace' }));
    expect(client.POST).toHaveBeenCalledWith('/namespaces', {
      params: { query: { remoteNode: 'local' } },
      body: { name: 'weather', displayName: '天気予報' },
    });
  });

  it('refuses a name that a namespace has in another case', async () => {
    const user = userEvent.setup();
    renderCreate();
    await user.type(nameField(), 'OPS');
    expect(screen.getByText('A namespace named "ops" exists.')).toBeVisible();
    await user.click(screen.getByRole('button', { name: 'Create namespace' }));
    expect(client.POST).not.toHaveBeenCalled();
  });

  // #3288: the workspace selector dropped the server's reason.
  it('stays open with the server’s error when the create fails', async () => {
    const user = userEvent.setup();
    const { onClose, onCreated } = renderCreate();
    client.POST.mockResolvedValue({
      error: {
        code: 'conflict',
        message:
          'state directory /data/namespaces/billing records another namespace; restore or delete it first',
      },
    });
    await user.type(displayNameField(), 'Billing');
    await user.click(screen.getByRole('button', { name: 'Create namespace' }));

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'state directory /data/namespaces/billing records another namespace'
    );
    expect(displayNameField()).toHaveValue('Billing');
    expect(onClose).not.toHaveBeenCalled();
    expect(onCreated).not.toHaveBeenCalled();
  });

  it('reports the created namespace', async () => {
    const user = userEvent.setup();
    const { onCreated } = renderCreate();
    const created = namespace('billing', 'Billing');
    client.POST.mockResolvedValue({ data: created });
    await user.type(displayNameField(), 'Billing');
    await user.click(screen.getByRole('button', { name: 'Create namespace' }));
    await waitFor(() => expect(onCreated).toHaveBeenCalledWith(created));
  });
});

describe('DisplayNameDialog', () => {
  beforeEach(() => {
    client.PATCH.mockReset();
  });

  it('stays open with the server’s error when the change fails', async () => {
    const user = userEvent.setup();
    const onSaved = vi.fn();
    client.PATCH.mockResolvedValue({
      error: { code: 'not_found', message: 'namespace not found: "ops"' },
    });
    render(
      withNode(
        <DisplayNameDialog
          namespace={OPS}
          onClose={vi.fn()}
          onSaved={onSaved}
        />
      )
    );
    const field = screen.getByRole('textbox', { name: 'Display name' });
    expect(field).toHaveValue('Operations');
    await user.clear(field);
    await user.type(field, 'Ops Team');
    await user.click(screen.getByRole('button', { name: 'Save' }));

    expect(client.PATCH).toHaveBeenCalledWith('/namespaces/{namespaceName}', {
      params: {
        path: { namespaceName: 'ops' },
        query: { remoteNode: 'local' },
      },
      body: { displayName: 'Ops Team' },
    });
    expect(await screen.findByRole('alert')).toHaveTextContent(
      'namespace not found: "ops"'
    );
    expect(onSaved).not.toHaveBeenCalled();
  });
});

describe('DeleteNamespaceDialog', () => {
  beforeEach(() => {
    client.DELETE.mockReset();
  });

  function renderDelete() {
    const onDeleted = vi.fn();
    render(
      withNode(
        <DeleteNamespaceDialog
          namespace={OPS}
          onClose={vi.fn()}
          onDeleted={onDeleted}
        />
      )
    );
    return { onDeleted };
  }

  it('deletes only once the name is typed', async () => {
    const user = userEvent.setup();
    const { onDeleted } = renderDelete();
    const button = screen.getByRole('button', { name: 'Delete namespace' });
    expect(button).toBeDisabled();
    await user.type(screen.getByRole('textbox'), 'ops');
    client.DELETE.mockResolvedValue({ response: { ok: true, status: 204 } });
    await user.click(button);
    await waitFor(() => expect(onDeleted).toHaveBeenCalledWith(OPS));
  });

  it('stays open with the server’s reason when the delete is refused', async () => {
    const user = userEvent.setup();
    const { onDeleted } = renderDelete();
    client.DELETE.mockResolvedValue({
      response: { ok: false, status: 409 },
      error: {
        code: 'conflict',
        message:
          'namespace cannot be deleted: run run-1 of DAG forecast is queued',
      },
    });
    await user.type(screen.getByRole('textbox'), 'ops');
    await user.click(screen.getByRole('button', { name: 'Delete namespace' }));

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'namespace cannot be deleted: run run-1 of DAG forecast is queued'
    );
    expect(
      screen.getByRole('button', { name: 'Delete namespace' })
    ).toBeEnabled();
    expect(onDeleted).not.toHaveBeenCalled();
  });
});

const INTRADAY = {
  name: 'intraday',
  paths: ['/data/namespaces/intraday', '/logs/.namespaces/intraday'],
};

describe('RestoreNamespaceDialog', () => {
  beforeEach(() => {
    client.POST.mockReset();
  });

  it('restores the namespace by the name its state records', async () => {
    const user = userEvent.setup();
    const onRestored = vi.fn();
    render(
      withNode(
        <RestoreNamespaceDialog
          unattached={INTRADAY}
          onClose={vi.fn()}
          onRestored={onRestored}
        />
      )
    );
    client.POST.mockResolvedValue({ response: { ok: true, status: 200 } });
    await user.click(screen.getByRole('button', { name: 'Restore namespace' }));

    expect(client.POST).toHaveBeenCalledWith(
      '/namespaces/unattached/{unattachedNamespaceName}/restore',
      {
        params: {
          path: { unattachedNamespaceName: 'intraday' },
          query: { remoteNode: 'local' },
        },
      }
    );
    await waitFor(() => expect(onRestored).toHaveBeenCalled());
  });

  it('stays open with the server’s reason when the restore is refused', async () => {
    const user = userEvent.setup();
    const onRestored = vi.fn();
    render(
      withNode(
        <RestoreNamespaceDialog
          unattached={INTRADAY}
          onClose={vi.fn()}
          onRestored={onRestored}
        />
      )
    );
    client.POST.mockResolvedValue({
      response: { ok: false, status: 409 },
      error: {
        code: 'already_exists',
        message:
          'a namespace with this name already exists: namespace Intraday has it',
      },
    });
    await user.click(screen.getByRole('button', { name: 'Restore namespace' }));

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'namespace Intraday has it'
    );
    expect(onRestored).not.toHaveBeenCalled();
  });
});

describe('DeleteStateDialog', () => {
  beforeEach(() => {
    client.DELETE.mockReset();
  });

  it('lists the directories and deletes them once the name is typed', async () => {
    const user = userEvent.setup();
    const onDeleted = vi.fn();
    render(
      withNode(
        <DeleteStateDialog
          unattached={INTRADAY}
          onClose={vi.fn()}
          onDeleted={onDeleted}
        />
      )
    );
    expect(screen.getByText('/logs/.namespaces/intraday')).toBeVisible();
    const button = screen.getByRole('button', { name: 'Delete state' });
    expect(button).toBeDisabled();

    await user.type(screen.getByRole('textbox'), 'intraday');
    client.DELETE.mockResolvedValue({ response: { ok: true, status: 204 } });
    await user.click(button);

    expect(client.DELETE).toHaveBeenCalledWith(
      '/namespaces/unattached/{unattachedNamespaceName}',
      {
        params: {
          path: { unattachedNamespaceName: 'intraday' },
          query: { remoteNode: 'local' },
        },
      }
    );
    await waitFor(() => expect(onDeleted).toHaveBeenCalled());
  });
});
