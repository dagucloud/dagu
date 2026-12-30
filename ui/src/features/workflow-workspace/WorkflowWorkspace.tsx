// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  memo,
  useCallback,
  useContext,
  useMemo,
  type ContextType,
  type ReactNode,
} from 'react';
import { DialogLayerProvider } from '@/components/ui/dialog';
import { useSimpleToast } from '@/components/ui/simple-toast';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { RightPanelProvider } from '@/contexts/RightPanelContext';
import { startRequestBody } from '@/features/dags/components/dag-execution/startRequest';
import { DAGContext } from '@/features/dags/contexts/DAGContext';
import { DagFilesProvider } from '@/features/files/DagFiles';
import { dagDirFolder } from '@/features/files/dagDirLinks';
import { useClient } from '@/hooks/api';
import { useAttentionLink } from './attention/useAttentionLink';
import { WorkflowBar } from './bar/WorkflowBar';
import { RunStartProvider } from './bar/RunStartContext';
import { useShowRun } from './bar/useShowRun';
import { WorkspaceCanvas } from './canvas/WorkspaceCanvas';
import { ChatPanelProvider } from './canvas/ChatPanelContext';
import { WorkspaceEditorProvider } from './canvas/WorkspaceEditorContext';
import { WorkflowCommands } from './commands/WorkflowCommands';
import type {
  ApiDAGDetails,
  DAGPageData,
  WorkflowWorkspaceProps,
} from './contracts';
import {
  useRunHistory,
  useWorkspaceRefresh,
  WorkspaceDataProvider,
} from './data';
import { DockProvider, useDockCommands } from './dock/DockContext';
import { LogsDock } from './dock/LogsDock';
import { RunLinksHost } from './hosts/RunLinksHost';
import { StepLinksHost } from './hosts/StepLinksHost';
import { WorkspaceRunHosts } from './hosts/WorkspaceRunHosts';
import { useWorkspaceKeys } from './keys/useWorkspaceKeys';
import { WorkspaceLayout } from './layout/WorkspaceLayout';
import { EditorLeaveGuard } from './settings/EditorLeaveGuard';
import { SettingsLeaveGuardProvider } from './settings/useSettingsLeaveGuard';
import { useLegacyHistoryRedirect } from './state/useLegacyHistoryRedirect';

type Enqueue = NonNullable<ContextType<typeof DAGContext>['onEnqueue']>;

/**
 * The start request of the Start dialog. A run started from the workspace is
 * the run of the user in this tab: the dock records it, and the request shows
 * the new run as soon as its id is known. The enqueue handler of the page, if
 * any, does the request.
 */
function useStartThenShow(
  fileName: string,
  parentEnqueue: Enqueue | undefined
): Enqueue {
  const client = useClient();
  const remoteNode = useRemoteNode();
  const showRun = useShowRun();
  const { noteUserRun } = useDockCommands();
  const { showToast } = useSimpleToast();
  return useCallback(
    async (request) => {
      if (parentEnqueue) {
        const result = await parentEnqueue(request);
        const id =
          typeof result === 'string' && result ? result : request.dagRunId;
        if (id) {
          noteUserRun?.(id);
          showRun(id);
        }
        return result;
      }
      const init = {
        params: { path: { fileName }, query: { remoteNode } },
        body: startRequestBody(request),
      };
      const { data, error } = await (request.immediate
        ? client.POST('/dags/{fileName}/start', init)
        : client.POST('/dags/{fileName}/enqueue', init));
      if (error) {
        throw new Error(error.message || 'Failed to start DAG execution.');
      }
      if (data?.dagRunId) {
        noteUserRun?.(data.dagRunId);
        showRun(data.dagRunId);
      }
      // Such as a scheduled time that is not a fire time of the schedule.
      for (const warning of data?.warnings ?? []) {
        showToast(warning, { variant: 'info' });
      }
      return data?.dagRunId;
    },
    [
      parentEnqueue,
      client,
      remoteNode,
      fileName,
      showRun,
      noteUserRun,
      showToast,
    ]
  );
}

/**
 * Gives the page's DAGContext the workspace refresh and the DAG name. The run
 * controls of the page (autoOpenStartModal, forceEnqueue) stay. Its onEnqueue
 * starts the run and shows it.
 */
function WorkspaceDAGContext({
  fileName,
  name,
  children,
}: {
  fileName: string;
  name: string;
  children: ReactNode;
}) {
  const parent = useContext(DAGContext);
  const refresh = useWorkspaceRefresh();
  const onEnqueue = useStartThenShow(fileName, parent.onEnqueue);
  const value = useMemo(
    () => ({
      refresh,
      fileName,
      name,
      autoOpenStartModal: parent.autoOpenStartModal,
      forceEnqueue: parent.forceEnqueue,
      onEnqueue,
    }),
    [
      refresh,
      fileName,
      name,
      parent.autoOpenStartModal,
      parent.forceEnqueue,
      onEnqueue,
    ]
  );
  return <DAGContext.Provider value={value}>{children}</DAGContext.Provider>;
}

/**
 * Lets the steps of the DAGs of the file open the files beside it, when the
 * page knows the file and DAG_DIR leads to its folder.
 */
function WorkspaceDagFiles({
  fileName,
  dagData,
  children,
}: {
  fileName: string;
  dagData: DAGPageData;
  children: ReactNode;
}) {
  const { filePath, spec, dag, localDags } = dagData;
  const folder = useMemo(
    () => dagDirFolder(filePath, spec, dag?.env ?? []),
    [filePath, spec, dag?.env]
  );
  const dags = useMemo(
    () =>
      [dag, ...localDags.map((local) => local.dag)].filter(
        (each): each is ApiDAGDetails => each !== undefined
      ),
    [dag, localDags]
  );
  return (
    <DagFilesProvider fileName={fileName} folder={folder} dags={dags}>
      {children}
    </DagFilesProvider>
  );
}

function AttentionLink() {
  useAttentionLink();
  return null;
}

function WorkspaceKeys() {
  useWorkspaceKeys();
  return null;
}

/**
 * Resolves a legacy /history?idx=n or /executions?idx=n link to its run. The
 * history is read only while such a link is open (the component is mounted
 * then).
 */
function LegacyHistoryRedirect() {
  useLegacyHistoryRedirect(useRunHistory({ enabled: true }));
  return null;
}

/**
 * Body of the workflow page in workspace mode: bar, canvas and dock. One pane
 * shows the workflow and the selected run (?run). It is memoized: the page
 * renders for each event of its SSE feed, and the workspace follows only a
 * change of its props.
 */
export const WorkflowWorkspace = memo(function WorkflowWorkspace({
  fileName,
  dagData,
  refreshDag,
  legacyHistoryIdx,
  standaloneRun = null,
}: WorkflowWorkspaceProps) {
  const dag = dagData.dag;

  if (!dag) return null;

  return (
    // Every shared dialog of the workspace renders above the node view.
    <DialogLayerProvider value="raised">
      <WorkspaceDataProvider
        fileName={fileName}
        dagData={dagData}
        refreshDag={refreshDag}
        standaloneRun={standaloneRun}
      >
        <DockProvider>
          <RightPanelProvider>
            <WorkspaceDAGContext fileName={fileName} name={dag.name}>
              <WorkspaceDagFiles fileName={fileName} dagData={dagData}>
                <WorkspaceRunHosts>
                  <RunLinksHost>
                    <WorkspaceEditorProvider>
                      <ChatPanelProvider>
                        <SettingsLeaveGuardProvider>
                          <EditorLeaveGuard />
                          <RunStartProvider>
                            <WorkspaceLayout
                              bar={
                                <WorkflowBar
                                  fileName={fileName}
                                  dagData={dagData}
                                />
                              }
                              main={
                                <div
                                  data-testid="ww-pane"
                                  className="flex h-full min-h-0 w-full min-w-0 flex-1 flex-col"
                                >
                                  <StepLinksHost>
                                    <WorkspaceCanvas
                                      fileName={fileName}
                                      dagData={dagData}
                                    />
                                  </StepLinksHost>
                                </div>
                              }
                              // The dock is always mounted and shows the selected run.
                              dock={<LogsDock fileName={fileName} dag={dag} />}
                            />
                            <WorkflowCommands fileName={fileName} dag={dag} />
                            <WorkspaceKeys />
                            <AttentionLink />
                            {legacyHistoryIdx !== null && (
                              <LegacyHistoryRedirect />
                            )}
                          </RunStartProvider>
                        </SettingsLeaveGuardProvider>
                      </ChatPanelProvider>
                    </WorkspaceEditorProvider>
                  </RunLinksHost>
                </WorkspaceRunHosts>
              </WorkspaceDagFiles>
            </WorkspaceDAGContext>
          </RightPanelProvider>
        </DockProvider>
      </WorkspaceDataProvider>
    </DialogLayerProvider>
  );
});
