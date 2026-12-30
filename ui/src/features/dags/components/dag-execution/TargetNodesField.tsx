// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useState } from 'react';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { useQuery } from '@/hooks/api';
import { useDebouncedValue } from '@/hooks/useDebouncedValue';
import { useI18n } from '@/i18n/I18nProvider';

type Props = {
  value: string[] | undefined;
  onChange: (names: string[] | undefined) => void;
  disabled: boolean;
  local: boolean;
};

// An empty selection holds the start. Only explicitly unchecking the limit
// restores the full set of nodes.
export default function TargetNodesField({
  value,
  onChange,
  disabled,
  local,
}: Props) {
  const { ts } = useI18n();
  const [search, setSearch] = useState('');
  const name = useDebouncedValue(search.trim(), 250);
  const [page, setPage] = useState(1);
  const { data, error, isLoading } = useQuery(
    '/nodes',
    local && value
      ? { params: { query: { name: name || undefined, page, perPage: 20 } } }
      : null
  );

  return (
    <fieldset
      className="sm:col-span-full space-y-1.5 text-sm"
      disabled={disabled}
      onKeyDown={(event) => {
        if (event.key === 'Enter') event.stopPropagation();
      }}
    >
      <label className="flex items-center gap-2 font-medium">
        <input
          type="checkbox"
          checked={!!value}
          onChange={(e) => onChange(e.target.checked ? [] : undefined)}
        />
        {ts('Limit this run to selected nodes')}
      </label>
      {value && (
        <>
          <p className="text-xs text-muted-foreground">
            {ts(
              'Each step runs only on selected nodes that also match its targets.'
            )}
          </p>
          {local ? (
            <>
              <div className="flex items-center gap-2">
                <Input
                  aria-label={ts('Search nodes')}
                  placeholder={ts('Search by name...')}
                  className="h-7 max-w-xs"
                  value={search}
                  onChange={(e) => {
                    setSearch(e.target.value);
                    setPage(1);
                  }}
                  onKeyDown={(e) => {
                    if (e.key === 'Enter') e.preventDefault();
                  }}
                />
                <span className="text-xs text-muted-foreground">
                  {ts('{count} selected', { count: value.length })}
                </span>
                {(data?.pagination?.totalPages ?? 0) > 1 && (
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
                      disabled={page >= data!.pagination.totalPages}
                      onClick={() => setPage(page + 1)}
                    >
                      {ts('Next')}
                    </Button>
                  </>
                )}
              </div>
              <div className="max-h-32 overflow-y-auto grid grid-cols-2 sm:grid-cols-3 rounded border p-1 text-xs">
                {error ? (
                  <span role="alert" className="col-span-full text-destructive">
                    {ts('Could not load nodes.')}
                  </span>
                ) : data?.nodes.length ? (
                  data.nodes.map((node) => (
                    <label
                      key={node.name}
                      className="flex min-w-0 items-center gap-1.5 rounded px-2 py-1 hover:bg-muted has-[:disabled]:text-muted-foreground"
                    >
                      <input
                        type="checkbox"
                        checked={value.includes(node.name)}
                        disabled={
                          !value.includes(node.name) &&
                          (node.disabled || node.online === false)
                        }
                        onChange={(e) =>
                          onChange(
                            e.target.checked
                              ? [...value, node.name]
                              : value.filter((n) => n !== node.name)
                          )
                        }
                      />
                      <span className="truncate" title={node.name}>
                        {node.name}
                      </span>
                      {node.disabled
                        ? ts('Disabled')
                        : node.online === false
                          ? ts('Offline')
                          : null}
                    </label>
                  ))
                ) : (
                  <span className="col-span-full text-muted-foreground">
                    {isLoading ? ts('Loading...') : ts('No nodes found')}
                  </span>
                )}
              </div>
              {value.length > 0 && (
                <div className="flex flex-wrap gap-1 max-h-16 overflow-auto">
                  {value.map((n) => (
                    <Button
                      key={n}
                      type="button"
                      variant="secondary"
                      size="xs"
                      aria-label={ts('Remove {name}', { name: n })}
                      onClick={() => onChange(value.filter((v) => v !== n))}
                    >
                      {n} ×
                    </Button>
                  ))}
                </div>
              )}
            </>
          ) : (
            <Input
              aria-label={ts('Node names')}
              placeholder={ts('Node names separated by commas')}
              className="h-7"
              onChange={(e) =>
                onChange(
                  e.target.value
                    .split(',')
                    .map((n) => n.trim())
                    .filter(Boolean)
                )
              }
            />
          )}
        </>
      )}
    </fieldset>
  );
}
