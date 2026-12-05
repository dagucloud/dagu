// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  CreateConnectionRequestGrant,
  CreateOAuthAppRequestProvider,
  OAuthClientType,
  OAuthTokenAuth,
  type components,
} from '@/api/v1/schema';
import { InlineLoadError } from '@/components/PageStates';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Checkbox } from '@/components/ui/checkbox';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Textarea } from '@/components/ui/textarea';
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select';
import { useIsAdmin } from '@/contexts/AuthContext';
import { useClient } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { cn } from '@/lib/utils';
import { Loader2 } from 'lucide-react';
import React, { useEffect, useRef, useState } from 'react';
import { ScopeList } from './ConnectDialog';
import {
  EndpointProblem,
  canSignIn,
  canUseDeviceCode,
  endpointProblem,
  fitsOAuth2,
  invalidBoundHosts,
  invalidScopes,
  parseAuthorizationParams,
  scopesWithComma,
  splitList,
  splitScopes,
} from './oauth2';
import {
  CopyableValue,
  LOCAL_NODE,
  NameField,
  TokenReadWarning,
  clientToRegister,
  signInRedirect,
} from './shared';

type OAuthApp = components['schemas']['OAuthApp'];
type ProviderList = components['schemas']['ConnectionProviderListResponse'];

/** What the connection step of the OAuth2 wizard collects. */
export type OAuth2Draft = {
  scopes: string;
  hosts: string;
  grant: CreateConnectionRequestGrant;
};

export const EMPTY_OAUTH2_DRAFT: OAuth2Draft = {
  scopes: '',
  hosts: '',
  grant: CreateConnectionRequestGrant.authorization_code,
};

/** Whether draft, on app, is a connection the server would take. */
export function oauth2DraftReady(
  draft: OAuth2Draft,
  app: OAuthApp,
  providers: ProviderList
): boolean {
  const scopes = splitScopes(draft.scopes);
  const hosts = splitList(draft.hosts);
  return (
    scopes.length > 0 &&
    invalidScopes(scopes).length === 0 &&
    hosts.length > 0 &&
    invalidBoundHosts(hosts).length === 0 &&
    grantUsable(draft.grant, app, providers)
  );
}

function grantUsable(
  grant: CreateConnectionRequestGrant,
  app: OAuthApp,
  providers: ProviderList
): boolean {
  switch (grant) {
    case CreateConnectionRequestGrant.client_credentials:
      return app.clientSecretConfigured;
    case CreateConnectionRequestGrant.device_code:
      return canUseDeviceCode(app);
    default:
      return canSignIn(app, providers.redirects);
  }
}

/**
 * The grant a new connection on app starts with: signing in an account
 * through a redirect when the app allows it, else with a device code, else
 * the client credentials it was listed for.
 */
export function defaultGrant(
  app: OAuthApp,
  providers: ProviderList
): CreateConnectionRequestGrant {
  if (canSignIn(app, providers.redirects)) {
    return CreateConnectionRequestGrant.authorization_code;
  }
  return canUseDeviceCode(app)
    ? CreateConnectionRequestGrant.device_code
    : CreateConnectionRequestGrant.client_credentials;
}

/**
 * Picks the oauth2 app of a new connection. An admin may register one; a
 * manager who finds none sees what to ask an admin for.
 */
export function OAuth2AppStep({
  providers,
  apps: listed,
  loadError,
  onRetry,
  appId,
  onApp,
}: {
  providers: ProviderList;
  /** Every app the server lists, or undefined until they load. */
  apps: OAuthApp[] | undefined;
  loadError: unknown;
  onRetry: () => Promise<unknown>;
  appId: string | null;
  onApp: (app: OAuthApp) => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const isAdmin = useIsAdmin();
  const apps = (listed ?? []).filter((app) =>
    fitsOAuth2(app, isAdmin, providers.redirects, { deviceCode: true })
  );
  const [registering, setRegistering] = useState(false);
  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);

  if (loadError && !listed) {
    return <InlineLoadError error={loadError} onRetry={() => void onRetry()} />;
  }
  if (!listed) {
    return <p className="text-muted-foreground">{ts('Loading...')}</p>;
  }

  return (
    <div className="space-y-3">
      <fieldset className="space-y-1.5">
        <legend className="mb-1 font-medium">{ts('OAuth app')}</legend>
        {apps.length === 0 && (
          <p className="text-muted-foreground">
            {ts('No OAuth2 app fits this server yet.')}
          </p>
        )}
        {apps.map((app) => (
          <label
            key={app.id}
            className={cn(
              'flex cursor-pointer items-center gap-2 rounded-md border border-border px-2 py-1.5',
              app.id === appId && 'border-border-strong bg-muted'
            )}
          >
            <input
              type="radio"
              name="connection-app"
              checked={app.id === appId}
              onChange={() => onApp(app)}
            />
            <span className="min-w-0 flex-1">
              <span className="block font-medium">{app.name}</span>
              <span className="block break-all text-xs text-muted-foreground">
                {app.endpoints?.tokenUrl ?? app.clientId}
              </span>
            </span>
            {app.clientSecretConfigured && (
              <Badge size="sm" variant="outline">
                {ts('Client secret set')}
              </Badge>
            )}
            <Badge size="sm">{app.clientType}</Badge>
          </label>
        ))}
      </fieldset>

      {isAdmin ? (
        registering || apps.length === 0 ? (
          <RegisterOAuth2App
            providers={providers}
            onRegistered={(app) => {
              setRegistering(false);
              // Selected once listed, and only while this step is shown.
              void onRetry().then(() => {
                if (mounted.current) onApp(app);
              });
            }}
            onCancel={apps.length > 0 ? () => setRegistering(false) : undefined}
          />
        ) : (
          <Button size="sm" onClick={() => setRegistering(true)}>
            {ts('Register another app')}
          </Button>
        )
      ) : (
        apps.length === 0 && <AskAdmin providers={providers} />
      )}
    </div>
  );
}

/** What a manager asks an admin to register (Spec 107, Permissions). */
function AskAdmin({
  providers,
}: {
  providers: ProviderList;
}): React.ReactElement {
  const { ts } = useI18n();
  const wanted = clientToRegister(providers);
  return (
    <div className="space-y-2 rounded-md border border-border p-2">
      <p className="font-medium">
        {ts(
          'Ask an admin to register an OAuth2 app with the server’s authorization and token URLs, and:'
        )}
      </p>
      <ul className="list-disc space-y-1 pl-5">
        <li>
          {wanted.clientType === OAuthClientType.web
            ? ts('Client type: Web application')
            : ts('Client type: Desktop app')}
        </li>
      </ul>
      {wanted.redirectUri && (
        <CopyableValue
          label={ts('Redirect URI to register in the client')}
          value={wanted.redirectUri}
        />
      )}
    </div>
  );
}

// The endpoint URLs an app names, with the static message keys of their
// labels and hints. Only the token URL is required.
const ENDPOINT_FIELDS = [
  {
    key: 'authorizeUrl',
    label: 'Authorization URL',
    hint: 'Needed to sign in an account. Leave it empty for an app used only with client credentials.',
  },
  { key: 'tokenUrl', label: 'Token URL' },
  {
    key: 'revokeUrl',
    label: 'Revocation URL',
    hint: 'Optional. Where a removed connection’s refresh token is revoked. Without it, Dagu revokes nothing.',
  },
  {
    key: 'deviceUrl',
    label: 'Device authorization URL',
    hint: 'Needed for a public client, which signs in with a code. Optional otherwise.',
  },
] as const;

type EndpointKey = (typeof ENDPOINT_FIELDS)[number]['key'];

/**
 * The admin's form for a new oauth2 app: the server's endpoints and the
 * client. The client secret is write-only; nothing reads it back.
 */
function RegisterOAuth2App({
  providers,
  onRegistered,
  onCancel,
}: {
  providers: ProviderList;
  onRegistered: (app: OAuthApp) => void;
  /** Closes the form without registering, when an app already fits. */
  onCancel?: () => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const client = useClient();
  const isAdmin = useIsAdmin();
  const [appName, setAppName] = useState('');
  const [endpoints, setEndpoints] = useState<Record<EndpointKey, string>>({
    authorizeUrl: '',
    tokenUrl: '',
    revokeUrl: '',
    deviceUrl: '',
  });
  const [clientId, setClientId] = useState('');
  const [secret, setSecret] = useState('');
  const [clientType, setClientType] = useState<OAuthClientType>(
    () => clientToRegister(providers).clientType
  );
  const [pkce, setPkce] = useState(true);
  const [tokenAuth, setTokenAuth] = useState(
    OAuthTokenAuth.client_secret_basic
  );
  const [authParams, setAuthParams] = useState('');
  const [registering, setRegistering] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);
  const problems = Object.fromEntries(
    ENDPOINT_FIELDS.map(({ key }) => [
      key,
      endpoints[key].trim() === '' ? null : endpointProblem(endpoints[key]),
    ])
  ) as Record<EndpointKey, EndpointProblem | null>;
  const isPublic = clientType === OAuthClientType.public;
  const redirect = signInRedirect(clientType, providers.redirects);
  // A public client has no secret.
  const trimmedSecret = isPublic ? '' : secret.trim();
  // The step lists only apps a connection can use, so the form registers
  // no app it would then hide.
  const usable = isPublic
    ? endpoints.deviceUrl.trim() !== ''
    : (endpoints.authorizeUrl.trim() !== '' && !!redirect) ||
      trimmedSecret !== '';
  // A public client signs in with a device code, which sends none.
  const parsedAuthParams = isPublic ? {} : parseAuthorizationParams(authParams);
  const ready =
    appName.trim() !== '' &&
    endpoints.tokenUrl.trim() !== '' &&
    clientId.trim() !== '' &&
    usable &&
    parsedAuthParams !== null &&
    Object.values(problems).every((problem) => problem === null);

  const problemText: Record<EndpointProblem, string> = {
    [EndpointProblem.notURL]: ts(
      'Enter a full URL, such as https://auth.example.com/token.'
    ),
    [EndpointProblem.noHost]: ts('The URL names no host.'),
    [EndpointProblem.credentials]: ts(
      'The URL holds a user name or password. Remove it.'
    ),
    [EndpointProblem.fragment]: ts('The URL has a fragment (#). Remove it.'),
    [EndpointProblem.secretQuery]: ts(
      'The URL holds a credential in its query. Remove it, and give the client secret in its own field.'
    ),
    [EndpointProblem.scheme]: ts(
      'Use HTTPS. Plain HTTP works only to a loopback address, such as http://127.0.0.1.'
    ),
  };

  async function register() {
    if (!ready || registering) return;
    setRegistering(true);
    setError(null);
    const failed = ts('Could not register the app.');
    try {
      const { data, error: apiError } = await client.POST('/oauth-apps', {
        params: { query: { remoteNode: LOCAL_NODE } },
        body: {
          name: appName.trim(),
          provider: CreateOAuthAppRequestProvider.oauth2,
          clientId: clientId.trim(),
          clientSecret: trimmedSecret || undefined,
          clientType,
          endpoints: Object.fromEntries(
            ENDPOINT_FIELDS.filter(({ key }) => endpoints[key].trim()).map(
              ({ key }) => [key, endpoints[key].trim()]
            )
          ),
          pkce,
          tokenAuth: trimmedSecret ? tokenAuth : undefined,
          authorizationParams:
            parsedAuthParams && Object.keys(parsedAuthParams).length > 0
              ? parsedAuthParams
              : undefined,
        },
      });
      if (!mounted.current) return;
      if (apiError || !data) throw new Error(apiError?.message || failed);
      if (
        !fitsOAuth2(data, isAdmin, providers.redirects, { deviceCode: true })
      ) {
        throw new Error(
          ts('The app was registered, but this server cannot sign in with it.')
        );
      }
      onRegistered(data);
    } catch (err) {
      if (!mounted.current) return;
      setError(err instanceof Error && err.message ? err.message : failed);
    } finally {
      if (mounted.current) setRegistering(false);
    }
  }

  return (
    <div className="space-y-2.5 rounded-md border border-border p-2">
      <p className="font-medium">{ts('Register an OAuth2 app')}</p>
      {error && (
        <p
          role="alert"
          className="whitespace-normal break-words rounded-md bg-destructive/10 p-2 text-destructive"
        >
          {error}
        </p>
      )}
      <Field id="oauth2-app-name" label={ts('App name')}>
        <Input
          id="oauth2-app-name"
          value={appName}
          onChange={(event) => setAppName(event.target.value)}
          placeholder="example"
          autoComplete="off"
          className="h-8"
        />
      </Field>
      {ENDPOINT_FIELDS.map((field) => {
        const { key } = field;
        const id = `oauth2-${key}`;
        const problem = problems[key];
        return (
          <Field
            key={key}
            id={id}
            label={ts(field.label)}
            error={problem ? problemText[problem] : undefined}
            hint={'hint' in field ? ts(field.hint) : undefined}
          >
            <Input
              id={id}
              value={endpoints[key]}
              onChange={(event) =>
                setEndpoints({ ...endpoints, [key]: event.target.value })
              }
              placeholder={`https://auth.example.com/${key.replace('Url', '')}`}
              autoComplete="off"
              className="h-8"
              aria-invalid={!!problem}
              aria-describedby={problem ? `${id}-error` : undefined}
            />
          </Field>
        );
      })}
      <Field id="oauth2-client-id" label={ts('Client ID')}>
        <Input
          id="oauth2-client-id"
          value={clientId}
          onChange={(event) => setClientId(event.target.value)}
          autoComplete="off"
          className="h-8"
        />
      </Field>
      {!isPublic && (
        <Field
          id="oauth2-client-secret"
          label={ts('Client secret')}
          hint={ts(
            'Optional. Leave it empty for a client without a secret, such as a desktop app that uses PKCE. Dagu stores the secret encrypted and never shows it again.'
          )}
        >
          <Input
            id="oauth2-client-secret"
            type="password"
            value={secret}
            onChange={(event) => setSecret(event.target.value)}
            autoComplete="new-password"
            className="h-8"
          />
        </Field>
      )}
      <Field id="oauth2-client-type" label={ts('Client type')}>
        <Select
          value={clientType}
          onValueChange={(value) => setClientType(value as OAuthClientType)}
        >
          <SelectTrigger id="oauth2-client-type" className="h-7 w-[220px]">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value={OAuthClientType.web}>
              {ts('Web application')}
            </SelectItem>
            <SelectItem value={OAuthClientType.desktop}>
              {ts('Desktop app')}
            </SelectItem>
            <SelectItem value={OAuthClientType.public}>
              {ts('Public client (device code)')}
            </SelectItem>
          </SelectContent>
        </Select>
      </Field>
      {redirect?.redirectUri ? (
        <CopyableValue
          label={ts('Redirect URI to register in the client')}
          value={redirect.redirectUri}
        />
      ) : (
        !redirect &&
        !isPublic && (
          <p className="rounded-md bg-warning/10 p-2 text-xs">
            {ts(
              "This server has no public URL, so a web client can't receive the sign-in. Set public_url, or use an app with a desktop client."
            )}
          </p>
        )
      )}
      <div className="flex items-start gap-2">
        <Checkbox
          id="oauth2-pkce"
          checked={pkce}
          onCheckedChange={(checked) => setPkce(checked === true)}
          className="mt-0.5"
        />
        <div>
          <Label htmlFor="oauth2-pkce">{ts('Use PKCE')}</Label>
          <p className="text-xs text-muted-foreground">
            {ts('Turn it off only for a server that rejects PKCE.')}
          </p>
        </div>
      </div>
      {trimmedSecret !== '' && (
        <Field
          id="oauth2-token-auth"
          label={ts('How the client sends its secret')}
        >
          <Select
            value={tokenAuth}
            onValueChange={(value) => setTokenAuth(value as OAuthTokenAuth)}
          >
            <SelectTrigger id="oauth2-token-auth" className="h-7 w-[280px]">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value={OAuthTokenAuth.client_secret_basic}>
                {ts('HTTP Basic (client_secret_basic)')}
              </SelectItem>
              <SelectItem value={OAuthTokenAuth.client_secret_post}>
                {ts('In the form (client_secret_post)')}
              </SelectItem>
            </SelectContent>
          </Select>
        </Field>
      )}
      {!isPublic && (
        <Field
          id="oauth2-auth-params"
          label={ts('Authorization parameters')}
          error={
            parsedAuthParams === null
              ? ts('Write one key=value per line, each key once.')
              : undefined
          }
          hint={ts(
            'Optional. Parameters that the sign-in URL carries, such as access_type=offline. For accounts.google.com, Dagu sends access_type=offline and prompt=consent unless you set them.'
          )}
        >
          <Textarea
            id="oauth2-auth-params"
            value={authParams}
            onChange={(event) => setAuthParams(event.target.value)}
            placeholder={'access_type=offline\nprompt=consent'}
            autoComplete="off"
            rows={3}
            className="min-h-0 overflow-auto font-mono text-xs"
            aria-invalid={parsedAuthParams === null}
            aria-describedby={
              parsedAuthParams === null ? 'oauth2-auth-params-error' : undefined
            }
          />
        </Field>
      )}
      {!usable && (
        <p className="text-xs text-muted-foreground">
          {isPublic
            ? ts(
                'A public client needs a device authorization URL, where an account signs in with a code.'
              )
            : ts(
                'An app needs an authorization URL this server can sign in through, or a client secret for client credentials.'
              )}
        </p>
      )}
      <div className="flex gap-2">
        <Button
          size="sm"
          disabled={!ready || registering}
          onClick={() => void register()}
        >
          {registering && <Loader2 className="h-4 w-4 animate-spin" />}
          {ts('Register app')}
        </Button>
        {onCancel && (
          <Button
            size="sm"
            variant="ghost"
            disabled={registering}
            onClick={onCancel}
          >
            {ts('Cancel')}
          </Button>
        )}
      </div>
    </div>
  );
}

/**
 * Names a new oauth2 connection: its scopes, the hosts that may receive its
 * token, and, for an admin, the grant.
 */
export function OAuth2ConnectionStep({
  app,
  providers,
  workspace,
  name,
  nameValid,
  taken,
  onName,
  draft,
  onDraft,
}: {
  app: OAuthApp;
  providers: ProviderList;
  workspace: string;
  name: string;
  nameValid: boolean;
  taken: boolean;
  onName: (name: string) => void;
  draft: OAuth2Draft;
  onDraft: (draft: OAuth2Draft) => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const isAdmin = useIsAdmin();
  const scopes = splitScopes(draft.scopes);
  const badScopes = invalidScopes(scopes);
  const commaScopes = scopesWithComma(scopes);
  const badHosts = invalidBoundHosts(splitList(draft.hosts));
  const grants = [
    {
      value: CreateConnectionRequestGrant.authorization_code,
      label: ts('Sign in an account'),
      description: ts('Steps act as the account that signs in.'),
      unusable: canSignIn(app, providers.redirects)
        ? undefined
        : ts(
            'The app names no authorization URL, or this server cannot receive its sign-in.'
          ),
    },
    {
      value: CreateConnectionRequestGrant.device_code,
      label: ts('Sign in with a code'),
      description: ts(
        'Steps act as the account that signs in by entering a code on any device.'
      ),
      unusable: canUseDeviceCode(app)
        ? undefined
        : ts('The app is not a public client with a device authorization URL.'),
    },
    {
      value: CreateConnectionRequestGrant.client_credentials,
      label: ts('Client credentials'),
      description: ts(
        'The connection acts as the OAuth app itself, with no account to sign in. Dagu fetches the client’s own token now and again when it expires. Only an admin adds or changes such a connection.'
      ),
      unusable: app.clientSecretConfigured
        ? undefined
        : ts('The app has no client secret, which this grant needs.'),
    },
  ];

  return (
    <div className="space-y-3">
      <NameField
        workspace={workspace}
        name={name}
        nameValid={nameValid}
        taken={taken}
        onName={onName}
        placeholder="work-api"
      />
      <Field
        id="oauth2-scopes"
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
        hint={ts(
          'Separate scopes with spaces. Add openid to show the account that signed in.'
        )}
      >
        <Input
          id="oauth2-scopes"
          value={draft.scopes}
          onChange={(event) =>
            onDraft({ ...draft, scopes: event.target.value })
          }
          placeholder="openid offline_access read"
          autoComplete="off"
          className="h-8"
          aria-invalid={badScopes.length > 0}
          aria-describedby={describedBy('oauth2-scopes', {
            error: badScopes.length > 0,
            warning: commaScopes.length > 0,
          })}
        />
      </Field>
      {scopes.length > 0 && badScopes.length === 0 && (
        <ScopeList scopes={scopes} />
      )}
      <Field
        id="oauth2-bound-hosts"
        label={ts('Bound hosts')}
        error={
          badHosts.length > 0
            ? ts(
                'Not a host: {hosts}. Give a hostname or host:port, without a scheme, path, or wildcard.',
                { hosts: badHosts.join(' ') }
              )
            : undefined
        }
        hint={ts(
          'The hosts that may receive the token, separated by spaces or commas. Dagu sends it to no other host.'
        )}
      >
        <Input
          id="oauth2-bound-hosts"
          value={draft.hosts}
          onChange={(event) => onDraft({ ...draft, hosts: event.target.value })}
          placeholder="api.example.com"
          autoComplete="off"
          className="h-8"
          aria-invalid={badHosts.length > 0}
          aria-describedby={
            badHosts.length > 0 ? 'oauth2-bound-hosts-error' : undefined
          }
        />
      </Field>
      {/* Client credentials need admin; a manager signs in as the app allows. */}
      {isAdmin && (
        <fieldset className="space-y-2">
          <legend className="mb-1 font-medium">{ts('Grant')}</legend>
          {grants.map((grant) => (
            <label
              key={grant.value}
              className={cn(
                'flex items-start gap-2 rounded-md border border-border p-2',
                grant.unusable ? 'opacity-60' : 'cursor-pointer',
                draft.grant === grant.value && 'border-border-strong bg-muted'
              )}
            >
              <input
                type="radio"
                name="connection-grant"
                className="mt-1"
                disabled={!!grant.unusable}
                checked={draft.grant === grant.value}
                onChange={() => onDraft({ ...draft, grant: grant.value })}
              />
              <span>
                <span className="block font-medium">{grant.label}</span>
                <span className="block text-xs text-muted-foreground">
                  {grant.unusable ?? grant.description}
                </span>
              </span>
            </label>
          ))}
        </fieldset>
      )}
      <TokenReadWarning />
    </div>
  );
}

/**
 * The ids of the error and warning that Field shows below the control of
 * id, for its aria-describedby, or undefined when it shows neither.
 */
export function describedBy(
  id: string,
  shown: { error?: boolean; warning?: boolean }
): string | undefined {
  const ids = [
    shown.error && `${id}-error`,
    shown.warning && `${id}-warning`,
  ].filter(Boolean);
  return ids.length > 0 ? ids.join(' ') : undefined;
}

/**
 * A labeled field with its error, a warning that blocks nothing, and its
 * hint below.
 */
export function Field({
  id,
  label,
  hint,
  error,
  warning,
  children,
}: {
  id: string;
  label: string;
  hint?: string;
  error?: string;
  warning?: string;
  children: React.ReactNode;
}): React.ReactElement {
  return (
    <div className="space-y-1">
      <Label htmlFor={id}>{label}</Label>
      {children}
      {error && (
        <p id={`${id}-error`} className="text-xs text-destructive">
          {error}
        </p>
      )}
      {warning && (
        <p id={`${id}-warning`} className="text-xs text-warning">
          {warning}
        </p>
      )}
      {hint && <p className="text-xs text-muted-foreground">{hint}</p>}
    </div>
  );
}
