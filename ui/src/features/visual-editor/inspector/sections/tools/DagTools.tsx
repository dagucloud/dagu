// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { X } from 'lucide-react';
import { useId, useMemo, useState, type ReactElement } from 'react';
import { Button } from '@/components/ui/button';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nText } from '@/i18n/I18nText';
import type { ValidationIssue } from '../../../contracts';
import { isRecord } from '../../../record';
import { KindBadge } from '../../../tools/KindBadge';
import {
  dagToolName,
  DAGS_KEY,
  localDagNames,
  readDagTools,
  TOOLS_KEY,
  type DagToolEntry,
} from '../../../tools/parse';
import {
  useDagCatalog,
  type DagCatalogItem,
} from '../../../tools/useDagCatalog';
import { FieldIssues } from '../../FieldIssues';
import { SearchPicker } from '../../SearchPicker';
import type { FieldChange } from '../../types';

export interface DagToolsProps {
  /** The step's `with` block. */
  value: unknown;
  /**
   * Whether `dags`, or the list form of `tools`, is or holds a YAML anchor
   * or alias, which only the YAML editor edits.
   */
  shared: boolean;
  /** The text of the DAG file, whose other documents can define DAGs. */
  docText: string;
  /** Whether the step's `tools` is shown here, as on a chat step. */
  showsTools: boolean;
  readOnly: boolean;
  /** The issues of `with.dags`, `with.tools` and the fields under them. */
  dagsIssues: ValidationIssue[];
  /** Null when another block shows the issues of `with.tools`. */
  toolsIssues: ValidationIssue[] | null;
  /**
   * Writes changes of the step's `with` as one edit, after the rewrite of
   * the list form of `tools` as `dags` with listForm.
   */
  edit(changes: FieldChange[], listForm: boolean): void;
}

/**
 * Whether the DAG tools show the step's `tools`: a chat step takes only
 * its list form, and an agent step shows it here while it holds one.
 */
export function dagToolsShowTools(action: string, value: unknown): boolean {
  return (
    action === 'chat.completion' ||
    (isRecord(value) && Array.isArray(value[TOOLS_KEY]))
  );
}

/** A param of an entry is left to the model with `from_ai` (Spec 090). */
function isFromAi(value: unknown): boolean {
  return (
    isRecord(value) &&
    Object.keys(value).length === 1 &&
    Object.prototype.hasOwnProperty.call(value, 'from_ai')
  );
}

/** The fixed inputs and the inputs of the model that an entry sets. */
function ParamList({
  params,
}: {
  params: Record<string, unknown>;
}): ReactElement {
  return (
    <ul className="space-y-0.5 text-xs">
      {Object.entries(params).map(([name, value]) => (
        <li key={name} className="flex gap-1">
          <span className="font-mono text-foreground">{name}</span>
          <span className="truncate text-muted-foreground">
            {isFromAi(value) ? (
              <I18nText text="Set by the model" />
            ) : typeof value === 'string' ? (
              value
            ) : (
              JSON.stringify(value)
            )}
          </span>
        </li>
      ))}
    </ul>
  );
}

/**
 * An entry of the DAG tools: the name of its DAG and a button that removes
 * it. Its params, and an item that is no entry, are edited in YAML.
 */
function EntryCard({
  index,
  entry,
  locked,
  remove,
}: {
  index: number;
  entry: DagToolEntry;
  locked: boolean;
  remove(): void;
}): ReactElement {
  const { ts } = useI18n();
  const name =
    entry.kind === 'dag'
      ? entry.name
      : ts('Entry {number}', { number: index + 1 });
  const params = entry.kind === 'dag' ? entry.params : undefined;
  return (
    <li
      className="space-y-1 rounded-md border border-border p-2"
      data-field-path={entry.path}
    >
      <div className="flex items-center gap-2">
        <span className="min-w-0 flex-1 truncate font-mono text-xs font-medium text-foreground">
          {name}
        </span>
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          disabled={locked}
          aria-label={ts('Remove {key}', { key: name })}
          onClick={remove}
        >
          <X />
        </Button>
      </div>
      {params && <ParamList params={params} />}
      {(entry.kind === 'other' || params) && (
        <p className="text-xs text-muted-foreground">
          <I18nText text="Edit this in YAML" />
        </p>
      )}
    </li>
  );
}

/**
 * The picker of the DAGs of the DAGs directory. A DAG whose name a DAG of
 * the same file takes is left out, since the step would call that one. A
 * DAG whose tool name an entry has is shown but cannot be picked.
 */
function AddDag({
  named,
  docText,
  locked,
  onPick,
}: {
  named: string[];
  docText: string;
  locked: boolean;
  onPick(name: string): void;
}): ReactElement {
  const { ts } = useI18n();
  const labelId = useId();
  // The search of an open list, or null while it is closed.
  const [query, setQuery] = useState<string | null>(null);
  const catalog = useDagCatalog(query !== null && !locked, query ?? '');
  const open = query !== null;
  const local = useMemo(
    () => (open ? localDagNames(docText) : []),
    [open, docText]
  );
  const taken = new Set(named.map(dagToolName));
  const placeholder = ts('Add a DAG');
  return (
    <SearchPicker<DagCatalogItem>
      id={labelId}
      label={{ text: placeholder }}
      value={
        <span className="truncate text-muted-foreground">{placeholder}</span>
      }
      disabled={locked}
      searchLabel={ts('Search DAGs')}
      listLabel={ts('DAGs')}
      search={(text) => {
        const needle = text.trim().toLowerCase();
        return catalog.dags.filter(
          (dag) =>
            !local.includes(dag.name) &&
            (dag.name.toLowerCase().includes(needle) ||
              dag.title.toLowerCase().includes(needle))
        );
      }}
      isDisabled={(dag) => taken.has(dagToolName(dag.name))}
      onQueryChange={setQuery}
      rowKey={(dag) => dag.name}
      renderRow={(dag) => (
        <>
          <span className="min-w-0 shrink-0 truncate text-foreground">
            {dag.name}
          </span>
          <span className="min-w-0 flex-1 truncate text-muted-foreground">
            {dag.title !== dag.name && `${dag.title} · `}
            {dag.description}
          </span>
        </>
      )}
      isCurrent={() => false}
      onPick={(dag) => onPick(dag.name)}
      rowClassName="h-7"
      noMatch={
        catalog.state === 'loading' ? (
          <I18nText text="Loading DAGs…" />
        ) : catalog.state === 'failed' ? (
          <I18nText text="Couldn't load the DAGs." />
        ) : (
          <I18nText text="No matching DAGs" />
        )
      }
      footer={
        catalog.truncated ? (
          <p className="px-2 py-1 text-xs text-muted-foreground">
            <I18nText text="Type to find more DAGs." />
          </p>
        ) : null
      }
    />
  );
}

/**
 * The DAG tools of an AI step (Spec 090 UI contract): an entry for each
 * DAG that `dags` names, with a button that removes it, and a picker that
 * adds a DAG of the DAGs directory. An entry's `params` show read-only.
 * The deprecated list form of `tools` shows as entries with a note, and
 * the first change here rewrites it as `dags`. A list that shares YAML
 * nodes is edited in YAML.
 */
export function DagToolsSection({
  value,
  shared,
  docText,
  showsTools,
  readOnly,
  dagsIssues,
  toolsIssues,
  edit,
}: DagToolsProps): ReactElement {
  const tools = readDagTools(value);
  const toolsValue = isRecord(value) ? value[TOOLS_KEY] : undefined;
  const locked = readOnly || shared;

  // Every change is made on `dags`: the list form becomes `dags` first.
  const change = (changes: FieldChange[]) =>
    edit(changes, tools?.listForm ?? false);

  let body: ReactElement;
  if (tools === null) {
    body = (
      <p className="text-xs text-muted-foreground">
        <I18nText text="Edit this in YAML" />
      </p>
    );
  } else {
    const { entries } = tools;
    const named = entries.flatMap((entry) =>
      entry.kind === 'dag' ? [entry.name] : []
    );
    body = (
      <>
        {shared && (
          <p className="text-xs text-muted-foreground">
            <I18nText text="These DAG tools share YAML through an anchor, alias or merge key. Edit them in YAML." />
          </p>
        )}
        {/* The first control of the block, which a focus of it lands on. */}
        {!shared && (
          <AddDag
            named={named}
            docText={docText}
            locked={readOnly}
            onPick={(name) =>
              change([{ path: [DAGS_KEY, entries.length], value: { name } }])
            }
          />
        )}
        {entries.length > 0 && (
          <ul className="space-y-1">
            {entries.map((entry, index) => (
              <EntryCard
                key={entry.path}
                index={index}
                entry={entry}
                locked={locked}
                remove={() =>
                  change(
                    entries.length === 1
                      ? [{ path: [DAGS_KEY], value: undefined }]
                      : [{ path: [DAGS_KEY, index], value: undefined }]
                  )
                }
              />
            ))}
          </ul>
        )}
      </>
    );
  }
  return (
    <div className="space-y-1" data-field-path={`with.${DAGS_KEY}`}>
      <div className="flex items-center gap-1 text-xs font-medium text-muted-foreground">
        <I18nText text="DAG tools" />
        <KindBadge kind="dag" />
      </div>
      {showsTools && toolsValue !== undefined && toolsValue !== null && (
        <div
          className="space-y-1"
          // The block that shows the issues of `tools` is their one target.
          data-field-path={toolsIssues ? `with.${TOOLS_KEY}` : undefined}
        >
          {tools?.listForm ? (
            <p className="text-xs text-warning">
              <I18nText text="The list form of tools is deprecated. A change here rewrites it as dags." />
            </p>
          ) : (
            <p className="text-xs text-muted-foreground">
              <I18nText text="Edit this in YAML" />
            </p>
          )}
          {toolsIssues && <FieldIssues issues={toolsIssues} />}
        </div>
      )}
      {body}
      <FieldIssues issues={dagsIssues} />
    </div>
  );
}
