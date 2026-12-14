// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  CreateConnectionRequestClient,
  CreateConnectionRequestGrant,
  type components,
} from '@/api/v1/schema';
import { InlineLoadError } from '@/components/PageStates';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { useI18n } from '@/i18n/I18nProvider';
import { cn } from '@/lib/utils';
import { ChevronDown, ChevronRight } from 'lucide-react';
import React, { useState } from 'react';
import { ScopeList } from './ConnectDialog';
import { Field, describedBy } from './OAuth2Steps';
import {
  MCPClientChoice,
  MCPCredential,
  fitsMCP,
  resourceProblem,
} from './mcp';
import {
  EndpointProblem,
  invalidScopes,
  scopesWithComma,
  splitScopes,
} from './oauth2';
import { NameField, TokenReadWarning } from './shared';
import {
  CredentialChoice,
  StaticCredentialFields,
  type StaticCredentialForm,
  type StaticValues,
} from './StaticCredential';

type OAuthApp = components['schemas']['OAuthApp'];
type ConnectionRedirect = components['schemas']['ConnectionRedirect'];
type CreateConnectionRequest = components['schemas']['CreateConnectionRequest'];

/**
 * What a form keeps of an MCP server URL, whose value stays in its field,
 * since past its host it can hold a secret: whether it is blank, and its
 * problem for a sign-in and for a static credential.
 */
export type URLCheck = {
  blank: boolean;
  signIn: EndpointProblem | null;
  static: EndpointProblem | null;
};

export const BLANK_URL: URLCheck = { blank: true, signIn: null, static: null };

/** The check of raw as an MCP server URL. */
export function checkURL(raw: string): URLCheck {
  if (raw.trim() === '') return BLANK_URL;
  return {
    blank: false,
    signIn: resourceProblem(raw, MCPCredential.signIn),
    static: resourceProblem(raw, MCPCredential.none),
  };
}

/** The problem of check for credential, or null when there is none. */
function urlProblem(
  check: URLCheck,
  credential: MCPCredential
): EndpointProblem | null {
  return credential === MCPCredential.signIn ? check.signIn : check.static;
}

/** What the MCP wizard collects besides the connection's name. */
export type MCPDraft = {
  url: URLCheck;
  credential: MCPCredential;
  client: MCPClientChoice;
  scopes: string;
  /** The mcp app an admin added, when client is app. */
  app: string | null;
};

export const EMPTY_MCP_DRAFT: MCPDraft = {
  url: BLANK_URL,
  credential: MCPCredential.signIn,
  client: MCPClientChoice.auto,
  scopes: '',
  app: null,
};

/**
 * Whether draft is a connection the server would take. apps are those the
 * server lists, so an app no longer listed is never the one sent. The
 * client and scopes count only for a sign-in.
 */
export function mcpDraftReady(
  draft: MCPDraft,
  apps: OAuthApp[] | undefined,
  redirects: ConnectionRedirect[]
): boolean {
  if (draft.url.blank || urlProblem(draft.url, draft.credential) !== null) {
    return false;
  }
  if (draft.credential !== MCPCredential.signIn) return true;
  return (
    invalidScopes(splitScopes(draft.scopes)).length === 0 &&
    (draft.client !== MCPClientChoice.app ||
      !!apps?.some((app) => app.id === draft.app && fitsMCP(app, redirects)))
  );
}

/**
 * The create request of an mcp connection named name on the server at url,
 * with values as its static credential when it has one.
 */
export function mcpRequest(
  name: string,
  draft: MCPDraft,
  url: string,
  values: StaticValues
): CreateConnectionRequest {
  if (draft.credential !== MCPCredential.signIn) {
    return {
      name,
      grant: CreateConnectionRequestGrant.static,
      resource: url.trim(),
      ...values,
    };
  }
  const scopes = splitScopes(draft.scopes);
  const request: CreateConnectionRequest = {
    name,
    resource: url.trim(),
    services: [],
  };
  // Without scopes, the server asks for those the MCP server names.
  if (scopes.length > 0) request.scopes = scopes;
  if (draft.client === MCPClientChoice.app && draft.app) {
    request.app = draft.app;
  } else if (draft.client === MCPClientChoice.cimd) {
    request.client = CreateConnectionRequestClient.cimd;
  } else if (draft.client === MCPClientChoice.dcr) {
    request.client = CreateConnectionRequestClient.dcr;
  }
  return request;
}

/**
 * Names a new mcp connection, its MCP server's URL, and its credential: a
 * sign-in, whose advanced settings pick the kind of client and the scopes
 * in place of the server's choice, or a static token or headers, or none.
 */
export function MCPConnectionStep({
  workspace,
  name,
  nameValid,
  taken,
  onName,
  draft,
  onDraft,
  urlRef,
  credential,
  credentials,
  apps,
  appsError,
  onRetryApps,
  redirects,
}: {
  workspace: string;
  name: string;
  nameValid: boolean;
  taken: boolean;
  onName: (name: string) => void;
  draft: MCPDraft;
  onDraft: (draft: MCPDraft) => void;
  /** The URL field, whose value stays out of the draft. */
  urlRef: React.RefObject<HTMLInputElement | null>;
  /** The value fields of a static credential. */
  credential: StaticCredentialForm;
  /** The credentials offered; a choice shows only when there are several. */
  credentials: readonly MCPCredential[];
  /** Every app the server lists, or undefined until they load. */
  apps: OAuthApp[] | undefined;
  appsError: unknown;
  onRetryApps: () => void;
  redirects: ConnectionRedirect[];
}): React.ReactElement {
  const { ts } = useI18n();
  const [advanced, setAdvanced] = useState(
    () => draft.client !== MCPClientChoice.auto || draft.scopes !== ''
  );
  const signIn = draft.credential === MCPCredential.signIn;
  const scopes = splitScopes(draft.scopes);
  const badScopes = invalidScopes(scopes);
  const commaScopes = scopesWithComma(scopes);
  const choices = [
    {
      value: MCPClientChoice.auto,
      label: ts('Automatic'),
      description: ts(
        'CIMD when the authorization server takes it and this server has a public HTTPS URL, else DCR.'
      ),
    },
    {
      value: MCPClientChoice.cimd,
      label: ts('Client ID Metadata Document (CIMD)'),
      description: ts(
        'The authorization server fetches this server’s client metadata from its public URL, which must be reachable from the internet.'
      ),
    },
    {
      value: MCPClientChoice.dcr,
      label: ts('Dynamic client registration (DCR)'),
      description: ts(
        'Dagu registers a client for this connection alone, and deletes it with the connection.'
      ),
    },
    {
      value: MCPClientChoice.app,
      label: ts('An MCP app an admin added'),
      description: ts(
        'For an authorization server that takes neither. Dagu skips discovery and signs in through the app.'
      ),
    },
  ];
  const fitting = (apps ?? []).filter((app) => fitsMCP(app, redirects));

  return (
    <div className="space-y-3">
      <NameField
        workspace={workspace}
        name={name}
        nameValid={nameValid}
        taken={taken}
        onName={onName}
        placeholder="linear"
      />
      <ServerURLField
        id="mcp-url"
        inputRef={urlRef}
        problem={urlProblem(draft.url, draft.credential)}
        onCheck={(url) => onDraft({ ...draft, url })}
        hint={
          signIn
            ? ts(
                'Dagu reads the server’s authorization metadata when the connection is created, and sends its token only to this URL.'
              )
            : ts(
                'Dagu lists the server’s tools when the connection is created, and sends the credential only to this URL. Pages show only its host.'
              )
        }
      />

      {credentials.length > 1 && (
        <CredentialChoice
          kinds={credentials}
          value={draft.credential}
          onChange={(kind) => {
            // A value typed for another choice is never sent.
            credential.clear();
            onDraft({ ...draft, credential: kind });
          }}
        />
      )}
      <StaticCredentialFields kind={draft.credential} form={credential} />

      {signIn && (
        <Button
          type="button"
          size="sm"
          variant="ghost"
          aria-expanded={advanced}
          onClick={() => setAdvanced(!advanced)}
        >
          {advanced ? (
            <ChevronDown className="h-4 w-4" />
          ) : (
            <ChevronRight className="h-4 w-4" />
          )}
          {ts('Advanced settings')}
        </Button>
      )}
      {signIn && advanced && (
        <div className="space-y-3 rounded-md border border-border p-2">
          <fieldset className="space-y-1.5">
            <legend className="mb-1 font-medium">{ts('OAuth client')}</legend>
            {choices.map((choice) => (
              <label
                key={choice.value}
                className={cn(
                  'flex cursor-pointer items-start gap-2 rounded-md border border-border p-2',
                  draft.client === choice.value &&
                    'border-border-strong bg-muted'
                )}
              >
                <input
                  type="radio"
                  name="mcp-client"
                  className="mt-1"
                  checked={draft.client === choice.value}
                  onChange={() => onDraft({ ...draft, client: choice.value })}
                />
                <span>
                  <span className="block font-medium">{choice.label}</span>
                  <span className="block text-xs text-muted-foreground">
                    {choice.description}
                  </span>
                </span>
              </label>
            ))}
          </fieldset>
          {draft.client === MCPClientChoice.app &&
            (appsError && !apps ? (
              <InlineLoadError error={appsError} onRetry={onRetryApps} />
            ) : !apps ? (
              <p className="text-muted-foreground">{ts('Loading...')}</p>
            ) : (
              <fieldset className="space-y-1.5">
                <legend className="mb-1 font-medium">{ts('OAuth app')}</legend>
                {fitting.length === 0 && (
                  <p className="text-muted-foreground">
                    {ts('No MCP app fits this server yet.')}
                  </p>
                )}
                {fitting.map((app) => (
                  <label
                    key={app.id}
                    className={cn(
                      'flex cursor-pointer items-center gap-2 rounded-md border border-border px-2 py-1.5',
                      app.id === draft.app && 'border-border-strong bg-muted'
                    )}
                  >
                    <input
                      type="radio"
                      name="mcp-app"
                      checked={app.id === draft.app}
                      onChange={() => onDraft({ ...draft, app: app.id })}
                    />
                    <span className="min-w-0 flex-1">
                      <span className="block font-medium">{app.name}</span>
                      <span className="block break-all text-xs text-muted-foreground">
                        {app.endpoints?.authorizeUrl ?? app.clientId}
                      </span>
                    </span>
                  </label>
                ))}
              </fieldset>
            ))}
          <Field
            id="mcp-scopes"
            label={ts('Scopes')}
            error={
              badScopes.length > 0
                ? ts(
                    'Not a scope: {scopes}. A scope is one word of printable ASCII, without quotes or backslashes.',
                    { scopes: badScopes.join(' ') }
                  )
                : undefined
            }
            warning={
              commaScopes.length > 0
                ? ts(
                    'A comma does not separate scopes: {scopes}. Separate scopes with spaces.',
                    { scopes: commaScopes.join(' ') }
                  )
                : undefined
            }
            hint={
              draft.client === MCPClientChoice.app
                ? ts(
                    'Separate scopes with spaces. The app skips discovery, so give the scopes the server needs.'
                  )
                : ts(
                    'Optional. Separate scopes with spaces. Leave it empty to ask for the scopes the server names.'
                  )
            }
          >
            <Input
              id="mcp-scopes"
              value={draft.scopes}
              onChange={(event) =>
                onDraft({ ...draft, scopes: event.target.value })
              }
              autoComplete="off"
              className="h-8"
              aria-invalid={badScopes.length > 0}
              aria-describedby={describedBy('mcp-scopes', {
                error: badScopes.length > 0,
                warning: commaScopes.length > 0,
              })}
            />
          </Field>
          {scopes.length > 0 && badScopes.length === 0 && (
            <ScopeList scopes={scopes} />
          )}
        </div>
      )}
      <TokenReadWarning />
    </div>
  );
}

/**
 * The field of an MCP server URL, with its problem. The field is
 * uncontrolled, so the URL lives in no state; onCheck receives its check
 * on each change.
 */
export function ServerURLField({
  id,
  inputRef,
  problem,
  onCheck,
  label,
  hint,
}: {
  id: string;
  inputRef: React.RefObject<HTMLInputElement | null>;
  problem: EndpointProblem | null;
  onCheck: (check: URLCheck) => void;
  label?: string;
  hint?: string;
}): React.ReactElement {
  const { ts } = useI18n();
  const problemText: Record<EndpointProblem, string> = {
    [EndpointProblem.notURL]: ts(
      'Enter a full URL, such as https://mcp.example.com/mcp.'
    ),
    [EndpointProblem.noHost]: ts('The URL names no host.'),
    [EndpointProblem.credentials]: ts(
      'The URL holds a user name or password. Remove it.'
    ),
    [EndpointProblem.fragment]: ts('The URL has a fragment (#). Remove it.'),
    [EndpointProblem.secretQuery]: ts(
      'The URL holds a credential in its query. Remove it.'
    ),
    [EndpointProblem.scheme]: ts(
      'Use HTTPS. Dagu sends the connection’s token only over HTTPS.'
    ),
  };
  return (
    <Field
      id={id}
      label={label ?? ts('MCP server URL')}
      error={problem ? problemText[problem] : undefined}
      hint={hint}
    >
      <Input
        id={id}
        ref={inputRef}
        defaultValue=""
        onChange={(event) => onCheck(checkURL(event.target.value))}
        placeholder="https://mcp.example.com/mcp"
        autoComplete="off"
        spellCheck={false}
        className="h-8"
        aria-invalid={!!problem}
        aria-describedby={problem ? `${id}-error` : undefined}
      />
    </Field>
  );
}
