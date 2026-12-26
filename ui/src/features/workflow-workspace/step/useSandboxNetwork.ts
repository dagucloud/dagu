// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useDeferredValue, useMemo, useSyncExternalStore } from 'react';
import { useSchema } from '@/contexts/SchemaContext';
import {
  parseDagDocLenient,
  resolveStepNames,
} from '@/features/visual-editor/doc';
import {
  networkPlaces,
  readBuiltinNames,
  type NetworkPlaces,
} from '@/features/visual-editor/inspector/sections/sandbox/stepSandbox';
import { useWorkspaceEditor } from '../canvas/WorkspaceEditorContext';
import type {
  ApiDAGDetails,
  ApiDAGRunDetails,
  WorkspaceEditorHandle,
} from '../contracts';
import { useWorkspaceData } from '../data/context';
import { useWorkspaceUrl } from '../state/workspaceUrl';

/** What the details of a step use of the editor of the open workflow. */
export type NetworkEditor = Pick<
  WorkspaceEditorHandle,
  'getBuffer' | 'getDag' | 'subscribe' | 'edit'
>;

/**
 * The editor in which the details of a step of the run holder add an entry
 * to the network of its sandbox (Spec 117, "UI and REST API"), or null. It
 * is null where the edit could change no document or the wrong one: for a
 * person who may not edit the workflow, while the YAML does not parse, in
 * the view of the definition of the run, and for a run of another workflow,
 * as a sub-run of another DAG of the file. A run of a remote node edits the
 * file of that node, which the workspace has open.
 */
export function useNetworkEditor(
  holder: ApiDAGRunDetails | null
): NetworkEditor | null {
  const { handle, state } = useWorkspaceEditor();
  const [url] = useWorkspaceUrl();
  const { dagData } = useWorkspaceData('useNetworkEditor');
  const open =
    state !== null &&
    state.editable &&
    !state.frozen &&
    url.def !== 'run' &&
    holder !== null &&
    holder.name === dagData.dag?.name;
  return open ? handle : null;
}

const NO_SUBSCRIPTION = () => () => {};

/**
 * Where the step stepName of the document that editor has open writes the
 * entries of the network of its sandbox, read again when the document or
 * its DAG changes, as by an undo; null without an editor. A step is found by
 * its name, as the canvas finds the step of a run.
 */
export function useNetworkPlaces(
  editor: NetworkEditor | null,
  stepName: string
): NetworkPlaces | null {
  const subscribe = editor?.subscribe ?? NO_SUBSCRIPTION;
  const text = useSyncExternalStore(subscribe, () => editor?.getBuffer() ?? '');
  const details = useSyncExternalStore(subscribe, () => editor?.getDag());
  // Typing in the YAML does not wait for the read.
  const shown = useDeferredValue(text);
  const { schema } = useSchema();
  const builtins = useMemo(() => readBuiltinNames(schema ?? {}), [schema]);
  return useMemo<NetworkPlaces | null>(() => {
    if (!editor) return null;
    const model = parseDagDocLenient(shown);
    const key = resolveStepNames(model, details).byName[stepName];
    if (key === undefined) return { kind: 'elsewhere' };
    return networkPlaces(
      model,
      key,
      builtins,
      serverStepNamed(details, stepName)
    );
  }, [editor, shown, details, stepName, builtins]);
}

function serverStepNamed(details: ApiDAGDetails | undefined, name: string) {
  return (
    details?.steps?.find((step) => step.name === name) ??
    Object.values(details?.handlerOn ?? {}).find((step) => step?.name === name)
  );
}
