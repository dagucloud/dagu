// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { renderHook } from '@testing-library/react';
import type { ReactNode } from 'react';
import { MemoryRouter } from 'react-router-dom';
import { describe, expect, it, vi } from 'vitest';
import type {
  ApiDAGRunDetails,
  WorkspaceEditorHandle,
  WorkspaceEditorState,
} from '../../contracts';
import {
  WorkspaceDataContext,
  type WorkspaceDataValue,
} from '../../data/context';
import { useNetworkEditor } from '../useSandboxNetwork';

const bound = vi.hoisted(() => ({
  handle: {} as WorkspaceEditorHandle,
  state: null as WorkspaceEditorState | null,
}));
vi.mock('../../canvas/WorkspaceEditorContext', () => ({
  useWorkspaceEditor: () => bound,
}));

// The editor of the workflow demo, which shows its DAG.
const SHOWN: WorkspaceEditorState = {
  frozen: false,
  canUndo: false,
  canRedo: false,
  selectedStepName: null,
  drawer: 'none',
  direction: 'TB',
  loaded: true,
  editable: true,
  dirty: false,
  saving: false,
  saveState: 'clean',
  hasDraft: false,
  conflict: false,
  hasVisualEditor: true,
};

const data = {
  dagData: { dag: { name: 'demo' } },
} as unknown as WorkspaceDataValue;

function wrapper({ children }: { children: ReactNode }) {
  return (
    <MemoryRouter>
      <WorkspaceDataContext.Provider value={data}>
        {children}
      </WorkspaceDataContext.Provider>
    </MemoryRouter>
  );
}

function editorFor(state: WorkspaceEditorState, run: string) {
  bound.state = state;
  const holder = { name: run } as ApiDAGRunDetails;
  return renderHook(() => useNetworkEditor(holder), { wrapper }).result.current;
}

describe('useNetworkEditor', () => {
  it('gives the editor that shows the DAG of the run', () => {
    expect(editorFor(SHOWN, 'demo')).toBe(bound.handle);
  });

  // The handle reaches only the editor of the DAG of the file, so an edit
  // while another DAG of the file shows would change nothing.
  it('gives none while the editor shows another DAG of the file', () => {
    expect(editorFor({ ...SHOWN, hasVisualEditor: false }, 'demo')).toBeNull();
  });

  it('gives none for a run of another DAG, or a frozen or read-only editor', () => {
    expect(editorFor(SHOWN, 'child')).toBeNull();
    expect(editorFor({ ...SHOWN, frozen: true }, 'demo')).toBeNull();
    expect(editorFor({ ...SHOWN, editable: false }, 'demo')).toBeNull();
  });
});
