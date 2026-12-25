// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { isSandboxName } from '@/pages/sandboxes/paths';
import type {
  ActionCatalogEntry,
  DagDocModel,
  DagEditOp,
  StepKey,
  StepView,
} from '../../../contracts';
import { diffFormData } from '../../formDiff';
import { isPlainObject } from '../../paramsForm';
import { isRunStep } from '../Action';

// Spec 117, "The Field sandbox", "Which Steps Run in a Sandbox", and "Which
// Sandbox a Step Uses".

export const SANDBOX_KEY = 'sandbox';

/**
 * The image of a sandbox whose description names none, when Dagu makes it
 * (Spec 117, "Which Sandbox a Step Uses").
 */
export const DEFAULT_SANDBOX_IMAGE = 'node:26';

/** Why a step that is neither a run nor a harness.run step has no sandbox. */
export const ONLY_RUN_STEPS =
  'Only run and harness.run steps can run in a sandbox.';

const HARNESS_ACTION = 'harness.run';

/** The key `sandbox` of a step, by the form in which it is written. */
export type StepSandbox =
  | { form: 'absent' }
  | { form: 'false' }
  | { form: 'true' }
  | { form: 'object'; object: Record<string, unknown> }
  /** The name of a sandbox that an object of the document describes. */
  | { form: 'name'; name: string }
  /** A value of another type, which the validation reports. */
  | { form: 'other'; value: unknown };

export function readStepSandbox(step: StepView): StepSandbox {
  if (!Object.prototype.hasOwnProperty.call(step.value, SANDBOX_KEY)) {
    return { form: 'absent' };
  }
  const value = step.value[SANDBOX_KEY];
  if (value === false) return { form: 'false' };
  if (value === true) return { form: 'true' };
  if (typeof value === 'string') return { form: 'name', name: value };
  if (isPlainObject(value)) return { form: 'object', object: value };
  return { form: 'other', value };
}

/** The name of the sandbox that the step describes or names, or ''. */
export function sandboxName(sandbox: StepSandbox): string {
  if (sandbox.form === 'name') return sandbox.name;
  if (sandbox.form === 'object' && typeof sandbox.object.name === 'string') {
    return sandbox.object.name;
  }
  return '';
}

/** A place of the document that describes a named sandbox. */
export type SandboxOwner =
  | { kind: 'dag' }
  /**
   * key is that of the step or handler that holds the object, also for
   * an object in its foreach body.
   */
  | { kind: 'step'; key: StepKey; label: string };

/** What the document of a DAG tells of its sandboxes. */
export interface WorkflowSandboxes {
  /** The sandbox of the DAG, null without one; name is '' when it has none. */
  dag: { name: string } | null;
  /** The places that describe each name, the DAG first. */
  owners: ReadonlyMap<string, readonly SandboxOwner[]>;
  /** The literal names that the document describes or names, in order. */
  names: readonly string[];
}

/**
 * Reads the sandboxes of the DAG, its steps, its handlers, and their
 * foreach bodies.
 */
export function workflowSandboxes(model: DagDocModel): WorkflowSandboxes {
  const owners = new Map<string, SandboxOwner[]>();
  const names = new Set<string>();
  const visit = (value: unknown, owner: SandboxOwner) => {
    const name = isPlainObject(value) ? value.name : value;
    if (typeof name !== 'string' || !isSandboxName(name)) return;
    names.add(name);
    if (isPlainObject(value)) {
      owners.set(name, [...(owners.get(name) ?? []), owner]);
    }
  };
  visit(model.sandbox, { kind: 'dag' });
  for (const step of [...model.steps, ...model.handlers]) {
    const key = step.key;
    const walk = (value: Record<string, unknown>, label: string) => {
      visit(value[SANDBOX_KEY], { kind: 'step', key, label });
      const body = isPlainObject(value.foreach) ? value.foreach.steps : null;
      for (const item of Array.isArray(body) ? body : []) {
        if (isPlainObject(item)) walk(item, stepLabel(item) ?? label);
      }
    };
    walk(step.value, step.explicitName ?? step.id ?? key);
  }
  const value = model.sandbox;
  const dag =
    value === true || typeof value === 'string' || isPlainObject(value)
      ? { name: isPlainObject(value) ? textOf(value.name) : textOf(value) }
      : null;
  return { dag, owners, names: [...names] };
}

function stepLabel(value: Record<string, unknown>): string | undefined {
  for (const key of ['name', 'id']) {
    const text = value[key];
    if (typeof text === 'string' && text.trim() !== '') return text;
  }
  return undefined;
}

function textOf(value: unknown): string {
  return typeof value === 'string' ? value : '';
}

/**
 * The place, other than the step with key, that describes the sandbox
 * name, or null when none does: the step then describes it itself.
 */
export function ownerElsewhere(
  workflow: WorkflowSandboxes,
  name: string,
  key: StepKey
): SandboxOwner | null {
  return (
    workflow.owners
      .get(name)
      ?.find((owner) => owner.kind === 'dag' || owner.key !== key) ?? null
  );
}

/**
 * Why the step cannot have a sandbox of its own, or null when it can: a
 * run step, a harness.run step, or a custom action, which can expand to
 * either. The validation of the document reports the rules that depend on
 * the other fields of the step and of the DAG.
 */
export function sandboxRefusal(
  step: StepView,
  catalog: readonly ActionCatalogEntry[]
): string | null {
  if (isRunStep(step)) return null;
  const action = step.action?.trim() ?? '';
  if (action === HARNESS_ACTION) return null;
  const builtin =
    catalog.find((entry) => entry.name === action)?.source === 'builtin';
  return action !== '' && !builtin ? null : ONLY_RUN_STEPS;
}

function setSandbox(key: StepKey, value: unknown): DagEditOp {
  return { kind: 'setStepField', step: key, path: [SANDBOX_KEY], value };
}

/**
 * Where a step runs, as a choice of the form: as the DAG says, without the
 * key; on the host, by `false`; or in a sandbox of its own.
 */
export type SandboxChoice = 'absent' | 'false' | 'own';

/**
 * The edit of a choice: it removes the key, writes `false`, or writes
 * `true`, a sandbox of the run with the defaults.
 */
export function choiceEdit(key: StepKey, choice: SandboxChoice): DagEditOp {
  return setSandbox(key, choice === 'absent' ? undefined : choice === 'own');
}

/**
 * The edit that sets one key of the sandbox that the step describes, or
 * removes it for undefined, or null when nothing changes. A list keeps the
 * nodes of the entries that stay in place. The last key that goes leaves
 * `true`, a sandbox with the defaults.
 */
export function settingEdit(
  key: StepKey,
  sandbox: StepSandbox,
  setting: string,
  value: unknown
): DagEditOp | null {
  if (sandbox.form === 'true') {
    return value === undefined ? null : setSandbox(key, { [setting]: value });
  }
  if (sandbox.form !== 'object') return null;
  const { object } = sandbox;
  if (value === undefined && Object.keys(object).every((k) => k === setting)) {
    return setting in object ? setSandbox(key, true) : null;
  }
  const fields = diffFormData(object[setting], value, [SANDBOX_KEY, setting]);
  return fields.length > 0
    ? { kind: 'setStepFields', step: key, fields }
    : null;
}

/**
 * The edit that gives the sandbox of the step the name, or null when
 * nothing changes. A name that another place of the document describes is
 * written in the string form, which takes the settings of that place. Any
 * other name goes in the object, and '' removes it, for a sandbox of the
 * run.
 */
export function nameEdit(
  key: StepKey,
  sandbox: StepSandbox,
  name: string,
  workflow: WorkflowSandboxes
): DagEditOp | null {
  if (name === sandboxName(sandbox)) return null;
  if (name === '') {
    return sandbox.form === 'name'
      ? setSandbox(key, true)
      : settingEdit(key, sandbox, 'name', undefined);
  }
  if (ownerElsewhere(workflow, name, key)) return setSandbox(key, name);
  return sandbox.form === 'object'
    ? settingEdit(key, sandbox, 'name', name)
    : setSandbox(key, { name });
}
