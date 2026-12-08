// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import React from 'react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { ProjectState, UserRole } from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import type { Project } from '@/lib/project';
import {
  CreateProjectDialog,
  DeleteProjectDialog,
  DisplayNameDialog,
} from '../ProjectDialogs';

const client = vi.hoisted(() => ({
  POST: vi.fn(),
  PATCH: vi.fn(),
  DELETE: vi.fn(),
}));

vi.mock('@/hooks/api', () => ({
  useClient: () => client,
}));

function project(name: string, displayName = name): Project {
  return {
    name,
    displayName,
    createdAt: '2026-01-01T00:00:00Z',
    state: ProjectState.active,
    role: UserRole.admin,
  };
}

const OPS = project('ops', 'Operations');

function withNode(children: React.ReactNode) {
  return (
    <AppBarContext.Provider value={{ selectedRemoteNode: 'local' } as never}>
      {children}
    </AppBarContext.Provider>
  );
}

function renderCreate(projects: Project[] = [project('default'), OPS]) {
  const onClose = vi.fn();
  const onCreated = vi.fn();
  render(
    withNode(
      <CreateProjectDialog
        open
        projects={projects}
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

describe('CreateProjectDialog', () => {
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
        /the project’s directory use the name\. It cannot change later\./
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
    client.POST.mockResolvedValue({ data: project('weather', '天気予報') });
    await user.click(screen.getByRole('button', { name: 'Create project' }));
    expect(client.POST).toHaveBeenCalledWith('/projects', {
      params: { query: { remoteNode: 'local' } },
      body: { name: 'weather', displayName: '天気予報' },
    });
  });

  it('refuses a name that a project has in another case', async () => {
    const user = userEvent.setup();
    renderCreate();
    await user.type(nameField(), 'OPS');
    expect(screen.getByText('A project named "ops" exists.')).toBeVisible();
    await user.click(screen.getByRole('button', { name: 'Create project' }));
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
          'state directory /data/projects/billing records another project; restore or delete it first',
      },
    });
    await user.type(displayNameField(), 'Billing');
    await user.click(screen.getByRole('button', { name: 'Create project' }));

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'state directory /data/projects/billing records another project'
    );
    expect(displayNameField()).toHaveValue('Billing');
    expect(onClose).not.toHaveBeenCalled();
    expect(onCreated).not.toHaveBeenCalled();
  });

  it('reports the created project', async () => {
    const user = userEvent.setup();
    const { onCreated } = renderCreate();
    const created = project('billing', 'Billing');
    client.POST.mockResolvedValue({ data: created });
    await user.type(displayNameField(), 'Billing');
    await user.click(screen.getByRole('button', { name: 'Create project' }));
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
      error: { code: 'not_found', message: 'project not found: "ops"' },
    });
    render(
      withNode(
        <DisplayNameDialog project={OPS} onClose={vi.fn()} onSaved={onSaved} />
      )
    );
    const field = screen.getByRole('textbox', { name: 'Display name' });
    expect(field).toHaveValue('Operations');
    await user.clear(field);
    await user.type(field, 'Ops Team');
    await user.click(screen.getByRole('button', { name: 'Save' }));

    expect(client.PATCH).toHaveBeenCalledWith('/projects/{projectName}', {
      params: { path: { projectName: 'ops' }, query: { remoteNode: 'local' } },
      body: { displayName: 'Ops Team' },
    });
    expect(await screen.findByRole('alert')).toHaveTextContent(
      'project not found: "ops"'
    );
    expect(onSaved).not.toHaveBeenCalled();
  });
});

describe('DeleteProjectDialog', () => {
  beforeEach(() => {
    client.DELETE.mockReset();
  });

  function renderDelete() {
    const onDeleted = vi.fn();
    render(
      withNode(
        <DeleteProjectDialog
          project={OPS}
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
    const button = screen.getByRole('button', { name: 'Delete project' });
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
          'project cannot be deleted: run run-1 of DAG forecast is queued',
      },
    });
    await user.type(screen.getByRole('textbox'), 'ops');
    await user.click(screen.getByRole('button', { name: 'Delete project' }));

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'project cannot be deleted: run run-1 of DAG forecast is queued'
    );
    expect(
      screen.getByRole('button', { name: 'Delete project' })
    ).toBeEnabled();
    expect(onDeleted).not.toHaveBeenCalled();
  });
});
