// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { useMemo } from 'react';
import {
  useCanExecute,
  useCanExecuteForWorkspace,
  useCanManageNotifications,
  useCanManageProfiles,
  useCanManageWebhooks,
  useCanWriteForWorkspace,
  useIsAdmin,
} from '@/contexts/AuthContext';
import { useWorkspaceData } from './context';
import type { WorkspacePermissions } from './types';

/** The gates of the actions of a workflow, as the server checks them. */
export function useWorkspacePermissions(): WorkspacePermissions {
  const { workspaceName, remoteNode, standaloneRun } = useWorkspaceData(
    'useWorkspacePermissions'
  );
  // A run without its workflow file can be retried or stopped, but nothing
  // that writes the file or its settings applies to it.
  const fileWritable = !standaloneRun;
  const canWrite = useCanWriteForWorkspace(workspaceName) && fileWritable;
  const canExecute = useCanExecute();
  // A run without its workflow file belongs to the workspace it ran in.
  const canExecuteForWorkspace = useCanExecuteForWorkspace(
    standaloneRun ? standaloneRun.workspace : workspaceName
  );
  // The server lets the operator role where the workflow belongs run it.
  const canRunDags = canExecuteForWorkspace;
  const isAdmin = useIsAdmin();
  const canManageProfiles = useCanManageProfiles() && fileWritable;
  // The gate reads the local server only. A remote node can refuse the
  // webhook read with a 401, which signs the user out of the local server.
  const canManageWebhooks =
    useCanManageWebhooks() && remoteNode === 'local' && fileWritable;
  const canManageNotifications = useCanManageNotifications() && fileWritable;
  return useMemo(
    () => ({
      canWrite,
      canRunDags,
      canExecute,
      canExecuteForWorkspace,
      isAdmin,
      canManageProfiles,
      canManageWebhooks,
      canManageNotifications,
    }),
    [
      canWrite,
      canRunDags,
      canExecute,
      canExecuteForWorkspace,
      isAdmin,
      canManageProfiles,
      canManageWebhooks,
      canManageNotifications,
    ]
  );
}
