// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useId, type ReactElement } from 'react';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nText } from '@/i18n/I18nText';
import { cn } from '@/lib/utils';
import type { ValidationIssue } from '../../../contracts';
import { FieldIssues } from '../../FieldIssues';
import { SearchPicker } from '../../SearchPicker';
import {
  SANDBOX_KEY,
  type SandboxOwner,
  type WorkflowSandboxes,
} from './stepSandbox';
import type { ServerSandboxes } from './useServerSandboxes';

/** A name that the list offers: of the workflow, of the server, or typed. */
interface NameRow {
  name: string;
  inWorkflow: boolean;
  /** The place that describes the name, whose settings a pick takes. */
  owner?: SandboxOwner;
  /** The image of the sandbox of the name on the server. */
  image?: string;
  typed?: boolean;
}

function NameLine({ row }: { row: NameRow }): ReactElement {
  const { ts } = useI18n();
  if (row.typed) {
    return (
      <span className="min-w-0 flex-1 truncate text-foreground">
        <I18nText text="Use the name {name}" values={{ name: row.name }} />
      </span>
    );
  }
  let place = row.inWorkflow ? ts('In this workflow') : '';
  if (row.owner?.kind === 'dag') place = ts('Settings of the workflow');
  else if (row.owner) {
    place = ts('Settings of the step {step}', { step: row.owner.label });
  }
  const detail = [place, row.image].filter(Boolean).join(' · ');
  return (
    <>
      <span className="min-w-0 truncate font-medium text-foreground">
        {row.name}
      </span>
      {detail && (
        <span className="min-w-0 flex-1 truncate text-muted-foreground">
          {detail}
        </span>
      )}
    </>
  );
}

export interface SandboxNameFieldProps {
  /** The name of the sandbox of the step, '' for one without a name. */
  name: string;
  workflow: WorkflowSandboxes;
  /** The place other than the step that describes a name, or null. */
  describedBy(name: string): SandboxOwner | null;
  server: ServerSandboxes;
  locked: boolean;
  issues?: ValidationIssue[];
  /** Called with true when the list opens and false when it closes. */
  onOpen(open: boolean): void;
  /** Called with the picked name, or '' to clear it. */
  onPick(name: string): void;
}

/**
 * The name of the sandbox of a step. The list offers the names that the
 * workflow uses, then the named sandboxes of the server, and takes a typed
 * name as it is. A name that another place describes says so, since a
 * pick takes the settings of that place. Without a name, the step has a
 * sandbox of its run.
 */
export function SandboxNameField({
  name,
  workflow,
  describedBy,
  server,
  locked,
  issues,
  onOpen,
  onPick,
}: SandboxNameFieldProps): ReactElement {
  const { ts } = useI18n();
  const labelId = useId();
  const valueId = useId();
  const search = (query: string): NameRow[] => {
    const rows = new Map<string, NameRow>();
    const add = (row: NameRow) => {
      const known = rows.get(row.name);
      rows.set(
        row.name,
        known ? { ...known, image: known.image ?? row.image } : row
      );
    };
    const named = (used: string, inWorkflow: boolean) => ({
      name: used,
      inWorkflow,
      owner: describedBy(used) ?? undefined,
    });
    if (name) add(named(name, workflow.names.includes(name)));
    for (const used of workflow.names) add(named(used, true));
    if (server.state === 'ready') {
      for (const sandbox of server.sandboxes) {
        add({ name: sandbox.name, inWorkflow: false, image: sandbox.image });
      }
    }
    const typed = query.trim();
    const needle = typed.toLowerCase();
    const found = [...rows.values()].filter((row) =>
      row.name.toLowerCase().includes(needle)
    );
    return typed && !rows.has(typed)
      ? [...found, { name: typed, inWorkflow: false, typed: true }]
      : found;
  };
  const footer =
    server.state === 'failed' ? (
      <I18nText text="Couldn't load the sandboxes" />
    ) : server.state === 'loading' ? (
      <I18nText text="Loading…" />
    ) : null;
  return (
    <div className="space-y-0.5" data-field-path={`${SANDBOX_KEY}.name`}>
      <span
        id={labelId}
        className="block text-xs font-medium text-muted-foreground"
      >
        <I18nText text="Name" />
      </span>
      <SearchPicker<NameRow>
        label={{ by: `${labelId} ${valueId}` }}
        value={
          <span
            id={valueId}
            className={cn('truncate', !name && 'text-muted-foreground')}
          >
            {name || ts('No name')}
          </span>
        }
        disabled={locked}
        searchLabel={ts('Search sandboxes')}
        listLabel={ts('Named sandboxes')}
        search={search}
        onQueryChange={(query) => onOpen(query !== null)}
        rowKey={(row) => `${row.typed ? 'typed' : 'name'}:${row.name}`}
        renderRow={(row) => <NameLine row={row} />}
        isCurrent={(row) => !row.typed && row.name === name}
        onPick={(row) => onPick(row.name)}
        rowClassName="h-7"
        noMatch={<I18nText text="No matching sandboxes" />}
        footer={
          footer && (
            <p className="px-2 py-1 text-xs text-muted-foreground">{footer}</p>
          )
        }
        belowTrigger={
          name ? undefined : (
            <p className="text-xs text-muted-foreground">
              <I18nText text="Without a name, the sandbox lasts for this run only." />
            </p>
          )
        }
        clear={
          name
            ? { label: ts('Clear the name'), onClear: () => onPick('') }
            : undefined
        }
      />
      <FieldIssues issues={issues} />
    </div>
  );
}
