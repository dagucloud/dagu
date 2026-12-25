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
  ActionCatalogEntry,
  DagDocModel,
  DagEditOp,
  JSONSchema,
  ValidationIssue,
} from '../../../contracts';
import { stepFieldMerged, stepFieldShared } from '../../../doc';
import { FieldIssues } from '../../FieldIssues';
import { issuesUnder } from '../../issues';
import { TextField } from '../../TextField';
import type { SectionProps } from '../../types';
import { SELECT_CLASS } from '../../widgets/ValueOrReference';
import { numberOrText } from '../flow/Timing';
import { SandboxNameField } from './SandboxNameField';
import {
  choiceEdit,
  DEFAULT_SANDBOX_IMAGE,
  nameEdit,
  ownerElsewhere,
  readStepSandbox,
  SANDBOX_KEY,
  sandboxName,
  sandboxRefusal,
  settingEdit,
  workflowSandboxes,
  type SandboxChoice,
  type StepSandbox,
  type WorkflowSandboxes,
} from './stepSandbox';
import { useServerSandboxes } from './useServerSandboxes';

/** The settings of the fold, which most steps leave at their defaults. */
const FOLDED = ['exclude', 'cpus', 'memory', 'disk'];
const SETTINGS = ['image', 'network', ...FOLDED];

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

/** The default of each setting, as the schema of the DAG gives it. */
function settingDefaults(schema: JSONSchema): Record<string, string> {
  const object = schema.definitions?.[SANDBOX_KEY]?.oneOf?.find(
    (variant) => variant.type === 'object'
  );
  return Object.fromEntries(
    Object.entries(object?.properties ?? {}).flatMap(([key, property]) => {
      const value = property.default;
      if (value === undefined) return [];
      return [[key, textList(value)?.join('\n') ?? shownText(value)]];
    })
  );
}

export interface SandboxSectionProps extends SectionProps {
  model: DagDocModel;
  catalog: ActionCatalogEntry[];
  schema: JSONSchema;
}

/**
 * Where a step runs (Spec 117, "UI and REST API"): on the host, in the
 * sandbox of the DAG, or in a sandbox of its own, with its name, image,
 * network, and, folded, its other settings. Each change is one edit of the
 * key `sandbox`. A step that cannot have a sandbox of its own says why. A
 * value that the form cannot show stays as written, and one that YAML
 * nodes share is edited in YAML.
 */
export function SandboxSection(props: SandboxSectionProps): ReactElement {
  const { step, model, catalog, readOnly, onEdit } = props;
  const workflow = useMemo(() => workflowSandboxes(model), [model]);
  const shared = useMemo(
    () =>
      stepFieldShared(model.text, step.key, [SANDBOX_KEY]) ||
      stepFieldMerged(model.text, step.key, [SANDBOX_KEY]),
    [model.text, step.key]
  );
  const locked = readOnly || shared;
  const parts: PartProps = {
    ...props,
    sandbox: readStepSandbox(step),
    workflow,
    locked,
    edit: (op) => {
      if (op && !locked) onEdit(op);
    },
  };
  const refusal = sandboxRefusal(step, catalog);

  return (
    <div className="space-y-3">
      {shared && (
        <p className="text-xs text-muted-foreground">
          <I18nText text="This sandbox shares YAML through an anchor, alias or merge key. Edit it in YAML." />
        </p>
      )}
      {refusal ? (
        <RefusedSandbox {...parts} refusal={refusal} />
      ) : (
        <OwnSandbox {...parts} />
      )}
    </div>
  );
}

interface PartProps extends SandboxSectionProps {
  sandbox: StepSandbox;
  workflow: WorkflowSandboxes;
  locked: boolean;
  edit(op: DagEditOp | null): void;
}

/**
 * A step of another action. Its key sandbox, other than false, is an
 * error that it can remove. Without the key, only the sandbox of the DAG
 * gives the field an issue: the step cannot run in it, and false runs it
 * on the host.
 */
function RefusedSandbox({
  step,
  refusal,
  sandbox,
  workflow,
  locked,
  edit,
  fieldIssues,
}: PartProps & { refusal: string }): ReactElement {
  const issues = issuesUnder(fieldIssues, SANDBOX_KEY);
  const removable = sandbox.form !== 'absent' && sandbox.form !== 'false';
  const toHost =
    sandbox.form === 'absent' && workflow.dag !== null && issues.length > 0;
  return (
    <div className="space-y-1" data-field-path={SANDBOX_KEY}>
      <p className="text-xs text-muted-foreground">
        <I18nText text={refusal} />
      </p>
      {removable && (
        <div className="flex items-center gap-2 text-xs">
          <span className="min-w-0 flex-1 truncate font-mono">
            {JSON.stringify(step.value[SANDBOX_KEY])}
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

/** A run or harness.run step: where it runs, and the sandbox of its own. */
function OwnSandbox(props: PartProps): ReactElement {
  const { step, sandbox, workflow, locked, edit, fieldIssues } = props;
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
  const options: { value: ShownChoice; label: string }[] = dag
    ? [
        {
          value: 'absent',
          label: dag.name
            ? ts("In the workflow's sandbox ({name})", { name: dag.name })
            : ts("In the workflow's sandbox"),
        },
        { value: 'own', label: ts('In another sandbox') },
        { value: 'false', label: ts('On the host') },
      ]
    : [
        // Without a sandbox of the DAG, false runs on the host as no key does.
        {
          value: choice === 'false' ? 'false' : 'absent',
          label: ts('On the host'),
        },
        { value: 'own', label: ts('In a sandbox') },
      ];
  if (choice === 'other') {
    options.push({ value: 'other', label: ts('Another value') });
  }
  const inSandbox = choice === 'own' || (choice === 'absent' && dag !== null);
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
          imagePlaceholder={serverImage ?? DEFAULT_SANDBOX_IMAGE}
        />
      )}
    </>
  );
}

/**
 * On a server whose host cannot run a sandbox, that a worker that can runs
 * the workflow (Spec 117, "Hosts").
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

/** The image, the network, and, folded, the other settings of a sandbox. */
function SandboxSettings({
  step,
  sandbox,
  schema,
  locked,
  edit,
  fieldIssues,
  candidates,
  named,
  imagePlaceholder,
}: PartProps & { named: boolean; imagePlaceholder: string }): ReactElement {
  const object = sandbox.form === 'object' ? sandbox.object : {};
  const defaults = useMemo(() => settingDefaults(schema), [schema]);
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
  const field = (
    setting: string,
    label: string,
    toValue: (draft: string) => unknown
  ) => (
    <div data-field-path={settingPath(setting)}>
      <TextField
        label={<I18nText text={label} />}
        value={shownText(object[setting])}
        placeholder={defaults[setting]}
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
      <NetworkField
        value={object.network}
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
          <div data-field-path={settingPath('exclude')}>
            <ListField
              label="Excluded folders"
              hint="Folders of the working directory that the sandbox keeps apart from the host, one per line."
              value={object.exclude}
              placeholder={defaults.exclude}
              locked={locked}
              issues={issuesOf('exclude')}
              separator={/\n/}
              onCommit={(list) =>
                set('exclude', list.length > 0 ? list : undefined)
              }
            />
          </div>
          <div className="grid grid-cols-3 gap-2">
            {field('cpus', 'CPUs', numberOrText)}
            {field('memory', 'Memory', trimmed)}
            {field('disk', 'Disk', trimmed)}
          </div>
        </div>
      </details>
    </>
  );
}

type NetworkChoice = 'internet' | 'list' | 'none' | 'other';

/**
 * The network of a sandbox: the Internet without the key, only the
 * destinations of a list, or none for an empty list. The choice of a list
 * writes nothing until the list has an entry.
 */
function NetworkField({
  value,
  locked,
  issues,
  onChange,
}: {
  value: unknown;
  locked: boolean;
  issues: ValidationIssue[];
  onChange(value: string[] | undefined): void;
}): ReactElement {
  const { ts } = useI18n();
  const entries = textList(value);
  const written: NetworkChoice =
    value === undefined
      ? 'internet'
      : entries === null
        ? 'other'
        : entries.length === 0
          ? 'none'
          : 'list';
  // The choice of a list before it has an entry, until the value changes.
  const [listing, setListing] = useState(false);
  const valueText = JSON.stringify(value);
  const [seenValue, setSeenValue] = useState(valueText);
  if (valueText !== seenValue) {
    setSeenValue(valueText);
    setListing(false);
  }
  const choice = listing ? 'list' : written;
  const options: { value: NetworkChoice; label: string }[] = [
    { value: 'internet', label: ts('The Internet') },
    { value: 'list', label: ts('Only these destinations') },
    { value: 'none', label: ts('No network') },
  ];
  if (written === 'other') {
    options.push({ value: 'other', label: ts('Another value') });
  }
  return (
    <div className="space-y-1" data-field-path={settingPath('network')}>
      <label className="block space-y-0.5 text-xs font-medium text-muted-foreground">
        <I18nText text="Network" />
        <select
          className={SELECT_CLASS}
          value={choice}
          disabled={locked}
          onChange={(event) => {
            const next = event.target.value as NetworkChoice;
            setListing(next === 'list' && written !== 'list');
            if (next === 'internet') onChange(undefined);
            else if (next === 'none') onChange([]);
          }}
        >
          {options.map((option) => (
            <option key={option.value} value={option.value}>
              {option.label}
            </option>
          ))}
        </select>
      </label>
      {written === 'other' && <WrittenValue value={value} />}
      {choice === 'list' ? (
        <ListField
          label="Destinations"
          hint="One per line, such as github.com, *.npmjs.org, or host.internal:5432."
          // A list chosen in place of another value starts empty.
          value={written === 'list' ? value : undefined}
          placeholder={'github.com\n*.npmjs.org'}
          locked={locked}
          issues={issues}
          separator={/[\s,]+/}
          // Clearing the entries of a list leaves no destination.
          onCommit={(list) => {
            if (list.length > 0 || written === 'list') onChange(list);
          }}
        />
      ) : (
        <FieldIssues issues={issues} />
      )}
    </div>
  );
}

/**
 * A list of texts, edited as one text that separator cuts into entries. A
 * value of another shape shows as it is written.
 */
function ListField({
  label,
  hint,
  value,
  placeholder,
  locked,
  issues,
  separator,
  onCommit,
}: {
  label: string;
  hint: string;
  value: unknown;
  placeholder?: string;
  locked: boolean;
  issues: ValidationIssue[];
  separator: RegExp;
  onCommit(list: string[]): void;
}): ReactElement {
  const entries = value === undefined ? [] : textList(value);
  if (entries === null) {
    return (
      <div className="space-y-0.5">
        <span className="block text-xs font-medium text-muted-foreground">
          <I18nText text={label} />
        </span>
        <WrittenValue value={value} />
        <FieldIssues issues={issues} />
      </div>
    );
  }
  return (
    <div className="space-y-0.5">
      <TextField
        label={<I18nText text={label} />}
        value={entries.join('\n')}
        multiline
        placeholder={placeholder}
        readOnly={locked}
        issues={issues}
        onCommit={(draft) =>
          onCommit(
            draft
              .split(separator)
              .map((item) => item.trim())
              .filter(Boolean)
          )
        }
      />
      <p className="text-xs text-muted-foreground">
        <I18nText text={hint} />
      </p>
    </div>
  );
}
