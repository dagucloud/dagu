// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, render, screen } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import type { components } from '@/api/v1/schema';
import { useQuery } from '@/hooks/api';
import type { ShellAccess } from '@/pages/sandboxes/access';
import type { SignInTarget } from '@/pages/sandboxes/useSignIns';
import type { DAGPageData, WorkspaceRunValue } from '../../contracts';
import {
  WorkspaceDataContext,
  type WorkspaceDataValue,
} from '../../data/context';
import { useSignInNotices } from '../useSignInNotices';

vi.mock('@/hooks/api', () => ({ useQuery: vi.fn() }));
vi.mock('@/contexts/NamespaceContext', () => ({
  useRequestNamespace: () => 'payments',
}));
const session = vi.hoisted(() => ({
  canRunDags: true,
  shellAccess: 'open' as ShellAccess,
}));
vi.mock('../../data/useWorkspacePermissions', () => ({
  useWorkspacePermissions: () => session,
}));
vi.mock('@/pages/sandboxes/access', () => ({
  useShellAccess: () => session.shellAccess,
}));
// The editor holds the text of doc, and tells its listeners when an edit
// changes it.
const editor = vi.hoisted(() => {
  const listeners = new Set<() => void>();
  const doc = { text: '' };
  return {
    state: { editable: true, hasVisualEditor: true, frozen: false },
    doc,
    handle: {
      openForm: vi.fn((_name: string, _field?: string) => true),
      getBuffer: () => doc.text,
      getDag: () => undefined,
      subscribe: (listener: () => void) => {
        listeners.add(listener);
        return () => {
          listeners.delete(listener);
        };
      },
    },
    edit: (text: string) => {
      doc.text = text;
      listeners.forEach((listener) => listener());
    },
  };
});
vi.mock('../../canvas/WorkspaceEditorContext', () => ({
  useWorkspaceEditor: () => ({ handle: editor.handle, state: editor.state }),
}));
// The dialog shows its target, and closes.
vi.mock('@/pages/sandboxes/SignInDialog', () => ({
  SignInDialog: ({
    target,
    onClose,
  }: {
    target: SignInTarget;
    onClose: (signedIn: boolean) => void;
  }) => (
    <div role="dialog">
      <span data-testid="target">{JSON.stringify(target)}</span>
      <button type="button" onClick={() => onClose(false)}>
        Close
      </button>
    </div>
  ),
}));

type DAGSignIns = components['schemas']['DAGSignIns'];

const useQueryMock = useQuery as unknown as ReturnType<typeof vi.fn>;
const mutate = vi.fn(async () => undefined);
let answer: DAGSignIns;

// The notices of the hook as a line of each notice with its buttons, and
// its dialog.
function Lines() {
  const { notices, dialog } = useSignInNotices();
  return (
    <>
      {notices.map((notice) => (
        <div key={notice.id}>
          <span>{notice.message}</span>
          {notice.action && (
            <button type="button" onClick={() => notice.action?.run()}>
              {notice.action.label}
            </button>
          )}
          {notice.secondaryAction && (
            <button type="button" onClick={notice.secondaryAction.run}>
              {notice.secondaryAction.label}
            </button>
          )}
        </div>
      ))}
      {dialog}
    </>
  );
}

// The saved YAML, which the editor holds: a step and a handler whose form
// takes a model connection, and a step in the body of a foreach step, which
// has no form of its own.
const DOCUMENT = `steps:
  - name: review
    action: harness.run
    with: { provider: claude, prompt: Review. }
  - name: each
    foreach:
      items: [a]
      steps:
        - name: body
          action: harness.run
          with: { provider: codex, prompt: Fix. }
handler_on:
  failure:
    name: fix
    action: harness.run
    with: { provider: codex, prompt: Fix. }
`;

function workspace(dagData: Partial<DAGPageData>): WorkspaceDataValue {
  return {
    fileName: 'review',
    dagData: { spec: DOCUMENT, ...dagData } as DAGPageData,
    workspaceName: null,
    remoteNode: 'local',
    run: {} as WorkspaceRunValue,
    refresh: vi.fn(async () => undefined),
    registerHistory: () => () => {},
  };
}

function renderLines(dagData: Partial<DAGPageData>) {
  const view = render(
    <WorkspaceDataContext.Provider value={workspace(dagData)}>
      <Lines />
    </WorkspaceDataContext.Provider>
  );
  return {
    rerender: (next: Partial<DAGPageData>) =>
      view.rerender(
        <WorkspaceDataContext.Provider value={workspace(next)}>
          <Lines />
        </WorkspaceDataContext.Provider>
      ),
  };
}

// The inits of the reads of the sign-ins of the workflow.
function reads(): unknown[] {
  return useQueryMock.mock.calls
    .filter(([path]) => path === '/dags/{fileName}/sign-ins')
    .map(([, init]) => init);
}

describe('useSignInNotices', () => {
  beforeEach(() => {
    session.canRunDags = true;
    session.shellAccess = 'open';
    editor.state = { editable: true, hasVisualEditor: true, frozen: false };
    editor.doc.text = DOCUMENT;
    answer = {
      host: 'build-1',
      missing: [
        { cli: 'claude', step: 'review', connection: true },
        { cli: 'codex', step: 'fix', connection: true },
      ],
    };
    useQueryMock.mockReset();
    useQueryMock.mockImplementation((_path: string, init: unknown) => ({
      data: init ? answer : undefined,
      mutate,
    }));
    mutate.mockClear();
    editor.handle.openForm.mockClear();
  });

  it('names each CLI and the host once, with its buttons', async () => {
    renderLines({ sandboxSignIns: true });

    expect(reads()).toContainEqual({
      params: { path: { fileName: 'review' }, query: { remoteNode: 'local' } },
    });
    expect(
      screen.getByText(
        'claude has no model connection, API key, or sign-in on build-1.'
      )
    ).toBeVisible();
    expect(
      screen.getByText(
        'codex has no model connection, API key, or sign-in on build-1.'
      )
    ).toBeVisible();

    await userEvent.click(
      screen.getAllByRole('button', { name: 'Use a connection' })[1]!
    );
    expect(editor.handle.openForm).toHaveBeenCalledWith(
      'fix',
      'with.connection'
    );

    await userEvent.click(
      screen.getAllByRole('button', { name: 'Sign in' })[0]!
    );
    expect(screen.getByTestId('target')).toHaveTextContent(
      JSON.stringify({
        remoteNode: 'local',
        host: '',
        namespace: 'payments',
        cli: 'claude',
      })
    );
  });

  // A sign-in by the command that the dialog gives is one that the dialog
  // cannot see, so each close reads the sign-ins again.
  it('reads the sign-ins again when the dialog closes', async () => {
    renderLines({ sandboxSignIns: true });
    expect(mutate).not.toHaveBeenCalled();

    await userEvent.click(
      screen.getAllByRole('button', { name: 'Sign in' })[0]!
    );
    await userEvent.click(screen.getByRole('button', { name: 'Close' }));

    expect(screen.queryByRole('dialog')).toBeNull();
    expect(mutate).toHaveBeenCalledTimes(1);
  });

  it('reads the sign-ins again when the saved workflow changes', () => {
    const view = renderLines({ sandboxSignIns: true, spec: 'a' });
    view.rerender({ sandboxSignIns: true, spec: 'a' });
    expect(mutate).not.toHaveBeenCalled();

    view.rerender({ sandboxSignIns: true, spec: 'b' });
    expect(mutate).toHaveBeenCalledTimes(1);
  });

  it('reads nothing for a workflow without such a step, or for a person who cannot run it', () => {
    renderLines({ sandboxSignIns: false });
    session.canRunDags = false;
    renderLines({ sandboxSignIns: true });

    expect(reads()).toEqual(expect.arrayContaining([null]));
    expect(reads().filter((init) => init !== null)).toEqual([]);
    expect(screen.queryByRole('button', { name: 'Sign in' })).toBeNull();
  });

  // An operator can run the workflow, but only an admin signs a CLI in.
  it('offers the sign-in only to a person who may sign a CLI in', () => {
    session.shellAccess = null;
    renderLines({ sandboxSignIns: true });

    expect(
      screen.getByText(
        'claude has no model connection, API key, or sign-in on build-1.'
      )
    ).toBeVisible();
    expect(screen.queryByRole('button', { name: 'Sign in' })).toBeNull();
    expect(
      screen.getAllByRole('button', { name: 'Use a connection' })
    ).toHaveLength(2);
  });

  // A connection of the step does not serve a CLI that a fallback of the
  // step runs, and the form of a step in the body of a foreach step, or of
  // one that the YAML does not write, cannot take one.
  it('offers a connection only where the form of the step takes one that serves the CLI', () => {
    answer.missing = [
      { cli: 'claude', step: 'review', connection: false },
      { cli: 'codex', step: 'body', connection: true },
      { cli: 'gemini', step: 'notify', connection: true },
    ];
    renderLines({ sandboxSignIns: true });

    expect(screen.getAllByRole('button', { name: 'Sign in' })).toHaveLength(3);
    expect(
      screen.queryByRole('button', { name: 'Use a connection' })
    ).toBeNull();
  });

  // The button opens the form in the editor, so an unsaved change that
  // renames the step takes the button away until it is undone.
  it('offers a connection by the YAML in the editor', () => {
    renderLines({ sandboxSignIns: true });
    expect(
      screen.getAllByRole('button', { name: 'Use a connection' })
    ).toHaveLength(2);

    act(() => editor.edit(DOCUMENT.replace('name: review', 'name: check')));
    expect(
      screen.getAllByRole('button', { name: 'Use a connection' })
    ).toHaveLength(1);
    expect(
      screen.getByText(
        'claude has no model connection, API key, or sign-in on build-1.'
      )
    ).toBeVisible();

    act(() => editor.edit(DOCUMENT));
    expect(
      screen.getAllByRole('button', { name: 'Use a connection' })
    ).toHaveLength(2);
  });

  it('offers no connection where the editor cannot change the workflow', () => {
    for (const state of [
      { editable: false, hasVisualEditor: true, frozen: false },
      { editable: true, hasVisualEditor: false, frozen: false },
      { editable: true, hasVisualEditor: true, frozen: true },
    ]) {
      editor.state = state;
      const view = render(
        <WorkspaceDataContext.Provider
          value={workspace({ sandboxSignIns: true })}
        >
          <Lines />
        </WorkspaceDataContext.Provider>
      );
      expect(screen.getAllByRole('button', { name: 'Sign in' })).toHaveLength(
        2
      );
      expect(
        screen.queryByRole('button', { name: 'Use a connection' })
      ).toBeNull();
      view.unmount();
    }
  });
});
