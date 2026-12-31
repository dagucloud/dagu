// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { type KeyboardEvent, useState } from 'react';
import { Button } from '@/components/ui/button';
import { Checkbox } from '@/components/ui/checkbox';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { useQuery } from '@/hooks/api';
import { useDebouncedValue } from '@/hooks/useDebouncedValue';
import { useI18n } from '@/i18n/I18nProvider';

const NODES_PER_PAGE = 20;
// How long the search waits after a keystroke before it reads nodes.
const NODE_SEARCH_DELAY_MS = 250;

type PickerProps = {
  value: string[];
  onChange: (names: string[]) => void;
};

type Props = {
  /** The names the run is limited to, or undefined for a run with no limit. */
  value: string[] | undefined;
  onChange: (names: string[] | undefined) => void;
  disabled: boolean;
  /** Offers the nodes of this server. Without it, the names are typed. */
  suggest: boolean;
};

// The dialog starts the run on an Enter that no field handled. In a text field
// of the limit, Enter would start it before the list is complete.
function keepDialogOpen(event: KeyboardEvent<HTMLInputElement>) {
  if (event.key === 'Enter') event.preventDefault();
}

function parseNames(text: string): string[] {
  return text
    .split(',')
    .map((name) => name.trim())
    .filter(Boolean);
}

/** Picks names from the nodes of this server, one page at a time. */
function NodePicker({ value, onChange }: PickerProps) {
  const { ts } = useI18n();
  const [search, setSearch] = useState('');
  const [page, setPage] = useState(1);
  const name = useDebouncedValue(search.trim(), NODE_SEARCH_DELAY_MS);
  const { data, error, isLoading } = useQuery(
    '/nodes',
    {
      params: {
        query: { name: name || undefined, page, perPage: NODES_PER_PAGE },
      },
    },
    { keepPreviousData: true }
  );
  const nodes = data?.nodes ?? [];
  const totalPages = data?.pagination.totalPages ?? 0;
  const remove = (removed: string) =>
    onChange(value.filter((selected) => selected !== removed));

  return (
    <>
      <div className="flex flex-wrap items-center gap-2">
        <Input
          aria-label={ts('Search nodes')}
          placeholder={ts('Search by name...')}
          className="h-7 max-w-xs"
          value={search}
          onChange={(event) => {
            setSearch(event.target.value);
            setPage(1);
          }}
          onKeyDown={keepDialogOpen}
        />
        <span className="text-xs text-muted-foreground">
          {ts('{count} selected', { count: value.length })}
        </span>
        {totalPages > 1 && (
          <>
            <Button
              type="button"
              size="xs"
              variant="outline"
              disabled={page === 1}
              onClick={() => setPage(page - 1)}
            >
              {ts('Previous')}
            </Button>
            <Button
              type="button"
              size="xs"
              variant="outline"
              disabled={page >= totalPages}
              onClick={() => setPage(page + 1)}
            >
              {ts('Next')}
            </Button>
          </>
        )}
        {isLoading && (
          <span className="text-xs text-muted-foreground">
            {ts('Loading...')}
          </span>
        )}
      </div>
      <div className="grid max-h-32 grid-cols-2 overflow-y-auto rounded border p-1 text-xs sm:grid-cols-3">
        {error ? (
          <span role="alert" className="col-span-full text-destructive">
            {ts('Could not load nodes.')}
          </span>
        ) : (
          nodes.map((node) => {
            const selected = value.includes(node.name);
            // Only worker nodes set online.
            const offline = node.online === false;
            return (
              <label
                key={node.name}
                className="flex min-w-0 items-center gap-1.5 rounded px-2 py-1 hover:bg-muted has-[:disabled]:text-muted-foreground"
              >
                <Checkbox
                  checked={selected}
                  disabled={!selected && (node.disabled || offline)}
                  onCheckedChange={(checked) =>
                    checked === true
                      ? onChange([...value, node.name])
                      : remove(node.name)
                  }
                />
                <span className="min-w-0 whitespace-normal break-words">
                  {node.name}
                </span>
                {(node.disabled || offline) && (
                  <span className="shrink-0">
                    {node.disabled ? ts('Disabled') : ts('Offline')}
                  </span>
                )}
              </label>
            );
          })
        )}
        {!error && data && nodes.length === 0 && (
          <span className="col-span-full text-muted-foreground">
            {ts('No nodes found')}
          </span>
        )}
      </div>
      {value.length > 0 && (
        <div className="flex max-h-16 flex-wrap gap-1 overflow-y-auto">
          {value.map((selected) => (
            <Button
              key={selected}
              type="button"
              variant="secondary"
              size="xs"
              className="h-auto min-h-7 max-w-full whitespace-normal break-all"
              aria-label={ts('Remove {name}', { name: selected })}
              onClick={() => remove(selected)}
            >
              {selected} ×
            </Button>
          ))}
        </div>
      )}
    </>
  );
}

/**
 * Limits a run to a list of nodes (RFC 013 §Narrowing a run). A limit with no
 * node is an empty list, which the dialog refuses, so clearing the last name
 * never starts the run on every node.
 */
export default function TargetNodesField({
  value,
  onChange,
  disabled,
  suggest,
}: Props) {
  const { ts } = useI18n();

  return (
    <fieldset className="space-y-1.5 text-sm" disabled={disabled}>
      <div className="flex items-center gap-2">
        <Checkbox
          id="limit-nodes"
          checked={value !== undefined}
          onCheckedChange={(checked) =>
            onChange(checked === true ? [] : undefined)
          }
        />
        <Label htmlFor="limit-nodes" className="cursor-pointer">
          {ts('Limit this run to selected nodes')}
        </Label>
      </div>
      {value && (
        <>
          <p className="text-xs text-muted-foreground">
            {ts(
              'Each step runs only on selected nodes that also match its targets.'
            )}
          </p>
          {suggest ? (
            <NodePicker value={value} onChange={onChange} />
          ) : (
            <Input
              aria-label={ts('Node names')}
              placeholder={ts('Node names separated by commas')}
              className="h-7"
              onChange={(event) => onChange(parseNames(event.target.value))}
              onKeyDown={keepDialogOpen}
            />
          )}
        </>
      )}
    </fieldset>
  );
}
