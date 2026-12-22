// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { linkedNamespace, namespaceLink } from '@/lib/namespace';

type DAGRunPageURLInput = {
  rootDAGRunName: string;
  rootDAGRunId: string;
  /**
   * The workflow file of the root run. A caller that has it passes it: the
   * name of a DAG can differ from the name of its file.
   */
  fileName?: string;
  remoteNode: string;
  /** Workspace scope (?workspace) to keep on the target page. */
  workspace?: string;
  /**
   * A sub-run of the root run. The link opens it on the sub-run stack of the
   * root run (?subRun); ?step then names a step of the sub-run.
   */
  subDAGRunId?: string;
  /** A step of the sub-run when subDAGRunId is set, else of the root run. */
  step?: string;
  /** Dock tab, for example 'artifacts'. It belongs to the root run. */
  dock?: string;
};

type LegacyDAGPageURLInput = {
  fileName: string;
  remoteNode: string;
  workspace?: string;
  tab?: string;
  rootDAGRunName?: string;
  rootDAGRunId?: string;
  subDAGRunId?: string;
  step?: string;
  stream?: string;
  run?: never;
  runName?: never;
  dock?: never;
  yaml?: never;
  mode?: never;
};

/** A workflow page URL in the form of the workspace: ?run selects the run, never ?dagRunId. */
type WorkspaceDAGPageURLInput = {
  fileName: string;
  remoteNode: string;
  workspace?: string;
  run?: string;
  /**
   * The DAG name of the run. The URL names it in ?dagRunName when it is not
   * the name of the file, as for a run started with --name: the workflow page
   * takes the name of the file for the DAG name of a run otherwise.
   */
  runName?: string;
  /** A sub-run of the run to open on the sub-run stack. ?step is then its step. */
  subRun?: string;
  step?: string;
  /** Dock tab, for example 'log'. */
  dock?: string;
  /** 'attention' opens what needs the user in the run (?focus). */
  focus?: string;
  /** Opens the YAML editor of the workflow file (?ndv=docked). */
  yaml?: boolean;
  tab?: never;
  rootDAGRunName?: never;
  rootDAGRunId?: never;
  subDAGRunId?: never;
  stream?: never;
};

type DAGPageURLInput = LegacyDAGPageURLInput | WorkspaceDAGPageURLInput;

/** True when the name of the file gives the DAG name of the run: a URL need not name it. */
export function fileGivesRunName(fileName: string, runName: string): boolean {
  return runName === fileName.replace(/\.ya?ml$/, '');
}

function appendQuery(path: string, params: URLSearchParams): string {
  const query = params.toString();
  return query ? `${path}?${query}` : path;
}

/**
 * The URL of a run: the workflow page of the root run with ?run, and with
 * ?subRun for a sub-run. Callers that hold only a run list row pass its name
 * and id as the root.
 */
export function buildDAGRunPageURL({
  rootDAGRunName,
  rootDAGRunId,
  fileName,
  remoteNode,
  workspace,
  subDAGRunId,
  step,
  dock,
}: DAGRunPageURLInput): string {
  return buildWorkspaceDAGPageURL({
    fileName: fileName ?? rootDAGRunName,
    remoteNode,
    workspace,
    run: rootDAGRunId,
    runName: fileName ? rootDAGRunName : undefined,
    subRun:
      subDAGRunId && subDAGRunId !== rootDAGRunId ? subDAGRunId : undefined,
    step,
    dock,
  });
}

type RunFileInput = {
  dagRunId: string;
  rootDAGRunId?: string;
  sourceFileName?: string;
};

/**
 * The workflow file to open for the root run, from run details the caller
 * holds. Only the run endpoint sets `sourceFileName`; a caller that has run
 * details from a workflow list or history passes the file of its page as
 * `pageFileName`. A sub-run has the file of its own DAG, not of its root, so
 * it gives none and the link names the root by its DAG name.
 */
export function rootRunFileName(
  run: RunFileInput | null | undefined,
  pageFileName?: string
): string | undefined {
  if (!run || (run.rootDAGRunId && run.rootDAGRunId !== run.dagRunId)) {
    return undefined;
  }
  return run.sourceFileName || pageFileName || undefined;
}

export function buildDAGPageURL(input: DAGPageURLInput): string {
  if (input.run || input.dock || input.yaml) {
    return buildWorkspaceDAGPageURL(input as WorkspaceDAGPageURLInput);
  }
  const {
    fileName,
    remoteNode,
    workspace,
    tab,
    rootDAGRunName,
    rootDAGRunId,
    subDAGRunId,
    step,
    stream,
  } = input as LegacyDAGPageURLInput;
  const params = new URLSearchParams();
  params.set('remoteNode', remoteNode);
  if (workspace) {
    params.set('workspace', workspace);
  }
  if (rootDAGRunId) {
    params.set('dagRunId', rootDAGRunId);
  }
  if (rootDAGRunName) {
    params.set('dagRunName', rootDAGRunName);
  }
  if (subDAGRunId) {
    params.set('subDAGRunId', subDAGRunId);
  }
  if (step) {
    params.set('step', step);
  }
  if (stream) {
    params.set('stream', stream);
  }

  const path = tab
    ? `/dags/${encodeURIComponent(fileName)}/${encodeURIComponent(tab)}`
    : `/dags/${encodeURIComponent(fileName)}`;
  return appendQuery(path, params);
}

function buildWorkspaceDAGPageURL({
  fileName,
  remoteNode,
  workspace,
  run,
  runName,
  subRun,
  step,
  dock,
  focus,
  yaml,
}: WorkspaceDAGPageURLInput): string {
  const params = new URLSearchParams();
  params.set('remoteNode', remoteNode);
  if (workspace) {
    params.set('workspace', workspace);
  }
  if (run) {
    params.set('run', run);
    if (runName && !fileGivesRunName(fileName, runName)) {
      params.set('dagRunName', runName);
    }
  }
  if (subRun) {
    params.set('subRun', subRun);
  }
  if (step) {
    params.set('step', step);
  }
  if (dock) {
    params.set('dock', dock);
  }
  if (focus) {
    params.set('focus', focus);
  }
  if (yaml) {
    params.set('ndv', 'docked');
  }
  const path = `/dags/${encodeURIComponent(fileName)}`;
  return appendQuery(path, params);
}

/** The status tabs of the old run page that the Run panel of the workspace has as dock tabs. */
const LEGACY_RUN_TAB_DOCK: Readonly<Record<string, string>> = {
  timeline: 'timeline',
  outputs: 'outputs',
  artifacts: 'artifacts',
  agent: 'agent',
  chat: 'chat',
  tasks: 'tasks',
  approval: 'actions',
  'human-tasks': 'actions',
};

/**
 * The workflow page URL for a link to the removed run page
 * /dag-runs/:name/:dagRunId. A sub-run link (?subDAGRunId with the root run
 * in ?dagRunId and ?dagRunName) opens its root run with the sub-run in
 * ?subRun, and ?step is a step of the sub-run. remoteNode and workspace stay;
 * the old ?tab becomes ?dock. ?focus stays on a link to a root run.
 */
export function legacyRunPageRedirectURL(
  name: string,
  dagRunId: string,
  search: URLSearchParams,
  fallbackRemoteNode: string
): string {
  const subDAGRunId = search.get('subDAGRunId');
  const rootId = subDAGRunId ? search.get('dagRunId') : null;
  const rootName = subDAGRunId ? search.get('dagRunName') : null;
  const runId = rootId || dagRunId;
  const subRun = subDAGRunId && subDAGRunId !== runId ? subDAGRunId : undefined;
  // The tab of a sub-run link is a tab of the sub-run, not of the dock of
  // its root.
  const tab = subRun ? null : search.get('tab');
  const url = buildWorkspaceDAGPageURL({
    fileName: rootName || name,
    remoteNode: search.get('remoteNode')?.trim() || fallbackRemoteNode,
    workspace: search.get('workspace') || undefined,
    run: runId === 'latest' ? undefined : runId,
    subRun,
    step: search.get('step') || undefined,
    dock: (tab && LEGACY_RUN_TAB_DOCK[tab]) || undefined,
    focus: (!subRun && search.get('focus')) || undefined,
  });
  // A link that names a namespace opens the run in it.
  return namespaceLink(url, linkedNamespace(search)?.trim() || '');
}

type RunningTaskLike = {
  dagName: string;
  dagRunId: string;
  rootDagRunName?: string;
  rootDagRunId?: string;
  parentDagRunName?: string;
  parentDagRunId?: string;
};

/**
 * The run that a worker task opens: the task itself, or for a child task its
 * root run, or its parent when the root is not known, with the child task as
 * the sub-run to show.
 */
export function runningTaskRoot(task: RunningTaskLike): {
  name: string;
  dagRunId: string;
  subDAGRunId?: string;
} {
  const isChild = Boolean(task.parentDagRunName && task.parentDagRunId);
  const dagRunId =
    (isChild ? task.rootDagRunId || task.parentDagRunId : undefined) ||
    task.dagRunId;
  return {
    name:
      (isChild ? task.rootDagRunName || task.parentDagRunName : undefined) ||
      task.dagName,
    dagRunId,
    subDAGRunId: dagRunId !== task.dagRunId ? task.dagRunId : undefined,
  };
}

/** The URL of the run of a worker task, the run of runningTaskRoot. */
export function buildRunningTaskURL(
  task: RunningTaskLike,
  remoteNode: string
): string {
  const root = runningTaskRoot(task);
  return buildDAGRunPageURL({
    rootDAGRunName: root.name,
    rootDAGRunId: root.dagRunId,
    subDAGRunId: root.subDAGRunId,
    remoteNode,
  });
}
