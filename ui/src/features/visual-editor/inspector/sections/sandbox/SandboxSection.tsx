// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useMemo, useState, type ReactElement } from 'react';
import { Button } from '@/components/ui/button';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nText } from '@/i18n/I18nText';
import { useHostSupported } from '@/pages/sandboxes/access';
import { isSandboxName } from '@/pages/sandboxes/paths';
import type {
  ApiStep,
  DagDocModel,
  DagEditOp,
  JSONSchema,
  ValidationIssue,
} from '../../../contracts';
import {
  dagValueMerged,
  stepFieldsInYaml,
  stepValueMerged,
} from '../../../doc';
import { FieldIssues } from '../../FieldIssues';
import { issuesUnder } from '../../issues';
import { TextField } from '../../TextField';
import type { SectionProps } from '../../types';
import { SELECT_CLASS } from '../../widgets/ValueOrReference';
import { numberOrText } from '../flow/Timing';
import { SandboxNameField } from './SandboxNameField';
import {
  choiceEdit,
  nameEdit,
  ownerElsewhere,
  readBuiltinNames,
  readStepSandbox,
  SANDBOX_KEY,
  sandboxFit,
  sandboxName,
  settingEdit,
  workflowSandboxes,
  type SandboxChoice,
  type SandboxFit,
  type StepSandbox,
  type WorkflowSandboxes,
} from './stepSandbox';
import { useServerSandboxes } from './useServerSandboxes';

/** The settings of the fold, which most steps leave at their defaults. */
const FOLDED = ['exclude', 'cpus', 'memory', 'disk'];
const SETTINGS = ['image', 'setup', 'network', ...FOLDED];

/**
 * The excluded folders of a sandbox on macOS without the key exclude, from
 * which a list starts. On Linux there are none (Spec 117, "The Field
 * sandbox").
 */
const MACOS_EXCLUDE = ['node_modules', '.venv'];

/** The choice that the form shows: one that it offers, or another value. */
type ShownChoice = SandboxChoice | 'other';

function shownChoice(sandbox: StepSandbox): ShownChoice {
  switch (sandbox.form) {
    case 'absent':
    case 'false':
    case 'other':
      return sandbox.form;
    default:
      return 'own';
  }
}

/** The text of a value in a text field; one of another type shows as JSON. */
function shownText(value: unknown): string {
  if (value === undefined || value === null) return '';
  if (typeof value === 'string') return value;
  return typeof value === 'number' || typeof value === 'boolean'
    ? String(value)
    : JSON.stringify(value);
}

/** The entries of a list of texts, or null for a value of another shape. */
function textList(value: unknown): string[] | null {
  return Array.isArray(value) &&
    value.every((item): item is string => typeof item === 'string')
    ? value
    : null;
}

function settingPath(setting: string): string {
  return `${SANDBOX_KEY}.${setting}`;
}

/**
 * The issues of the key sandbox that no field of the form shows: those of
 * the key itself, and those of its settings other than `shown`.
 */
function otherIssues(
  fieldIssues: Record<string, ValidationIssue[]>,
  shown: string[]
): ValidationIssue[] {
  const owned = new Set(
    shown.flatMap((setting) => issuesUnder(fieldIssues, settingPath(setting)))
  );
  return issuesUnder(fieldIssues, SANDBOX_KEY).filter(
    (issue) => !owned.has(issue)
  );
}

export interface SandboxSectionProps extends SectionProps {
  model: DagDocModel;
  schema: JSONSchema;
  /** The step as the server last built the DAG, with its base configs. */
  serverStep?: ApiStep;
}

/**
 * Where a step runs (Spec 117, "UI and REST API"): on the host, in the
 * sandbox of the DAG, or in a sandbox of its own, with its name, image,
 * setup, network, and, folded, its other settings. It reads the step and the DAG
 * as the loader does, with their merge keys applied. Each change is one
 * edit of the key `sandbox`. A step that cannot have a sandbox says why. A
 * value that the form cannot show stays as written, and one that YAML
 * nodes share is edited in YAML.
 */
export function SandboxSection(props: SandboxSectionProps): ReactElement {
  const { step, model, schema, readOnly, onEdit } = props;
  const text = model.sanitizedText ?? model.text;
  const dag = useMemo(() => dagValueMerged(text) ?? {}, [text]);
  const value = useMemo(
    () => stepValueMerged(text, step.key) ?? step.value,
    [text, step.key, step.value]
  );
  const workflow = useMemo(() => workflowSandboxes(model, dag), [model, dag]);
  const builtins = useMemo(() => readBuiltinNames(schema), [schema]);
  const shared = useMemo(
    () =>
      stepFieldsInYaml(text, step.key, [[SANDBOX_KEY]]).some(
        (field) => field.shared || field.merged
      ),
    [text, step.key]
  );
  const locked = readOnly || shared;
  const parts: PartProps = {
    ...props,
    written: value[SANDBOX_KEY],
    sandbox: readStepSandbox(value),
    workflow,
    locked,
    edit: (op) => {
      if (op && !locked) onEdit(op);
    },
  };
  const fit = sandboxFit(value, dag, builtins, props.serverStep);

  return (
    <div className="space-y-3">
      {shared && (
        <p className="text-xs text-muted-foreground">
          <I18nText text="This sandbox shares YAML through an anchor, alias or merge key. Edit it in YAML." />
        </p>
      )}
      {fit.kind === 'refused' ? (
        <RefusedSandbox {...parts} reason={fit.reason} />
      ) : (
        <OwnSandbox {...parts} fit={fit.kind} />
      )}
    </div>
  );
}

interface PartProps extends SandboxSectionProps {
  /** The value of the key sandbox, with the merge keys of the step applied. */
  written: unknown;
  sandbox: StepSandbox;
  workflow: WorkflowSandboxes;
  locked: boolean;
  edit(op: DagEditOp | null): void;
}

/**
 * A step that cannot have a sandbox. Its key sandbox, other than false, is
 * an error that it can remove. Without the key, the sandbox of the DAG
 * gives the field an issue only where it is the default of the step, which
 * then runs on the host with false.
 */
function RefusedSandbox({
  step,
  reason,
  written,
  sandbox,
  workflow,
  locked,
  edit,
  fieldIssues,
}: PartProps & { reason: string }): ReactElement {
  const issues = issuesUnder(fieldIssues, SANDBOX_KEY);
  const removable = sandbox.form !== 'absent' && sandbox.form !== 'false';
  const toHost =
    sandbox.form === 'absent' && workflow.dag !== null && issues.length > 0;
  return (
    <div className="space-y-1" data-field-path={SANDBOX_KEY}>
      <p className="text-xs text-muted-foreground">
        <I18nText text={reason} />
      </p>
      {removable && (
        <div className="flex items-center gap-2 text-xs">
          <span className="min-w-0 flex-1 truncate font-mono">
            {JSON.stringify(written)}
          </span>
          {!locked && (
            <Button
              type="button"
              size="xs"
              onClick={() => edit(choiceEdit(step.key, 'absent'))}
            >
              <I18nText text="Remove the sandbox" />
            </Button>
          )}
        </div>
      )}
      {toHost && !locked && (
        <Button
          type="button"
          size="xs"
          onClick={() => edit(choiceEdit(step.key, 'false'))}
        >
          <I18nText text="Run on the host" />
        </Button>
      )}
      <FieldIssues issues={issues} />
    </div>
  );
}

/**
 * A step that can have a sandbox: where it runs, and the sandbox of its
 * own. Without the key, the form names the sandbox of the DAG only where
 * the step fits, not where its custom action or the server has yet to say.
 */
function OwnSandbox(
  props: PartProps & { fit: Exclude<SandboxFit['kind'], 'refused'> }
): ReactElement {
  const { step, sandbox, workflow, locked, edit, fieldIssues, fit } = props;
  const { ts } = useI18n();
  const [listOpen, setListOpen] = useState(false);
  const name = sandboxName(sandbox);
  const describes = sandbox.form === 'true' || sandbox.form === 'object';
  // A named sandbox of the server gives the placeholder of the image.
  const server = useServerSandboxes(
    listOpen || (sandbox.form === 'object' && isSandboxName(name))
  );
  const choice = shownChoice(sandbox);
  const dag = workflow.dag;
  let options: { value: ShownChoice; label: string }[];
  if (fit === 'unknown') {
    options = [
      { value: 'absent', label: ts('As its action decides') },
      { value: 'own', label: ts('In a sandbox') },
      { value: 'false', label: ts('Without a sandbox') },
    ];
  } else if (dag) {
    options = [
      {
        value: 'absent',
        label:
          fit === 'unchecked'
            ? ts('As the workflow decides')
            : dag.name
              ? ts("In the workflow's sandbox ({name})", { name: dag.name })
              : ts("In the workflow's sandbox"),
      },
      // An unnamed object equal to that of the DAG shares its sandbox.
      { value: 'own', label: ts('In a sandbox that the step describes') },
      { value: 'false', label: ts('On the host') },
    ];
  } else {
    options = [
      // Without a sandbox of the DAG, false runs on the host as no key does.
      {
        value: choice === 'false' ? 'false' : 'absent',
        label: ts('On the host'),
      },
      { value: 'own', label: ts('In a sandbox') },
    ];
  }
  if (choice === 'other') {
    options.push({ value: 'other', label: ts('Another value') });
  }
  const inSandbox =
    choice === 'own' || (choice === 'absent' && fit === 'fits' && dag !== null);
  const shown = [
    ...(choice === 'own' ? ['name'] : []),
    ...(describes ? SETTINGS : []),
  ];
  const owner =
    sandbox.form === 'name' ? ownerElsewhere(workflow, name, step.key) : null;
  const serverImage =
    server.state === 'ready'
      ? server.sandboxes.find((item) => item.name === name)?.image
      : undefined;

  return (
    <>
      <div className="space-y-0.5" data-field-path={SANDBOX_KEY}>
        <select
          aria-label={ts('Where it runs')}
          className={SELECT_CLASS}
          value={choice}
          disabled={locked}
          onChange={(event) => {
            const next = event.target.value as ShownChoice;
            if (next !== 'other') edit(choiceEdit(step.key, next));
          }}
        >
          {options.map((option) => (
            <option key={option.value} value={option.value}>
              {option.label}
            </option>
          ))}
        </select>
        <p className="text-xs text-muted-foreground">
          <I18nText text="A sandbox is a Linux environment that sees only the working directory of the step." />
        </p>
        {inSandbox && <HostNote />}
        {sandbox.form === 'other' && <WrittenValue value={sandbox.value} />}
        <FieldIssues issues={otherIssues(fieldIssues, shown)} />
      </div>
      {choice === 'own' && (
        <SandboxNameField
          name={name}
          workflow={workflow}
          describedBy={(picked) => ownerElsewhere(workflow, picked, step.key)}
          server={server}
          locked={locked}
          issues={issuesUnder(fieldIssues, settingPath('name'))}
          onOpen={setListOpen}
          onPick={(picked) =>
            edit(nameEdit(step.key, sandbox, picked, workflow))
          }
        />
      )}
      {owner && (
        <p className="text-xs text-muted-foreground">
          {owner.kind === 'dag' ? (
            <I18nText
              text="The workflow describes {name} and its settings."
              values={{ name }}
            />
          ) : (
            <I18nText
              text="The step {step} describes {name} and its settings."
              values={{ name, step: owner.label }}
            />
          )}
        </p>
      )}
      {describes && (
        <SandboxSettings
          {...props}
          named={name !== ''}
          imagePlaceholder={
            serverImage ?? ts('The default of the host that runs the step')
          }
        />
      )}
    </>
  );
}

/**
 * On the server of this page, where its host cannot run a sandbox, that a
 * worker that can runs the workflow (Spec 117, "Hosts"). A remote node
 * would have to start a probe to tell, so it gets no note.
 */
function HostNote(): ReactElement | null {
  const remoteNode = useRemoteNode();
  const supported = useHostSupported(remoteNode, '');
  return supported === false ? (
    <p className="text-xs text-warning">
      <I18nText text="This server cannot run a sandbox, so a worker that can must run this workflow." />
    </p>
  ) : null;
}

/** A value that the form does not edit, as it is written. */
function WrittenValue({ value }: { value: unknown }): ReactElement {
  return (
    <p className="text-xs text-muted-foreground">
      <span className="font-mono">{JSON.stringify(value)}</span>{' '}
      <I18nText text="Edit this field in YAML" />
    </p>
  );
}

/**
 * The image, the setup, the network, and, folded, the other settings of a
 * sandbox.
 */
function SandboxSettings({
  step,
  sandbox,
  locked,
  edit,
  fieldIssues,
  candidates,
  named,
  imagePlaceholder,
}: PartProps & { named: boolean; imagePlaceholder: string }): ReactElement {
  const { ts } = useI18n();
  const object = sandbox.form === 'object' ? sandbox.object : {};
  const set = (setting: string, value: unknown) =>
    edit(settingEdit(step.key, sandbox, setting, value));
  const issuesOf = (setting: string) =>
    issuesUnder(fieldIssues, settingPath(setting));
  const filled = FOLDED.some(
    (setting) => object[setting] !== undefined || issuesOf(setting).length > 0
  );
  // A value that appears opens the fold; one that goes keeps it open.
  const [open, setOpen] = useState(filled);
  const [seenFilled, setSeenFilled] = useState(filled);
  if (filled !== seenFilled) {
    setSeenFilled(filled);
    if (filled) setOpen(true);
  }
  const trimmed = (draft: string) => draft.trim() || undefined;
  // A size that the step leaves out is the one that a named sandbox has,
  // and the default of its host for a new sandbox.
  const sizeField = (
    setting: string,
    label: string,
    toValue: (draft: string) => unknown
  ) => (
    <div data-field-path={settingPath(setting)}>
      <TextField
        label={<I18nText text={label} />}
        value={shownText(object[setting])}
        placeholder={named ? ts('Unchanged') : ts('Host default')}
        readOnly={locked}
        issues={issuesOf(setting)}
        onCommit={(draft) => set(setting, toValue(draft))}
      />
    </div>
  );

  return (
    <>
      <div data-field-path={settingPath('image')}>
        <TextField
          label={<I18nText text="Image" />}
          value={shownText(object.image)}
          placeholder={imagePlaceholder}
          readOnly={locked}
          issues={issuesOf('image')}
          candidates={candidates}
          onCommit={(draft) => set('image', trimmed(draft))}
        />
        {named && (
          <p className="text-xs text-muted-foreground">
            <I18nText text="A named sandbox keeps the image that it was made from." />
          </p>
        )}
      </div>
      <div data-field-path={settingPath('setup')}>
        <TextField
          label={<I18nText text="Setup script" />}
          value={shownText(object.setup)}
          placeholder={'apt-get update\napt-get install -y ripgrep'}
          multiline
          readOnly={locked}
          issues={issuesOf('setup')}
          // The sandbox runs each distinct text once, so it stays as typed.
          onCommit={(draft) => set('setup', draft.trim() ? draft : undefined)}
        />
        <p className="text-xs text-muted-foreground">
          <I18nText text="Installs tools as root before the first step that needs them: once in a named sandbox, and in each run in a sandbox without a name. It sees no file of the host, so install the packages of a project in a step." />
        </p>
      </div>
      <ListChoiceField
        setting="network"
        label="Network"
        options={{
          absent: ts('The Internet'),
          list: ts('Only these destinations'),
          empty: ts('No network'),
        }}
        value={object.network}
        // A list is a restriction from the moment it is chosen.
        start={[]}
        cleared={[]}
        listLabel="Destinations"
        hint="One per line, such as github.com, *.npmjs.org, or host.internal:5432."
        placeholder={'github.com\n*.npmjs.org'}
        separator={/[\s,]+/}
        locked={locked}
        issues={issuesOf('network')}
        onChange={(value) => set('network', value)}
      />
      <details
        className="rounded border border-border"
        open={open}
        onToggle={(event) => setOpen(event.currentTarget.open)}
      >
        <summary className="cursor-pointer select-none px-2 py-1 text-xs font-medium text-foreground">
          <I18nText text="More settings" />
        </summary>
        <div className="space-y-2 px-2 pb-2">
          <ListChoiceField
            setting="exclude"
            label="Excluded folders"
            options={{
              absent: ts(
                'The default of the host (macOS: {folders}; Linux: none)',
                { folders: MACOS_EXCLUDE.join(', ') }
              ),
              list: ts('These folders'),
              empty: ts('None'),
            }}
            value={object.exclude}
            start={MACOS_EXCLUDE}
            // A list without entries leaves the default, not every folder
            // shared.
            cleared={undefined}
            emptyNote="The sandbox shares every folder of the working directory with the host."
            listLabel="Folders"
            hint="Folders that the sandbox keeps apart from the host, one per line: a name, such as node_modules, for each folder of that name in the working directory, or a path, such as ./build, for that folder only."
            separator={/\n/}
            locked={locked}
            issues={issuesOf('exclude')}
            onChange={(value) => set('exclude', value)}
          />
          <div className="space-y-0.5">
            <div className="grid grid-cols-3 gap-2">
              {sizeField('cpus', 'CPUs', numberOrText)}
              {sizeField('memory', 'Memory', trimmed)}
              {sizeField('disk', 'Disk', trimmed)}
            </div>
            <p className="text-xs text-muted-foreground">
              {named ? (
                <I18nText text="An empty size keeps the one that the sandbox has. A new sandbox gets the default of the host that runs the step." />
              ) : (
                <I18nText text="An empty size is the default of the host that runs the step." />
              )}
            </p>
          </div>
        </div>
      </details>
    </>
  );
}

/** How a list setting is written: absent, with entries, empty, or other. */
type ListChoice = 'absent' | 'list' | 'empty' | 'other';

interface ListChoiceFieldProps {
  setting: string;
  label: string;
  /** The labels of the choices, translated. */
  options: Record<Exclude<ListChoice, 'other'>, string>;
  value: unknown;
  /** What the choice of a list writes. */
  start: string[];
  /** What the list writes when its last entry goes. */
  cleared: string[] | undefined;
  /** A line under the choice of an empty list. */
  emptyNote?: string;
  listLabel: string;
  hint: string;
  placeholder?: string;
  /** What cuts the text of the list into entries. */
  separator: RegExp;
  locked: boolean;
  issues: ValidationIssue[];
  onChange(value: string[] | undefined): void;
}

/**
 * A list setting of a sandbox as a choice: its default without the key,
 * only the entries of a list, or none for an empty list. The entries are
 * edited as one text. A value of another shape shows as it is written.
 */
function ListChoiceField({
  setting,
  label,
  options,
  value,
  start,
  cleared,
  emptyNote,
  listLabel,
  hint,
  placeholder,
  separator,
  locked,
  issues,
  onChange,
}: ListChoiceFieldProps): ReactElement {
  const { ts } = useI18n();
  const entries = textList(value);
  const written: ListChoice =
    value === undefined
      ? 'absent'
      : entries === null
        ? 'other'
        : entries.length === 0
          ? 'empty'
          : 'list';
  // A list that is chosen without entries is written empty, as none.
  const [listing, setListing] = useState(false);
  const choice = listing && written === 'empty' ? 'list' : written;
  const shownOptions: { value: ListChoice; label: string }[] = [
    { value: 'absent', label: options.absent },
    { value: 'list', label: options.list },
    { value: 'empty', label: options.empty },
  ];
  if (written === 'other') {
    shownOptions.push({ value: 'other', label: ts('Another value') });
  }
  return (
    <div className="space-y-1" data-field-path={settingPath(setting)}>
      <label className="block space-y-0.5 text-xs font-medium text-muted-foreground">
        <I18nText text={label} />
        <select
          className={SELECT_CLASS}
          value={choice}
          disabled={locked}
          onChange={(event) => {
            const next = event.target.value as ListChoice;
            setListing(next === 'list');
            if (next === 'absent') onChange(undefined);
            else if (next === 'empty') onChange([]);
            else if (next === 'list' && written !== 'list') onChange(start);
          }}
        >
          {shownOptions.map((option) => (
            <option key={option.value} value={option.value}>
              {option.label}
            </option>
          ))}
        </select>
      </label>
      {written === 'other' && <WrittenValue value={value} />}
      {choice === 'empty' && emptyNote && (
        <p className="text-xs text-muted-foreground">
          <I18nText text={emptyNote} />
        </p>
      )}
      {choice === 'list' ? (
        <div className="space-y-0.5">
          <TextField
            label={<I18nText text={listLabel} />}
            value={(entries ?? []).join('\n')}
            multiline
            placeholder={placeholder}
            readOnly={locked}
            issues={issues}
            onCommit={(draft) => {
              const list = draft
                .split(separator)
                .map((item) => item.trim())
                .filter(Boolean);
              onChange(list.length > 0 ? list : cleared);
            }}
          />
          <p className="text-xs text-muted-foreground">
            <I18nText text={hint} />
          </p>
        </div>
      ) : (
        <FieldIssues issues={issues} />
      )}
    </div>
  );
}
