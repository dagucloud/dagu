// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useDeferredValue, useMemo, useSyncExternalStore } from 'react';
import { useSchema } from '@/contexts/SchemaContext';
import {
  parseDagDocLenient,
  resolveStepNames,
} from '@/features/visual-editor/doc';
import {
  allowEdit,
  networkPlaces,
  readBuiltinNames,
  type BuiltinNames,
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
  'isDirty' | 'getBuffer' | 'getDag' | 'subscribe' | 'edit'
>;

/**
 * The editor in which the details of a step of the run holder add an entry
 * to the network of its sandbox (Spec 117, "UI and REST API"), or null. It
 * is null where the edit could change no document or the wrong one: for a
 * person who may not edit the workflow, while the canvas is frozen because
 * the YAML does not parse, while the editor shows another workflow of the
 * file, in the view of the definition of the run, and for a run of another
 * workflow, as a sub-run of another DAG of the file. A run of a remote node
 * edits the file of that node, which the workspace has open.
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
    state.hasVisualEditor &&
    !state.frozen &&
    url.def !== 'run' &&
    holder !== null &&
    holder.name === dagData.dag?.name;
  return open ? handle : null;
}

/** The network of the sandbox of a step in the document of an editor. */
export interface StepNetwork {
  /** Where the document writes the entries, read again when it changes. */
  places: NetworkPlaces;
  /** Whether the document has changes that a run does not use yet. */
  unsaved: boolean;
  /** Adds entry to the network where the document writes it now. */
  allow(entry: string): void;
}

const NO_SUBSCRIPTION = () => () => {};

/**
 * The network of the sandbox of the step stepName of the document that
 * editor has open, read again when the document or its DAG changes, as by
 * an undo or a save; null without an editor, and until its text loads. A
 * step is found by its name, as the canvas finds the step of a run.
 */
export function useStepNetwork(
  editor: NetworkEditor | null,
  stepName: string
): StepNetwork | null {
  const subscribe = editor?.subscribe ?? NO_SUBSCRIPTION;
  const text = useSyncExternalStore(subscribe, () => editor?.getBuffer() ?? '');
  const details = useSyncExternalStore(subscribe, () => editor?.getDag());
  const unsaved = useSyncExternalStore(
    subscribe,
    () => editor?.isDirty() ?? false
  );
  // Typing in the YAML does not wait for the read.
  const shown = useDeferredValue(text);
  const { schema } = useSchema();
  const builtins = useMemo(() => readBuiltinNames(schema ?? {}), [schema]);
  return useMemo<StepNetwork | null>(() => {
    if (!editor || shown === '') return null;
    return {
      places: placesOf(shown, details, stepName, builtins),
      unsaved,
      allow: (entry) => {
        // The places shown can lag behind the document, whose steps an
        // edit can have moved since. A document that no longer takes the
        // entry shows why once it is read.
        const now = placesOf(
          editor.getBuffer(),
          editor.getDag(),
          stepName,
          builtins
        );
        if (now.kind === 'places') editor.edit(allowEdit(now.places, entry));
      },
    };
  }, [editor, shown, details, unsaved, stepName, builtins]);
}

function placesOf(
  text: string,
  details: ApiDAGDetails | undefined,
  stepName: string,
  builtins: BuiltinNames
): NetworkPlaces {
  const model = parseDagDocLenient(text);
  const key = resolveStepNames(model, details).byName[stepName];
  if (key === undefined) return { kind: 'elsewhere' };
  return networkPlaces(
    model,
    key,
    builtins,
    serverStepNamed(details, stepName)
  );
}

function serverStepNamed(details: ApiDAGDetails | undefined, name: string) {
  return (
    details?.steps?.find((step) => step.name === name) ??
    Object.values(details?.handlerOn ?? {}).find((step) => step?.name === name)
  );
}
