// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { useI18n } from '@/i18n/I18nProvider';
import { cn } from '@/lib/utils';
import { Plus, X } from 'lucide-react';
import React, { useRef, useState } from 'react';
import { MCPCredential } from './mcp';
import { KeyField } from './ModelSteps';

// The limit and the name rule of Spec 095, Static Credentials. The server
// judges the rest, such as reserved names.
const HEADER_LIMIT = 16;
const HEADER_NAME = /^[A-Za-z][A-Za-z0-9-]{0,63}$/;

/** One header row: its name, and whether its value field holds a value. */
type HeaderRow = { id: number; name: string; entered: boolean };

/** The values of a static credential, as a request sends them. */
export type StaticValues = {
  token?: string;
  headers?: Record<string, string>;
};

let lastRowId = 0;

function headerRow(name = ''): HeaderRow {
  lastRowId += 1;
  return { id: lastRowId, name, entered: false };
}

/**
 * The first name that two rows share, regardless of case, or undefined.
 * Such rows would become one header, so only one value would be sent.
 */
function duplicateName(rows: readonly HeaderRow[]): string | undefined {
  const seen = new Set<string>();
  for (const row of rows) {
    const name = row.name.toLowerCase();
    if (name === '') continue;
    if (seen.has(name)) return row.name;
    seen.add(name);
  }
  return undefined;
}

/** Rows of the names given with empty values, or one empty row. */
function headerRows(names: readonly string[]): HeaderRow[] {
  return names.length > 0 ? names.map(headerRow) : [headerRow()];
}

/**
 * The fields of a static credential. The values stay in their password
 * fields, which are uncontrolled, and in no state; whoever sends them
 * clears the fields after each request.
 */
export type StaticCredentialForm = ReturnType<typeof useStaticCredential>;

/**
 * Holds the fields of a static credential, with header rows of the names
 * given and empty values.
 */
export function useStaticCredential(headerNames: readonly string[] = []) {
  const tokenRef = useRef<HTMLInputElement>(null);
  const valueRefs = useRef(new Map<number, HTMLInputElement>());
  const [rows, setRows] = useState<HeaderRow[]>(() => headerRows(headerNames));
  const [tokenEntered, setTokenEntered] = useState(false);

  /** Whether the fields of kind hold a credential that may be sent. */
  function ready(kind: MCPCredential): boolean {
    switch (kind) {
      case MCPCredential.token:
        return tokenEntered;
      case MCPCredential.headers:
        return (
          rows.length > 0 &&
          rows.every((row) => HEADER_NAME.test(row.name) && row.entered) &&
          duplicateName(rows) === undefined
        );
      default:
        return true;
    }
  }

  /** The values of the fields of kind; none for any other kind. */
  function values(kind: MCPCredential): StaticValues {
    if (kind === MCPCredential.token) {
      return { token: tokenRef.current?.value ?? '' };
    }
    if (kind === MCPCredential.headers) {
      return {
        headers: Object.fromEntries(
          rows.map((row) => [
            row.name,
            valueRefs.current.get(row.id)?.value ?? '',
          ])
        ),
      };
    }
    return {};
  }

  /** Empties every value field. */
  function clear() {
    if (tokenRef.current) tokenRef.current.value = '';
    valueRefs.current.forEach((input) => {
      input.value = '';
    });
    setTokenEntered(false);
    setRows((current) => current.map((row) => ({ ...row, entered: false })));
  }

  /** Empties every value field and sets the header rows to names. */
  function reset(names: readonly string[] = []) {
    clear();
    setRows(headerRows(names));
  }

  return {
    tokenRef,
    valueRefs,
    rows,
    setRows,
    setTokenEntered,
    ready,
    values,
    clear,
    reset,
  };
}

/** The credential choices of kinds, as radio cards. */
export function CredentialChoice({
  kinds,
  value,
  onChange,
  disabled,
}: {
  kinds: readonly MCPCredential[];
  value: MCPCredential;
  onChange: (kind: MCPCredential) => void;
  disabled?: boolean;
}): React.ReactElement {
  const { ts } = useI18n();
  const choices: Record<MCPCredential, { label: string; description: string }> =
    {
      [MCPCredential.signIn]: {
        label: ts('Sign in'),
        description: ts(
          'Sign in with OAuth, for a server that follows the MCP specification for sign-in.'
        ),
      },
      [MCPCredential.token]: {
        label: ts('Token'),
        description: ts('A token that Dagu sends as authorization: Bearer.'),
      },
      [MCPCredential.headers]: {
        label: ts('Headers'),
        description: ts('Fixed headers, such as an API key header.'),
      },
      [MCPCredential.none]: {
        label: ts('None'),
        description: ts('No credential, for a server that needs none.'),
      },
    };
  return (
    <fieldset className="space-y-1.5" disabled={disabled}>
      <legend className="mb-1 font-medium">{ts('Credential')}</legend>
      {kinds.map((kind) => (
        <label
          key={kind}
          className={cn(
            'flex cursor-pointer items-start gap-2 rounded-md border border-border p-2',
            value === kind && 'border-border-strong bg-muted'
          )}
        >
          <input
            type="radio"
            name="mcp-credential"
            className="mt-1"
            checked={value === kind}
            onChange={() => onChange(kind)}
          />
          <span>
            <span className="block font-medium">{choices[kind].label}</span>
            <span className="block text-xs text-muted-foreground">
              {choices[kind].description}
            </span>
          </span>
        </label>
      ))}
    </fieldset>
  );
}

/**
 * The value fields of kind: one password field of a token, or rows of a
 * header name and a password field of its value.
 */
export function StaticCredentialFields({
  kind,
  form,
}: {
  kind: MCPCredential;
  form: StaticCredentialForm;
}): React.ReactElement | null {
  const { ts } = useI18n();
  if (kind === MCPCredential.token) {
    return (
      <KeyField
        id="mcp-token"
        label={ts('Token')}
        keyRef={form.tokenRef}
        onKeyEntered={form.setTokenEntered}
      />
    );
  }
  if (kind !== MCPCredential.headers) return null;

  const { rows, setRows } = form;
  const badName = rows.some(
    (row) => row.name !== '' && !HEADER_NAME.test(row.name)
  );
  const duplicate = duplicateName(rows);
  function update(id: number, change: Partial<HeaderRow>) {
    setRows((current) =>
      current.map((row) => (row.id === id ? { ...row, ...change } : row))
    );
  }
  return (
    <div className="space-y-1.5">
      {rows.map((row, index) => {
        const number = index + 1;
        return (
          <div key={row.id} className="flex items-center gap-2">
            <Input
              value={row.name}
              onChange={(event) => update(row.id, { name: event.target.value })}
              placeholder="x-api-key"
              aria-label={ts('Name of header {number}', { number })}
              aria-invalid={row.name !== '' && !HEADER_NAME.test(row.name)}
              autoComplete="off"
              spellCheck={false}
              className="h-8 flex-1"
            />
            <Input
              ref={(input) => {
                if (input) form.valueRefs.current.set(row.id, input);
                else form.valueRefs.current.delete(row.id);
              }}
              type="password"
              defaultValue=""
              onChange={(event) =>
                update(row.id, { entered: event.target.value !== '' })
              }
              aria-label={ts('Value of header {number}', { number })}
              autoComplete="off"
              spellCheck={false}
              className="h-8 flex-1"
            />
            <Button
              type="button"
              size="sm"
              variant="ghost"
              aria-label={ts('Remove header {number}', { number })}
              onClick={() =>
                setRows((current) => current.filter((item) => item !== row))
              }
            >
              <X className="h-4 w-4" />
            </Button>
          </div>
        );
      })}
      {duplicate !== undefined && (
        <p className="text-xs text-destructive">
          {ts('Two headers have the name {name}. Header names ignore case.', {
            name: duplicate,
          })}
        </p>
      )}
      {badName && (
        <p className="text-xs text-destructive">
          {ts(
            'A header name starts with a letter, and has up to 64 letters, digits, and hyphens.'
          )}
        </p>
      )}
      <Button
        type="button"
        size="sm"
        variant="ghost"
        disabled={rows.length >= HEADER_LIMIT}
        onClick={() => setRows((current) => [...current, headerRow()])}
      >
        <Plus className="h-4 w-4" />
        {ts('Add header')}
      </Button>
      <p className="text-xs text-muted-foreground">
        {ts('At most {limit} headers. Dagu never shows a value again.', {
          limit: HEADER_LIMIT,
        })}
      </p>
    </div>
  );
}
