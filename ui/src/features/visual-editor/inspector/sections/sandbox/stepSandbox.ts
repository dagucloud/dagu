// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { isSandboxName } from '@/pages/sandboxes/paths';
import type {
  ApiStep,
  DagDocModel,
  DagEditOp,
  JSONSchema,
  StepKey,
} from '../../../contracts';
import {
  builtinActionNames,
  builtinStepTypes,
  readActionRules,
} from '../../actionRules';
import { sameValue } from '../../formDiff';
import { isPlainObject } from '../../paramsForm';

// Spec 117, "The Field sandbox", "Which Steps Run in a Sandbox", and "Which
// Sandbox a Step Uses".

export const SANDBOX_KEY = 'sandbox';

/**
 * The image of a sandbox whose description names none, when Dagu makes it
 * (Spec 117, "Which Sandbox a Step Uses").
 */
export const DEFAULT_SANDBOX_IMAGE = 'node:26';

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

/** Reads the key `sandbox` of the plain value of a step. */
export function readStepSandbox(step: Record<string, unknown>): StepSandbox {
  if (!Object.prototype.hasOwnProperty.call(step, SANDBOX_KEY)) {
    return { form: 'absent' };
  }
  const value = step[SANDBOX_KEY];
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
 * Reads the sandboxes of the DAG, whose plain value is dag, and of the
 * steps and handlers of model and their foreach bodies.
 */
export function workflowSandboxes(
  model: DagDocModel,
  dag: Record<string, unknown>
): WorkflowSandboxes {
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
  const value = dag[SANDBOX_KEY];
  visit(value, { kind: 'dag' });
  // An alias can put a step in its own foreach body.
  const walking = new Set<Record<string, unknown>>();
  for (const step of [...model.steps, ...model.handlers]) {
    const key = step.key;
    const walk = (item: Record<string, unknown>, label: string) => {
      if (walking.has(item)) return;
      walking.add(item);
      visit(item[SANDBOX_KEY], { kind: 'step', key, label });
      const body = isPlainObject(item.foreach) ? item.foreach.steps : null;
      for (const entry of Array.isArray(body) ? body : []) {
        if (isPlainObject(entry)) walk(entry, stepLabel(entry) ?? label);
      }
      walking.delete(item);
    };
    walk(step.value, step.explicitName ?? step.id ?? key);
  }
  const described =
    value === true || typeof value === 'string' || isPlainObject(value);
  return {
    dag: described
      ? { name: textOf(isPlainObject(value) ? value.name : value) }
      : null,
    owners,
    names: [...names],
  };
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

/** The built-in actions and legacy step types that the schema names. */
export interface BuiltinNames {
  actions: ReadonlySet<string>;
  /** The open families of actions, such as `redis.<command>`. */
  actionPatterns: readonly RegExp[];
  types: ReadonlySet<string>;
}

export function readBuiltinNames(schema: JSONSchema): BuiltinNames {
  return {
    actions: new Set(builtinActionNames(schema)),
    actionPatterns: readActionRules(schema).flatMap((rule) =>
      rule.pattern ? [rule.pattern] : []
    ),
    types: new Set(builtinStepTypes(schema)),
  };
}

/**
 * Whether a step can run in a sandbox, by the rules of Spec 117, "Which
 * Steps Run in a Sandbox":
 *
 * - fits: a run, harness.run, or agent.run step on the host that runs the
 *   DAG; the sandbox of the DAG is its default.
 * - refused: a step that cannot have one, which runs as without the
 *   sandbox of the DAG or fails with it; reason says why.
 * - unknown: a step of a custom action or of a legacy definition, whose
 *   expansion decides.
 * - unchecked: a step that the document allows, but that the server has
 *   not built: a base config, which only the server reads, can run it on
 *   another host.
 *
 * The validation of the DAG reports what this leaves out: the rules of the
 * agents of a harness.run or agent.run step.
 */
export type SandboxFit =
  | { kind: 'fits' }
  | { kind: 'refused'; reason: string }
  | { kind: 'unknown' }
  | { kind: 'unchecked' };

const FITS: SandboxFit = { kind: 'fits' };
const UNKNOWN: SandboxFit = { kind: 'unknown' };
const UNCHECKED: SandboxFit = { kind: 'unchecked' };

const refused = (reason: string): SandboxFit => ({ kind: 'refused', reason });

/** The reasons of a refusal, as the form shows them. */
const REASON = {
  action: 'Only run, harness.run, and agent.run steps can run in a sandbox.',
  container: 'A step with a container cannot run in a sandbox.',
  dagContainer:
    'The steps of a workflow with a container cannot run in a sandbox.',
  nodes:
    'A step with nodes runs on other hosts, so it cannot run in a sandbox.',
  ssh: "The workflow's ssh runs this command on another host, so it cannot run in a sandbox.",
  redis:
    "The workflow's redis makes this command a Redis command, so it cannot run in a sandbox.",
  boundNode:
    'This command runs on the node that the run is bound to, so it cannot run in a sandbox.',
  remoteAgent:
    'Its provider or a fallback entry is a remote agent, which runs on another host, so it cannot run in a sandbox.',
  baseConfig:
    'A base config of the workflow runs this step on another host, so it cannot run in a sandbox.',
} as const;

/** The value of the key node of a DAG that binds its runs to a node. */
const BOUND_NODE = 'required';
const REMOTE_TRANSPORTS = ['websocket', 'http'];

/**
 * The step and dag are plain values as the loader reads them, with their
 * merge keys applied. built is the step as the server last built the DAG,
 * with its base configs, which only the server reads.
 */
export function sandboxFit(
  step: Record<string, unknown>,
  dag: Record<string, unknown>,
  builtins: BuiltinNames,
  built: ApiStep | undefined
): SandboxFit {
  if (isSet(step.container)) return refused(REASON.container);
  if (isSet(dag.container)) return refused(REASON.dagContainer);
  if (isSet(step.nodes)) return refused(REASON.nodes);
  const runs = whatStepRuns(step, builtins);
  if (runs === 'custom') return UNKNOWN;
  if (runs === 'other') return refused(REASON.action);
  const agent = runs === 'harness' || runs === 'agentRun';
  if (agent && reachesRemoteAgent(step, dag, runs === 'harness')) {
    return refused(REASON.remoteAgent);
  }
  // A transport of the DAG or of a base config takes a command step that
  // names no type, and gives the built step its type.
  if (runs === 'inferredCommand') {
    const type = built?.executorConfig?.type;
    if (type === 'container') return refused(REASON.dagContainer);
    if (isSet(dag.ssh) || type === 'ssh') return refused(REASON.ssh);
    if (isSet(dag.redis) || type === 'redis') return refused(REASON.redis);
  }
  if (!agent && dag.node === BOUND_NODE) {
    return refused(REASON.boundNode);
  }
  switch (built?.dagSandboxDefault) {
    case true:
      return FITS;
    case false:
      return refused(REASON.baseConfig);
    default:
      return UNCHECKED;
  }
}

const EXEC_ACTION = 'exec';
const HARNESS_ACTION = 'harness.run';
const AGENT_RUN_ACTION = 'agent.run';
const HARNESS_TYPE = 'harness';
const COMMAND_TYPES = ['command', 'shell'];
const COMMAND_KEYS = ['run', 'command', 'script', 'exec'];
const OTHER_KEYS = ['call', 'parallel', 'foreach'];

/**
 * What a step runs, by its action, its legacy type, or its keys: a
 * command, with or without a type that names it; a harness; an agent.run
 * step; something else; or what a custom action or legacy definition
 * expands to.
 */
function whatStepRuns(
  step: Record<string, unknown>,
  builtins: BuiltinNames
):
  | 'inferredCommand'
  | 'typedCommand'
  | 'harness'
  | 'agentRun'
  | 'other'
  | 'custom' {
  const action = trimmed(step.action);
  if (action !== '') {
    if (action === EXEC_ACTION) return 'inferredCommand';
    if (action === HARNESS_ACTION) return 'harness';
    if (action === AGENT_RUN_ACTION) return 'agentRun';
    // A versioned reference names a remote action.
    if (action.includes('@') || action.startsWith('source:')) return 'other';
    const builtin =
      builtins.actions.has(action) ||
      builtins.actionPatterns.some((pattern) => pattern.test(action));
    return builtin ? 'other' : 'custom';
  }
  const type = trimmed(step.type);
  if (type !== '') {
    if (COMMAND_TYPES.includes(type)) return 'typedCommand';
    if (type === HARNESS_TYPE) return 'harness';
    return builtins.types.has(type) ? 'other' : 'custom';
  }
  if (OTHER_KEYS.some((key) => isSet(step[key]))) return 'other';
  return COMMAND_KEYS.some((key) => isSet(step[key]))
    ? 'inferredCommand'
    : 'other';
}

/**
 * Whether the provider of an agent step, or one of its fallback entries,
 * is a remote agent of the harnesses of the DAG. When inheritsHarness, a
 * step without its own provider or fallback takes those of the harness
 * block of the DAG, as a harness step does and an agent.run step does not.
 */
function reachesRemoteAgent(
  step: Record<string, unknown>,
  dag: Record<string, unknown>,
  inheritsHarness: boolean
): boolean {
  const own = [step.with, step.config].find(isPlainObject) ?? {};
  const inherited =
    inheritsHarness && isPlainObject(dag.harness) ? dag.harness : {};
  const definitions = isPlainObject(dag.harnesses) ? dag.harnesses : {};
  const fallback = 'fallback' in own ? own.fallback : inherited.fallback;
  const providers = [
    trimmed(own.provider) || trimmed(inherited.provider),
    ...(Array.isArray(fallback) ? fallback : []).map((entry) =>
      isPlainObject(entry) ? trimmed(entry.provider) : ''
    ),
  ];
  return providers.some((provider) => {
    const definition = provider === '' ? undefined : definitions[provider];
    return (
      isPlainObject(definition) &&
      REMOTE_TRANSPORTS.includes(textOf(definition.transport))
    );
  });
}

function isSet(value: unknown): boolean {
  return value !== undefined && value !== null;
}

function trimmed(value: unknown): string {
  return textOf(value).trim();
}

function setSandbox(key: StepKey, value: unknown): DagEditOp {
  return { kind: 'setStepField', step: key, path: [SANDBOX_KEY], value };
}

/**
 * Where a step runs, as a choice of the form: as the DAG says, without the
 * key; without a sandbox, by `false`; or in a sandbox of its own.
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
 * node of each entry that stays, with its comments. The last key that goes
 * leaves `true`, a sandbox with the defaults.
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
  if (sameValue(object[setting], value)) return null;
  if (value === undefined && Object.keys(object).every((k) => k === setting)) {
    return setSandbox(key, true);
  }
  return {
    kind: 'setStepField',
    step: key,
    path: [SANDBOX_KEY, setting],
    value,
  };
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
