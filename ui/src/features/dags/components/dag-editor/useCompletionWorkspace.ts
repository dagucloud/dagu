// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import type { components } from '@/api/v1/schema';
import { workspaceNameFromLabels } from '@/lib/workspace';
import React from 'react';

type DAGDetails = components['schemas']['DAGDetails'];

function workspaceOf(dag: DAGDetails): string {
  return workspaceNameFromLabels([...(dag.labels ?? []), ...(dag.tags ?? [])]);
}

/**
 * Returns the workspace whose connections the editor completes, as the
 * validation of the text checks them: the saved DAG's while the text is
 * saved, else the one that builtDraft names. While a later draft does not
 * build, builtDraft is undefined and the last built draft's workspace
 * stays. Returns null until the saved DAG is read.
 */
export function useCompletionWorkspace(
  saved: DAGDetails | undefined,
  builtDraft: DAGDetails | undefined,
  unsaved: boolean
): string | null {
  const draftWorkspace = builtDraft ? workspaceOf(builtDraft) : null;
  const [kept, setKept] = React.useState<string | null>(null);
  if (draftWorkspace !== null && draftWorkspace !== kept) {
    setKept(draftWorkspace);
  }
  if (!saved) {
    return null;
  }
  if (!unsaved) {
    return workspaceOf(saved);
  }
  return draftWorkspace ?? kept ?? workspaceOf(saved);
}
