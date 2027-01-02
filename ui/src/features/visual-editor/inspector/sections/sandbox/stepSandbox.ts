// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { isSandboxName } from '@/pages/sandboxes/paths';
import type {
  ApiStep,
  DagDocModel,
  DagEditOp,
  JSONSchema,
  SandboxPlace,
  StepKey,
} from '../../../contracts';
import {
  dagFieldShared,
  dagValueMerged,
  sameNetworkEntry,
  stepFieldsInYaml,
  stepValueMerged,
  stepValuesMerged,
} from '../../../doc';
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
const NETWORK_KEY = 'network';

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

/**
 * Whether the agent.run step with key of the document text runs in a
 * sandbox: its own, or that of the DAG, which is its default.
 */
export function agentRunSandboxed(text: string, key: StepKey): boolean {
  const own = readStepSandbox(stepValueMerged(text, key) ?? {}).form;
  const form =
    own === 'absent' ? readStepSandbox(dagValueMerged(text) ?? {}).form : own;
  return form !== 'absent' && form !== 'false';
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
   * an object in its foreach body, which is at path from the step.
   */
  | { kind: 'step'; key: StepKey; label: string; path: (string | number)[] };

/** What the document of a DAG tells of its sandboxes. */
export interface WorkflowSandboxes {
  /** The sandbox of the DAG, null without one; name is '' when it has none. */
  dag: { name: string } | null;
  /**
   * The places that describe each name, the DAG first. As the server
   * compares them, a name is trimmed and can have a reference.
   */
  owners: ReadonlyMap<string, readonly SandboxOwner[]>;
  /** The literal names that the document describes or names, in order. */
  names: readonly string[];
}

/**
 * Reads the sandboxes of the DAG, whose plain value is dag, and of the
 * steps and handlers of model and their foreach bodies, with their merge
 * keys applied.
 */
export function workflowSandboxes(
  model: DagDocModel,
  dag: Record<string, unknown>
): WorkflowSandboxes {
  const owners = new Map<string, SandboxOwner[]>();
  const names = new Set<string>();
  const visit = (value: unknown, owner: SandboxOwner) => {
    const name = describedName(value);
    if (isSandboxName(name)) names.add(name);
    if (name !== '' && isPlainObject(value)) {
      owners.set(name, [...(owners.get(name) ?? []), owner]);
    }
  };
  const value = dag[SANDBOX_KEY];
  visit(value, { kind: 'dag' });
  forEachStepValue(model, (item, key, label, path) =>
    visit(item[SANDBOX_KEY], { kind: 'step', key, label, path })
  );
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

/**
 * The name of the sandbox that value, a value of the key sandbox,
 * describes or names, or '' for none, as the server compares names: that
 * of an object trimmed, also one with a reference, and the string form as
 * written.
 */
function describedName(value: unknown): string {
  return isPlainObject(value) ? textOf(value.name).trim() : textOf(value);
}

/**
 * Calls visit with the plain value of each step and handler of model, with
 * its merge keys applied, and of each step of their foreach bodies at any
 * depth, with the key of the step or handler, a label, and the path of the
 * value from there.
 */
function forEachStepValue(
  model: DagDocModel,
  visit: (
    value: Record<string, unknown>,
    key: StepKey,
    label: string,
    path: (string | number)[]
  ) => void
): void {
  const merged = stepValuesMerged(model.sanitizedText ?? model.text);
  // An alias can put a step in its own foreach body.
  const walking = new Set<Record<string, unknown>>();
  for (const step of [...model.steps, ...model.handlers]) {
    const walk = (
      item: Record<string, unknown>,
      label: string,
      path: (string | number)[]
    ) => {
      if (walking.has(item)) return;
      walking.add(item);
      visit(item, step.key, label, path);
      const body = isPlainObject(item.foreach) ? item.foreach.steps : null;
      (Array.isArray(body) ? body : []).forEach((entry: unknown, i) => {
        if (isPlainObject(entry)) {
          walk(entry, stepLabel(entry) ?? label, [
            ...path,
            'foreach',
            'steps',
            i,
          ]);
        }
      });
      walking.delete(item);
    };
    // merged lacks a step that gives no map, such as a shorthand step.
    walk(
      merged.get(step.key) ?? step.value,
      step.explicitName ?? step.id ?? step.key,
      []
    );
  }
}

/**
 * Whether a step of model without the key sandbox runs a custom action or
 * step type, whose template can set the sandbox of that step (Spec 117,
 * "The Field sandbox").
 */
function expandsTemplate(model: DagDocModel, builtins: BuiltinNames): boolean {
  let found = false;
  forEachStepValue(model, (item) => {
    found ||=
      readStepSandbox(item).form === 'absent' &&
      whatStepRuns(item, builtins) === 'custom';
  });
  return found;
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
 * nothing changes. A literal name that another place of the document
 * describes is written in the string form, which takes the settings of
 * that place and holds no reference. Any other name goes in the object,
 * and '' removes it, for a sandbox of the run.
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
  if (isSandboxName(name) && ownerElsewhere(workflow, name, key)) {
    return setSandbox(key, name);
  }
  return sandbox.form === 'object'
    ? settingEdit(key, sandbox, 'name', name)
    : setSandbox(key, { name });
}

/** The places that describe the sandbox of a step, with their lists. */
export interface NetworkPlace {
  place: SandboxPlace;
  /** The key network as written; undefined where the sandbox has none. */
  network: readonly string[] | undefined;
}

/**
 * Where the entries of the key network of the sandbox of a step are
 * written (Spec 117, "Which Sandbox a Step Uses"):
 *
 * - places: each place that describes the sandbox. A named sandbox has as
 *   many as the document describes it, which must stay equal.
 * - shared: a place shares YAML through an anchor, alias or merge key.
 * - unreadable: a place writes network in a form other than a list of
 *   texts.
 * - action: the custom action of the step decides its sandbox.
 * - template: the sandbox is named, and a template of actions or
 *   step_types, which the document can leave to a base config, can
 *   describe the name too.
 * - elsewhere: the document does not describe the sandbox of the step.
 */
export type NetworkPlaces =
  | { kind: 'places'; places: NetworkPlace[] }
  | { kind: 'shared' | 'unreadable' | 'action' | 'template' | 'elsewhere' };

const ELSEWHERE: NetworkPlaces = { kind: 'elsewhere' };
const DAG_PLACE: SandboxPlace = { kind: 'dag' };

/**
 * Reads where the step with key, of the document of model, has the
 * entries of the network of its sandbox. builtins and serverStep tell, as
 * for `sandboxFit`, whether a step without the key sandbox takes that of
 * the DAG, and builtins which steps expand a template.
 */
export function networkPlaces(
  model: DagDocModel,
  key: StepKey,
  builtins: BuiltinNames,
  serverStep: ApiStep | undefined
): NetworkPlaces {
  const text = model.sanitizedText ?? model.text;
  const dag = dagValueMerged(text) ?? {};
  const step = stepValueMerged(text, key);
  if (!step) return ELSEWHERE;
  // The value of the key sandbox that the step takes, and where it is.
  let value: unknown;
  let holder: SandboxPlace = DAG_PLACE;
  switch (readStepSandbox(step).form) {
    case 'object':
    case 'true':
    case 'name':
      value = step[SANDBOX_KEY];
      holder = { kind: 'step', key, path: [] };
      break;
    case 'absent': {
      const fit = sandboxFit(step, dag, builtins, serverStep).kind;
      if (fit === 'unknown') return { kind: 'action' };
      if (fit !== 'refused') value = dag[SANDBOX_KEY];
      break;
    }
  }
  const name = describedName(value);
  let places: SandboxPlace[] = [];
  if (name !== '') {
    if (expandsTemplate(model, builtins)) return { kind: 'template' };
    places = (workflowSandboxes(model, dag).owners.get(name) ?? []).map(
      placeOf
    );
  } else if (value === true || isPlainObject(value)) {
    places = [holder];
  }
  if (places.length === 0) return ELSEWHERE;
  const read: NetworkPlace[] = [];
  for (const place of places) {
    if (sharedAt(text, place)) return { kind: 'shared' };
    const sandbox = sandboxAt(text, dag, place);
    const network = isPlainObject(sandbox) ? sandbox.network : undefined;
    if (network !== undefined && textList(network) === null) {
      return { kind: 'unreadable' };
    }
    read.push({ place, network: textList(network) ?? undefined });
  }
  return { kind: 'places', places: read };
}

/** Whether each place writes an entry equal to entry. */
export function entryWritten(
  places: readonly NetworkPlace[],
  entry: string
): boolean {
  return places.every(
    ({ network }) =>
      network?.some((item) => sameNetworkEntry(item, entry)) ?? false
  );
}

/** The edit that adds entry to the network of the sandbox at places. */
export function allowEdit(
  places: readonly NetworkPlace[],
  entry: string
): DagEditOp {
  return {
    kind: 'addSandboxNetworkEntry',
    places: places.map(({ place }) => place),
    entry,
  };
}

function placeOf(owner: SandboxOwner): SandboxPlace {
  return owner.kind === 'dag'
    ? DAG_PLACE
    : { kind: 'step', key: owner.key, path: owner.path };
}

function sharedAt(text: string, place: SandboxPlace): boolean {
  const path = [SANDBOX_KEY, NETWORK_KEY];
  return place.kind === 'dag'
    ? dagFieldShared(text, path)
    : (stepFieldsInYaml(text, place.key, [[...place.path, ...path]])[0]
        ?.shared ?? false);
}

/** The value of the key sandbox at place, with the merge keys applied. */
function sandboxAt(
  text: string,
  dag: Record<string, unknown>,
  place: SandboxPlace
): unknown {
  if (place.kind === 'dag') return dag[SANDBOX_KEY];
  let value: unknown = stepValueMerged(text, place.key);
  for (const part of place.path) {
    value =
      isPlainObject(value) || Array.isArray(value)
        ? (value as Record<string | number, unknown>)[part]
        : undefined;
  }
  return isPlainObject(value) ? value[SANDBOX_KEY] : undefined;
}

function textList(value: unknown): string[] | null {
  return Array.isArray(value) &&
    value.every((item): item is string => typeof item === 'string')
    ? value
    : null;
}
