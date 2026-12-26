// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

/**
 * Types of the props that a host page gives to DAGSpec, and of the handle
 * that DAGSpec gives back.
 *
 * @module features/dags/components/dag-editor
 */
import type { ReactNode, Ref } from 'react';
import type { components } from '@/api/v1/schema';
import type {
  EditorHostProps,
  VisualEditorHandle,
  VisualEditorState,
} from '@/features/visual-editor/contracts';

type DAGDetails = components['schemas']['DAGDetails'];

export type {
  EditorHostProps,
  EditorNotice,
  PaletteTarget,
  RunSource,
  StepCommand,
  StepCommandGates,
  VisualEditorHandle,
  VisualEditorState,
} from '@/features/visual-editor/contracts';

/** The state of the validation of the edited text, as the Save button shows it. */
export type SaveState =
  | 'clean'
  | 'unchecked'
  | 'validating'
  | 'valid'
  | 'warnings'
  | 'errors';

export interface WorkspaceEditorState extends VisualEditorState {
  loaded: boolean;
  editable: boolean;
  dirty: boolean;
  saving: boolean;
  saveState: SaveState;
  hasDraft: boolean;
  conflict: boolean;
  /**
   * Whether the visual editor of the DAG shows, so that the methods of
   * VisualEditorHandle reach it: false before it loads, and while the editor
   * shows another DAG of the file.
   */
  hasVisualEditor: boolean;
}

export interface WorkspaceEditorHandle extends VisualEditorHandle {
  /** Same as the Save button: SaveDiffDialog when dirty and not saving; else no-op. */
  save(): void;
  /** Same as the 'Revert to the last save' button, with no confirmation. */
  discard(): void;
  /** "Revert to this run's YAML": sets the text and marks it dirty. */
  replaceBuffer(text: string): void;
  isDirty(): boolean;
  getBuffer(): string;
  /**
   * The definition that the server built from the buffer, as the canvas
   * shows it: the saved one while a draft is not checked or does not build.
   */
  getDag(): DAGDetails | undefined;
  /**
   * Calls listener after each change of what isDirty, getBuffer, or getDag
   * gives, until the returned call.
   */
  subscribe(listener: () => void): () => void;
  /** Same as the Copy button over the YAML editor. */
  copyYaml(): Promise<void>;
}

export interface WorkspaceNotice {
  id:
    | 'draft'
    | 'frozen'
    | 'edit-refused'
    | 'run-not-found'
    | 'approval-resume'
    | 'actions-waiting'
    | 'monitoring-offer'
    | 'validation'
    | string;
  tone: 'info' | 'warning' | 'error';
  message: ReactNode;
  /**
   * The button of the notice. `run` gets the modifier keys of the click,
   * for an action that opens a new tab on Cmd/Ctrl-click.
   */
  action?: {
    label: ReactNode;
    run(click?: { metaKey: boolean; ctrlKey: boolean }): void;
  };
  /** A second button after the action, such as 'Discard'. */
  secondaryAction?: { label: ReactNode; run(): void };
  dismissible?: boolean;
  /**
   * Called when the user dismisses a dismissible notice. The notice line
   * hides the notice at once, or, when this returns a promise, once it
   * resolves true.
   */
  dismiss?(): void | Promise<boolean>;
  /** The highest shows; the others count in a '+n' popover. */
  priority: number;
}

export interface DAGSpecHostProps extends EditorHostProps {
  /** The root of DAGSpec fills the height of its parent. */
  fillHeight?: boolean;
  /** With it, the YAML and form section is open exactly when state is not null. */
  ndv?: {
    /** 'docked' is the YAML panel of the file; 'expanded' is a step's node view. */
    state: 'docked' | 'expanded' | null;
    onStateChange(s: 'docked' | 'expanded' | null): void;
    /** False for a hidden pane: it follows the state and never corrects it. Default true. */
    active?: boolean;
  };
  /** With chrome.compactNotices: rendered in one notice line (NoticeLine). */
  notices?: WorkspaceNotice[];
  /**
   * Wraps the overview of the Workflow panel with the tabs of the host. It
   * gets the overview and the DAG of the preview. With it the panel is
   * `bare`: the host content brings its own body.
   */
  renderWorkflowPanel?(overview: ReactNode, dag: DAGDetails): ReactNode;
  /** The Workflow panel shows when the editor mounts. */
  initialWorkflowOpen?: boolean;
  /** Called when the Workflow panel opens or closes. */
  onWorkflowOpenChange?(open: boolean): void;
  /**
   * Opens the page of a workflow that a step calls, when it is no workflow
   * of this file. Without it, opening such a step opens its step view.
   */
  onOpenWorkflow?(fileName: string): void;
  /** Null until the spec has loaded. */
  editorHandleRef?: Ref<WorkspaceEditorHandle>;
  onEditorStateChange?(s: WorkspaceEditorState): void;
}
