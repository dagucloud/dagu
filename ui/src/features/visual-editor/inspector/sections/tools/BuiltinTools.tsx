// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { Plus, X } from 'lucide-react';
import { useId, useState, type ReactElement } from 'react';
import { Button } from '@/components/ui/button';
import { Checkbox } from '@/components/ui/checkbox';
import { Input } from '@/components/ui/input';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nText } from '@/i18n/I18nText';
import type { ValidationIssue } from '../../../contracts';
import {
  isCommandPattern,
  providerBuiltinTools,
  type BuiltinToolName,
} from '../../../tools/builtin';
import { KindBadge } from '../../../tools/KindBadge';
import { FieldIssues } from '../../FieldIssues';
import { isPlainObject } from '../../paramsForm';
import type { FieldChange } from '../../types';

/** The key of `with` that holds the tool map of an agent step. */
export const TOOLS_PROPERTY = 'tools';

const BUILTIN_PATH = `with.${TOOLS_PROPERTY}.builtin`;
const SHELL_PATH = `${BUILTIN_PATH}.shell`;

const SHELL_KEYS = [TOOLS_PROPERTY, 'builtin', 'shell'];

type FlagTool = Exclude<BuiltinToolName, 'shell'>;
type PatternList = 'allow' | 'deny';

/** What each built-in tool lets the agent do, as a key of the translations. */
const DESCRIPTIONS: Record<BuiltinToolName, string> = {
  read: 'Read files of the workspace.',
  write: 'Write files of the workspace.',
  edit: 'Replace one exact text in a file.',
  search: 'Search files by content and by name.',
  shell: 'Run the shell commands that the patterns allow.',
};

const LISTS: {
  list: PatternList;
  title: string;
  input: string;
  add: string;
}[] = [
  {
    list: 'allow',
    title: 'Allowed commands',
    input: 'New allowed command',
    add: 'Add allowed command',
  },
  {
    list: 'deny',
    title: 'Denied commands',
    input: 'New denied command',
    add: 'Add denied command',
  },
];

export interface BuiltinToolsProps {
  /** The step's `with`. */
  value: unknown;
  /**
   * Whether `tools`, or a node over or under it, is a YAML anchor or
   * alias, or a merge key gives it: only the YAML editor edits it.
   */
  shared: boolean;
  readOnly: boolean;
  fieldIssues: Record<string, ValidationIssue[]>;
  /** Writes changes of the step's `with` as one edit. */
  edit(changes: FieldChange[]): void;
}

function isUnder(field: string, path: string): boolean {
  return (
    field === path ||
    field.startsWith(`${path}.`) ||
    field.startsWith(`${path}[`)
  );
}

/** The issues at or under path, but not those under one of inner. */
function issuesAt(
  fieldIssues: Record<string, ValidationIssue[]>,
  path: string,
  inner: string[] = []
): ValidationIssue[] {
  return Object.entries(fieldIssues).flatMap(([field, issues]) =>
    isUnder(field, path) && !inner.some((other) => isUnder(field, other))
      ? issues
      : []
  );
}

/**
 * The items of a pattern list, or null for a value that is no list of
 * text. Only an absent list is empty: the loader rejects `null`.
 */
function patternsOf(value: unknown): string[] | null {
  if (value === undefined) return [];
  return Array.isArray(value) && value.every((item) => typeof item === 'string')
    ? value
    : null;
}

function YamlOnly(): ReactElement {
  return (
    <p className="text-xs text-muted-foreground">
      <I18nText text="Edit this in YAML" />
    </p>
  );
}

/** A check box that selects a tool whose value is `true`. */
function FlagLine({
  name,
  value,
  readOnly,
  issues,
  onSet,
}: {
  name: FlagTool;
  value: unknown;
  readOnly: boolean;
  issues: ValidationIssue[];
  onSet(on: boolean): void;
}): ReactElement {
  const nameId = useId();
  const editable = value === undefined || value === true;
  return (
    <li data-field-path={`${BUILTIN_PATH}.${name}`}>
      <div className="flex items-center gap-2">
        {editable && (
          <Checkbox
            checked={value === true}
            disabled={readOnly}
            aria-labelledby={nameId}
            onCheckedChange={(checked) => onSet(checked === true)}
          />
        )}
        <span id={nameId} className="font-mono text-xs text-foreground">
          {name}
        </span>
        <span className="min-w-0 flex-1 truncate text-xs text-muted-foreground">
          <I18nText text={DESCRIPTIONS[name]} />
        </span>
      </div>
      {!editable && <YamlOnly />}
      <FieldIssues issues={issues} />
    </li>
  );
}

/** The patterns of one list of `shell`, each removable, and a row that adds one. */
function Patterns({
  list,
  title,
  inputLabel,
  addLabel,
  patterns,
  readOnly,
  issues,
  addBlocked,
  removeBlocked,
  onAdd,
  onRemove,
}: {
  list: PatternList;
  title: string;
  inputLabel: string;
  addLabel: string;
  patterns: string[];
  readOnly: boolean;
  issues: ValidationIssue[];
  /** Why no pattern can be added now, as a key of the translations. */
  addBlocked?: string;
  /** Why the last pattern cannot be removed now, as a key of the translations. */
  removeBlocked?: string;
  onAdd(pattern: string): void;
  onRemove(index: number): void;
}): ReactElement {
  const { ts } = useI18n();
  const [draft, setDraft] = useState('');
  const pattern = draft.trim();
  const canAdd =
    !addBlocked && isCommandPattern(pattern) && !patterns.includes(pattern);
  const lastLocked = removeBlocked !== undefined && patterns.length === 1;
  const add = () => {
    if (!canAdd) return;
    onAdd(pattern);
    setDraft('');
  };
  return (
    <div className="space-y-0.5" data-field-path={`${SHELL_PATH}.${list}`}>
      <div className="text-xs text-muted-foreground">
        <I18nText text={title} />
      </div>
      {patterns.length > 0 && (
        <ul className="space-y-0.5">
          {patterns.map((item, index) => (
            <li
              key={`${index}:${item}`}
              className="flex items-center gap-1"
              data-field-path={`${SHELL_PATH}.${list}[${index}]`}
            >
              <span className="min-w-0 flex-1 whitespace-pre-wrap break-all rounded bg-muted px-2 py-0.5 font-mono text-xs">
                {item}
              </span>
              {!readOnly && (
                <Button
                  type="button"
                  variant="ghost"
                  size="icon-sm"
                  aria-label={ts('Remove {key}', { key: item })}
                  disabled={lastLocked}
                  onClick={() => onRemove(index)}
                >
                  <X />
                </Button>
              )}
            </li>
          ))}
        </ul>
      )}
      {!readOnly && (
        <div className="flex items-center gap-1">
          <Input
            className="h-7 flex-1 px-2 font-mono text-xs"
            aria-label={ts(inputLabel)}
            value={draft}
            onChange={(event) => setDraft(event.target.value)}
            onKeyDown={(event) => {
              if (event.key === 'Enter') {
                event.preventDefault();
                add();
              }
            }}
          />
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            aria-label={ts(addLabel)}
            disabled={!canAdd}
            onClick={add}
          >
            <Plus />
          </Button>
        </div>
      )}
      {!readOnly && lastLocked && (
        <p className="text-xs text-muted-foreground">
          <I18nText text={removeBlocked} />
        </p>
      )}
      {!readOnly && addBlocked && (
        <p className="text-xs text-muted-foreground">
          <I18nText text={addBlocked} />
        </p>
      )}
      {pattern === '*' && (
        <p className="text-xs text-warning">
          <I18nText text="* matches every command. Write a command prefix." />
        </p>
      )}
      <FieldIssues issues={issues} />
    </div>
  );
}

/** The `shell` tool: its allowed and denied command patterns. */
function ShellTool({
  value,
  readOnly,
  fieldIssues,
  edit,
}: {
  value: unknown;
  readOnly: boolean;
  fieldIssues: Record<string, ValidationIssue[]>;
  edit(changes: FieldChange[]): void;
}): ReactElement {
  const lists = LISTS.map((entry) => `${SHELL_PATH}.${entry.list}`);
  // `shell: true` would allow every command: only an object is edited.
  const shell: Record<string, unknown> | null =
    value === undefined ? {} : isPlainObject(value) ? value : null;
  const byList: Record<PatternList, string[] | null> = {
    allow: patternsOf(shell?.allow),
    deny: patternsOf(shell?.deny),
  };
  // The loader needs a non-empty allow list: no edit writes a shell
  // without one.
  const allowed = (byList.allow ?? []).length > 0;
  const removal = (
    list: PatternList,
    patterns: string[],
    index: number
  ): FieldChange[] => {
    if (patterns.length > 1) {
      return [{ path: [...SHELL_KEYS, list, index], value: undefined }];
    }
    // The last allowed pattern goes with the whole shell entry, since only
    // empty lists remain. The last denied one takes its list along.
    return [
      {
        path: list === 'allow' ? [...SHELL_KEYS] : [...SHELL_KEYS, list],
        value: undefined,
      },
    ];
  };
  return (
    <li className="space-y-1" data-field-path={SHELL_PATH}>
      <div className="flex items-center gap-2">
        <span className="font-mono text-xs text-foreground">shell</span>
        <span className="min-w-0 flex-1 truncate text-xs text-muted-foreground">
          <I18nText text={DESCRIPTIONS.shell} />
        </span>
      </div>
      {shell === null ? (
        <YamlOnly />
      ) : (
        <>
          {LISTS.map(({ list, title, input, add }, at) => {
            const patterns = byList[list];
            const issues = issuesAt(fieldIssues, lists[at]!);
            if (patterns === null) {
              return (
                <div key={list} data-field-path={lists[at]}>
                  <YamlOnly />
                  <FieldIssues issues={issues} />
                </div>
              );
            }
            const path = [...SHELL_KEYS, list];
            return (
              <Patterns
                key={list}
                list={list}
                title={title}
                inputLabel={input}
                addLabel={add}
                patterns={patterns}
                readOnly={readOnly}
                issues={issues}
                addBlocked={
                  list === 'deny' && !allowed
                    ? 'Add an allowed command before a denied one.'
                    : undefined
                }
                removeBlocked={
                  list === 'allow' && byList.deny?.length !== 0
                    ? 'Remove the denied commands before the last allowed one.'
                    : undefined
                }
                onAdd={(pattern) =>
                  edit([{ path: [...path, patterns.length], value: pattern }])
                }
                onRemove={(index) => edit(removal(list, patterns, index))}
              />
            );
          })}
          <p className="text-[11px] text-muted-foreground">
            <I18nText text="A pattern is a command prefix. A final * means any arguments. A deny pattern wins over an allow pattern." />
          </p>
        </>
      )}
      <FieldIssues issues={issuesAt(fieldIssues, SHELL_PATH, lists)} />
    </li>
  );
}

/**
 * The category `builtin` of the tool map of an agent step (Spec 090): a
 * check box for each of `read`, `write`, `edit` and `search`, and the
 * allowed and denied command patterns of `shell`, for the tools that the
 * provider of the step has (Spec 091 Built-in tools). A provider without
 * built-in tools says so. A value that the form cannot show, and a tool
 * map that shares YAML nodes, are edited in YAML.
 */
export function BuiltinTools({
  value,
  shared,
  readOnly,
  fieldIssues,
  edit,
}: BuiltinToolsProps): ReactElement {
  const withValue = isPlainObject(value) ? value : {};
  const provider = withValue.provider;
  const offered = providerBuiltinTools(provider);
  const tools = withValue[TOOLS_PROPERTY];
  const builtin = isPlainObject(tools) ? tools.builtin : undefined;
  const toolsPath = `with.${TOOLS_PROPERTY}`;

  let body: ReactElement;
  let blockIssues = issuesAt(fieldIssues, toolsPath);
  if (offered === null) {
    body = (
      <p className="text-xs text-muted-foreground">
        <I18nText text="Choose an agent CLI to pick its built-in tools." />
      </p>
    );
  } else if (offered.length === 0) {
    body = (
      <p className="text-xs text-muted-foreground">
        <I18nText
          text="The agent CLI {provider} has no built-in tools."
          values={{ provider: String(provider).trim() }}
        />
      </p>
    );
  } else if (shared) {
    body = (
      <p className="text-xs text-muted-foreground">
        <I18nText text="These built-in tools share YAML through an anchor or alias. Edit them in YAML." />
      </p>
    );
  } else if (
    (tools !== undefined && !isPlainObject(tools)) ||
    (builtin !== undefined && !isPlainObject(builtin))
  ) {
    body = <YamlOnly />;
  } else {
    const selected: Record<string, unknown> = isPlainObject(builtin)
      ? builtin
      : {};
    const inner = offered.map((name) => `${BUILTIN_PATH}.${name}`);
    blockIssues = issuesAt(fieldIssues, toolsPath, inner);
    body = (
      <ul className="space-y-1">
        {offered.map((name) =>
          name === 'shell' ? (
            <ShellTool
              key={name}
              value={selected.shell}
              readOnly={readOnly}
              fieldIssues={fieldIssues}
              edit={edit}
            />
          ) : (
            <FlagLine
              key={name}
              name={name}
              value={selected[name]}
              readOnly={readOnly}
              issues={issuesAt(fieldIssues, `${BUILTIN_PATH}.${name}`)}
              // Off removes the key, and the maps that the removal empties.
              onSet={(on) =>
                edit([
                  {
                    path: [TOOLS_PROPERTY, 'builtin', name],
                    value: on ? true : undefined,
                  },
                ])
              }
            />
          )
        )}
      </ul>
    );
  }

  return (
    <div className="space-y-1" data-field-path={toolsPath}>
      <div className="flex items-center gap-1 text-xs font-medium text-muted-foreground">
        <I18nText text="Built-in tools" />
        <KindBadge kind="builtin" />
      </div>
      {body}
      <FieldIssues issues={blockIssues} />
    </div>
  );
}
