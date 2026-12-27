// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  ConnectionAccess,
  ConnectionProviderName,
  CreateConnectionRequestClient,
  CreateConnectionRequestGrant,
  CreateOAuthAppRequestProvider,
  OAuthAppKind,
  OAuthAppStatus,
  OAuthClientType,
  type components,
} from '@/api/v1/schema';
import { InlineLoadError } from '@/components/PageStates';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Checkbox } from '@/components/ui/checkbox';
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select';
import { useCanWriteForWorkspace, useIsAdmin } from '@/contexts/AuthContext';
import {
  useNamespaceLabel,
  useNamespaces,
  useRequestNamespace,
} from '@/contexts/NamespaceContext';
import { isIdentityProvider } from '@/features/identities/settings';
import { useClient, useQuery } from '@/hooks/api';
import { whenEnabled } from '@/hooks/queryUtils';
import { useI18n } from '@/i18n/I18nProvider';
import { cn } from '@/lib/utils';
import { ExternalLink, Loader2 } from 'lucide-react';
import React, { useEffect, useRef, useState } from 'react';
import { ScopeList } from './ConnectDialog';
import { IdentityConnectionStep } from './IdentitySteps';
import {
  BLANK_URL,
  EMPTY_MCP_DRAFT,
  MCPConnectionStep,
  type MCPDraft,
  mcpDraftReady,
  mcpRequest,
} from './MCPSteps';
import { ModelConnectionStep } from './ModelSteps';
import {
  EMPTY_OAUTH2_DRAFT,
  OAuth2AppStep,
  OAuth2ConnectionStep,
  type OAuth2Draft,
  defaultGrant,
  oauth2DraftReady,
} from './OAuth2Steps';
import {
  EMPTY_IDENTITY_DRAFT,
  type IdentityDraft,
  identityDraftReady,
  identityRequest,
} from './identity';
import { MCPClientChoice, MCPCredential, MCP_CREDENTIALS } from './mcp';
import {
  EMPTY_MODEL_DRAFT,
  type ModelDraft,
  SHARED_KEY,
  type ShareTarget,
  modelDraftReady,
  modelRequest,
  shareRequest,
  sharedKeyRequest,
} from './model';
import { fitsOAuth2, splitList, splitScopes } from './oauth2';
import { SharePicker, shareable, useShareKey } from './SharedKeys';
import { useStaticCredential } from './StaticCredential';
import {
  type Connection,
  CopyableValue,
  GLOBAL_WORKSPACE,
  LOCAL_NODE,
  NameField,
  PROVIDER_LABELS,
  TokenReadWarning,
  clientToRegister,
  signInRedirect,
} from './shared';

type Preset = components['schemas']['ConnectionPreset'];
type Provider = components['schemas']['ConnectionProvider'];
type ProviderList = components['schemas']['ConnectionProviderListResponse'];
type OAuthApp = components['schemas']['OAuthApp'];
type CreateConnectionRequest = components['schemas']['CreateConnectionRequest'];

type Step =
  | 'gallery'
  | 'services'
  | 'agents'
  | 'app'
  | 'oauth2-app'
  | 'oauth2-connection'
  | 'mcp'
  | 'model'
  | 'identity';

// The rule of Spec 107, Names.
const NAME_PATTERN = /^[a-z0-9][a-z0-9-]{0,62}$/;

const QUERY = { params: { query: { remoteNode: LOCAL_NODE } } };

// Google's product names, which stay as they are in every locale.
const SERVICE_LABELS: Record<string, string> = {
  gmail: 'Gmail',
  calendar: 'Calendar',
  drive: 'Drive',
  docs: 'Docs',
  sheets: 'Sheets',
  slides: 'Slides',
  chat: 'Chat',
  people: 'People',
  search: 'Search',
};

// The step at which each provider's wizard starts. A provider without a
// wizard, or one the server cannot connect, shows as not available yet.
const WIZARD_STARTS: Partial<Record<ConnectionProviderName, Step>> = {
  [ConnectionProviderName.google]: 'services',
  [ConnectionProviderName.mcp]: 'mcp',
  [ConnectionProviderName.oauth2]: 'oauth2-app',
  [ConnectionProviderName.model]: 'model',
  [ConnectionProviderName.aws]: 'identity',
  [ConnectionProviderName.gcp]: 'identity',
  [ConnectionProviderName.azure]: 'identity',
  [ConnectionProviderName.vault]: 'identity',
  [ConnectionProviderName.oidc]: 'identity',
};

/** Whether the dialog has a wizard that adds connections of provider. */
export function hasWizard(provider: ConnectionProviderName): boolean {
  return WIZARD_STARTS[provider] !== undefined;
}

const EVERY_PROVIDER = () => true;

/** The scopes the chosen services ask for, with the provider's own. */
function requestedScopes(
  provider: Provider,
  chosen: Record<string, ConnectionAccess>
): string[] {
  const scopes = new Set(provider.userScopes);
  for (const preset of provider.services) {
    const access = chosen[preset.name];
    if (!access) continue;
    preset.readScopes.forEach((scope) => scopes.add(scope));
    if (access === ConnectionAccess.write) {
      preset.writeScopes.forEach((scope) => scopes.add(scope));
    }
  }
  return [...scopes];
}

/** One page that enables the APIs of every chosen service. */
function enableApisUrl(presets: Preset[]): string | undefined {
  const apis = [...new Set(presets.flatMap((preset) => preset.apis))];
  const link = presets.find((preset) => preset.enableApisUrl)?.enableApisUrl;
  if (!link || apis.length === 0) return undefined;
  const url = new URL(link);
  return `${url.origin}${url.pathname}?apiid=${apis.join(',')}`;
}

/** Whether a connection of this server can sign in through the app. */
function fits(app: OAuthApp, agent: boolean, providers: ProviderList): boolean {
  return (
    app.provider === ConnectionProviderName.google &&
    app.kind === OAuthAppKind.byo &&
    app.status === OAuthAppStatus.ok &&
    app.agent === agent &&
    !!app.clientType &&
    !!signInRedirect(app.clientType, providers.redirects)
  );
}

/**
 * The client type a Google client JSON describes, or null when the server
 * is left to report what is wrong with the file. Keys match regardless of
 * case, and a null or non-object value counts as absent, as the server's
 * JSON decoder reads the file.
 */
function clientFileType(text: string): OAuthClientType | null {
  let parsed: unknown;
  try {
    parsed = JSON.parse(text);
  } catch {
    return null;
  }
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
    return null;
  }
  const describes = (kind: string) =>
    Object.entries(parsed).some(
      ([key, value]) =>
        key.toLowerCase() === kind &&
        !!value &&
        typeof value === 'object' &&
        !Array.isArray(value)
    );
  const web = describes('web');
  if (web === describes('installed')) return null;
  return web ? OAuthClientType.web : OAuthClientType.desktop;
}

/**
 * Adds a connection to a workspace: the provider gallery, then the Google
 * wizard's Services, Agents, and OAuth app steps, the OAuth2 wizard's
 * OAuth app and connection steps, the MCP wizard's one step, whose client
 * the server discovers as it creates the connection, the model wizard's one
 * step, or the one step of the identity providers. Once created, the dialog
 * closes and hands the connection to onCreated, whose Consent and Done steps
 * run in the connect dialog. A client credentials connection fetches its
 * token as it is created instead, a model connection holds its key once
 * created, a static mcp connection holds its credential and has its tools
 * listed, and an identity connection has nothing to sign in to. With
 * onShared, an admin may also create a shared key and share it, after
 * which the dialog closes and hands onShared its name and whether the
 * workspace got a connection on it.
 */
export function NewConnectionDialog({
  workspace,
  existing,
  offers = EVERY_PROVIDER,
  mcpCredentials = MCP_CREDENTIALS,
  open,
  onClose,
  onCreated,
  onShared,
}: {
  workspace: string;
  /** The names of the workspace's connections, which a new one cannot take. */
  existing: string[];
  /** Whether the gallery offers provider; every provider by default. */
  offers?: (provider: ConnectionProviderName) => boolean;
  /**
   * The credentials that the MCP wizard offers, which include Sign in, its
   * first choice; every one by default.
   */
  mcpCredentials?: readonly MCPCredential[];
  open: boolean;
  onClose: () => void;
  /** Called with the connection as the server created it, once closed. */
  onCreated: (connection: Connection) => void;
  /** Called once a shared key is shared, once closed. */
  onShared?: (shared: { name: string; here: boolean }) => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const namespaceLabel = useNamespaceLabel();
  const client = useClient();
  const [step, setStep] = useState<Step>('gallery');
  const [name, setName] = useState('');
  const [chosen, setChosen] = useState<Record<string, ConnectionAccess>>({});
  const [agent, setAgent] = useState<boolean | null>(null);
  const [appId, setAppId] = useState<string | null>(null);
  const [oauth2, setOAuth2] = useState<OAuth2Draft>(EMPTY_OAUTH2_DRAFT);
  const [mcp, setMCP] = useState<MCPDraft>(EMPTY_MCP_DRAFT);
  // The MCP server URL, which past its host can hold a secret, and a
  // static mcp credential stay in their fields until they are sent.
  const urlRef = useRef<HTMLInputElement>(null);
  const staticCredential = useStaticCredential();
  const [model, setModel] = useState<ModelDraft>(EMPTY_MODEL_DRAFT);
  const [identity, setIdentity] = useState<IdentityDraft>(EMPTY_IDENTITY_DRAFT);
  // The model key stays in its field, out of any state, until it is sent.
  const keyRef = useRef<HTMLInputElement>(null);
  const [keyEntered, setKeyEntered] = useState(false);
  const { enabled: namespacesEnabled } = useNamespaces();
  const requestNamespace = useRequestNamespace();
  // The owner of the connections that the dialog adds, as Share names it.
  const here = namespacesEnabled ? requestNamespace : workspace;
  // Until the person picks, a shared key goes to this owner alone.
  const [pickedTarget, setShareTarget] = useState<ShareTarget | null>(null);
  const shareTarget = pickedTarget ?? {
    all: false,
    namespaces: shareable(here, namespacesEnabled) ? [here] : [],
  };
  // A shared key that the dialog created and has not yet shared, which a
  // retry shares rather than creating it again.
  const [unsharedKey, setUnsharedKey] = useState<OAuthApp | null>(null);
  const shareKey = useShareKey();
  const [creating, setCreating] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // Set when the server refused a CIMD client the user chose, which a DCR
  // client may get past.
  const [dcrOffered, setDCROffered] = useState(false);
  const {
    data: providers,
    error: providersError,
    mutate: reloadProviders,
  } = useQuery('/connection-providers', whenEnabled(open, QUERY));
  const oauth2Wizard = step === 'oauth2-app' || step === 'oauth2-connection';
  const mcpWizard = step === 'mcp';
  const modelWizard = step === 'model';
  const identityWizard = step === 'identity';
  // Fetched once per opening of the OAuth2 wizard, or once the MCP wizard
  // asks for an app, and again only after an admin registers an app.
  const {
    data: appList,
    error: appsError,
    mutate: reloadApps,
  } = useQuery(
    '/oauth-apps',
    whenEnabled(
      open &&
        (oauth2Wizard ||
          (mcpWizard &&
            mcp.credential === MCPCredential.signIn &&
            mcp.client === MCPClientChoice.app)),
      QUERY
    )
  );
  const isAdmin = useIsAdmin();
  const canWriteDAGs = useCanWriteForWorkspace(
    workspace === GLOBAL_WORKSPACE ? '' : workspace
  );
  // A created key that is not yet shared decides the path, whatever the
  // draft became while it was created.
  const sharing =
    modelWizard &&
    (unsharedKey !== null ||
      (isAdmin && !!onShared && model.grant === SHARED_KEY));
  // Only an app the OAuth app step offers can carry the wizard on.
  const oauth2App =
    oauth2Wizard && providers
      ? appList?.apps.find(
          (app) =>
            app.id === appId &&
            fitsOAuth2(app, isAdmin, providers.redirects, { deviceCode: true })
        )
      : undefined;
  const google = providers?.providers.find(
    (provider) => provider.name === ConnectionProviderName.google
  );
  const modelPresets = providers?.providers.find(
    (provider) => provider.name === ConnectionProviderName.model
  )?.modelPresets;
  const identityFields =
    providers?.providers.find((provider) => provider.name === identity.provider)
      ?.identityFields ?? [];
  const presets = (google?.services ?? []).filter(
    (preset) => chosen[preset.name]
  );
  const nameValid = NAME_PATTERN.test(name);
  // A shared key may skip this workspace, so only Share refuses its name.
  const taken = !sharing && existing.includes(name);
  // A client credentials connection has its token once created, a model
  // connection its key, and a static mcp connection its credential, while an
  // identity connection holds none, so no sign-in follows.
  const signsIn =
    !modelWizard &&
    !identityWizard &&
    (!mcpWizard || mcp.credential === MCPCredential.signIn) &&
    (!oauth2Wizard ||
      oauth2.grant !== CreateConnectionRequestGrant.client_credentials);

  function go(to: Step) {
    setError(null);
    setDCROffered(false);
    setStep(to);
  }

  function reset() {
    setStep('gallery');
    setName('');
    setChosen({});
    setAgent(null);
    setAppId(null);
    setOAuth2(EMPTY_OAUTH2_DRAFT);
    setMCP(EMPTY_MCP_DRAFT);
    staticCredential.reset();
    setModel(EMPTY_MODEL_DRAFT);
    setIdentity(EMPTY_IDENTITY_DRAFT);
    setKeyEntered(false);
    setShareTarget(null);
    setUnsharedKey(null);
    setError(null);
    setDCROffered(false);
    onClose();
  }

  function close() {
    // A create in flight owns the dialog until it answers.
    if (creating) return;
    reset();
  }

  /** The wizard's create request, with draft as the MCP wizard's. */
  function request(draft: MCPDraft): CreateConnectionRequest | null {
    if (mcpWizard) {
      return mcpRequest(
        name,
        draft,
        urlRef.current?.value ?? '',
        staticCredential.values(draft.credential)
      );
    }
    if (modelWizard) {
      return modelRequest(name, model, keyRef.current?.value ?? '');
    }
    if (identityWizard) return identityRequest(name, identity);
    if (!appId) return null;
    return oauth2Wizard
      ? {
          name,
          app: appId,
          grant: oauth2.grant,
          services: [],
          scopes: splitScopes(oauth2.scopes),
          boundHosts: splitList(oauth2.hosts),
        }
      : {
          name,
          app: appId,
          services: presets.map((preset) => ({
            name: preset.name,
            access: chosen[preset.name]!,
          })),
        };
  }

  /**
   * Creates the shared key, unless an earlier try did, and shares it. A
   * refused share keeps the key, so the person may pick again.
   */
  async function createShared() {
    setCreating(true);
    setError(null);
    try {
      let app = unsharedKey;
      if (!app) {
        const { data, error: apiError } = await client
          .POST('/oauth-apps', {
            params: { query: { remoteNode: LOCAL_NODE } },
            body: sharedKeyRequest(name, model, keyRef.current?.value ?? ''),
          })
          .finally(() => {
            // The key has been sent once the create settles, so it leaves
            // the field before Share starts.
            if (keyRef.current) keyRef.current.value = '';
            setKeyEntered(false);
          });
        if (apiError || !data) {
          throw new Error(
            apiError?.message || ts('Could not create the shared key.')
          );
        }
        app = data;
        setUnsharedKey(data);
      }
      const owners = await shareKey(app.id, shareTarget);
      reset();
      onShared?.({ name: app.name, here: owners.includes(here) });
    } catch (err) {
      setError(
        err instanceof Error && err.message
          ? err.message
          : ts('Could not share the key.')
      );
    } finally {
      setCreating(false);
    }
  }

  async function create(draft: MCPDraft = mcp) {
    if (sharing) {
      await createShared();
      return;
    }
    const body = request(draft);
    if (!body) return;
    setCreating(true);
    setError(null);
    setDCROffered(false);
    try {
      const {
        data,
        error: apiError,
        response,
      } = await client.POST('/connections', {
        params: { query: { workspace, remoteNode: LOCAL_NODE } },
        body,
      });
      if (apiError || !data) {
        // A CIMD client that the authorization server does not take, or
        // that this server has no public HTTPS URL for, fails with 400;
        // failed discovery answers 502.
        setDCROffered(
          body.client === CreateConnectionRequestClient.cimd &&
            response.status === 400
        );
        throw new Error(
          apiError?.message || ts('Could not create the connection.')
        );
      }
      reset();
      onCreated(data);
    } catch (err) {
      setError(
        err instanceof Error && err.message
          ? err.message
          : ts('Could not create the connection.')
      );
    } finally {
      setCreating(false);
      // Each request clears the key fields, so a retry asks for the key.
      if (keyRef.current) keyRef.current.value = '';
      setKeyEntered(false);
      staticCredential.clear();
      // A static connection's URL can hold a secret, so it leaves its
      // field too.
      if (mcpWizard && draft.credential !== MCPCredential.signIn) {
        if (urlRef.current) urlRef.current.value = '';
        setMCP((current) => ({ ...current, url: BLANK_URL }));
      }
    }
  }

  const next: Record<Step, { ready: boolean; to?: Step }> = {
    gallery: { ready: false },
    services: {
      ready: nameValid && !taken && presets.length > 0,
      to: 'agents',
    },
    agents: { ready: agent !== null, to: 'app' },
    app: { ready: !!appId },
    'oauth2-app': { ready: !!oauth2App, to: 'oauth2-connection' },
    'oauth2-connection': {
      ready:
        nameValid &&
        !taken &&
        !!oauth2App &&
        !!providers &&
        oauth2DraftReady(oauth2, oauth2App, providers),
    },
    mcp: {
      ready:
        nameValid &&
        !taken &&
        !!providers &&
        mcpDraftReady(mcp, appList?.apps, providers.redirects) &&
        staticCredential.ready(mcp.credential),
    },
    model: {
      ready:
        unsharedKey !== null
          ? shareRequest(shareTarget) !== null
          : nameValid &&
            !taken &&
            modelDraftReady(model, keyEntered) &&
            (!sharing || shareRequest(shareTarget) !== null),
    },
    identity: {
      ready:
        nameValid && !taken && identityDraftReady(identity, identityFields),
    },
  };
  const back: Partial<Record<Step, Step>> = {
    services: 'gallery',
    agents: 'services',
    app: 'agents',
    'oauth2-app': 'gallery',
    'oauth2-connection': 'oauth2-app',
    mcp: 'gallery',
    model: 'gallery',
    identity: 'gallery',
  };
  const createStep =
    step === 'app' ||
    step === 'oauth2-connection' ||
    mcpWizard ||
    modelWizard ||
    identityWizard;

  return (
    <Dialog open={open} onOpenChange={(isOpen) => !isOpen && close()}>
      <DialogContent className="max-h-[90dvh] grid-rows-[auto_minmax(0,1fr)_auto] sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>
            {step === 'gallery'
              ? ts('New connection')
              : oauth2Wizard
                ? ts('Connect an OAuth2 server')
                : mcpWizard
                  ? ts('Connect an MCP server')
                  : modelWizard
                    ? ts('Connect a model API')
                    : identityWizard && identity.provider
                      ? ts('Connect {name}', {
                          name: PROVIDER_LABELS[identity.provider],
                        })
                      : ts('Connect Google Workspace')}
          </DialogTitle>
          <DialogDescription>
            {namespaceLabel
              ? ts('The connection belongs to namespace {namespace}.', {
                  namespace: namespaceLabel,
                })
              : ts('The connection belongs to workspace {workspace}.', {
                  workspace:
                    workspace === GLOBAL_WORKSPACE ? ts('Global') : workspace,
                })}
          </DialogDescription>
        </DialogHeader>

        <div className="min-h-0 space-y-3 overflow-y-auto text-sm">
          {error && (
            <div
              role="alert"
              className="space-y-2 whitespace-normal break-words rounded-md bg-destructive/10 p-2 text-destructive"
            >
              <p>{error}</p>
              {dcrOffered && (
                <Button
                  size="sm"
                  disabled={creating || !next.mcp.ready}
                  onClick={() => {
                    const draft = { ...mcp, client: MCPClientChoice.dcr };
                    setMCP(draft);
                    void create(draft);
                  }}
                >
                  {ts('Try again with DCR')}
                </Button>
              )}
            </div>
          )}
          {!providers && providersError ? (
            <InlineLoadError
              error={providersError}
              onRetry={() => void reloadProviders()}
            />
          ) : (
            !providers && (
              <p className="text-muted-foreground">{ts('Loading...')}</p>
            )
          )}
          {step === 'gallery' && providers && (
            <Gallery
              providers={providers.providers.filter((provider) =>
                offers(provider.name)
              )}
              canWriteDAGs={canWriteDAGs}
              onPick={(provider, start) => {
                // Each wizard lists its own provider's apps, so an app
                // picked in one never carries into the other.
                setAppId(null);
                setOAuth2(EMPTY_OAUTH2_DRAFT);
                setMCP(EMPTY_MCP_DRAFT);
                staticCredential.reset();
                setModel(EMPTY_MODEL_DRAFT);
                setIdentity({ provider, settings: {} });
                setKeyEntered(false);
                go(start);
              }}
            />
          )}
          {step === 'services' && google && (
            <ServicesStep
              provider={google}
              workspace={workspace}
              name={name}
              nameValid={nameValid}
              taken={taken}
              onName={setName}
              chosen={chosen}
              onChosen={setChosen}
            />
          )}
          {step === 'agents' && (
            <AgentsStep
              agent={agent}
              onAgent={(value) => {
                setAgent(value);
                setAppId(null);
              }}
            />
          )}
          {step === 'app' && providers && agent !== null && (
            <AppStep
              providers={providers}
              presets={presets}
              agent={agent}
              appId={appId}
              onApp={setAppId}
            />
          )}
          {step === 'oauth2-app' && providers && (
            <OAuth2AppStep
              providers={providers}
              apps={appList?.apps}
              loadError={appsError}
              onRetry={() => reloadApps()}
              appId={appId}
              onApp={(app) => {
                setAppId(app.id);
                setOAuth2({ ...oauth2, grant: defaultGrant(app, providers) });
              }}
            />
          )}
          {step === 'oauth2-connection' && providers && oauth2App && (
            <OAuth2ConnectionStep
              app={oauth2App}
              providers={providers}
              workspace={workspace}
              name={name}
              nameValid={nameValid}
              taken={taken}
              onName={setName}
              draft={oauth2}
              onDraft={setOAuth2}
            />
          )}
          {mcpWizard && providers && (
            <MCPConnectionStep
              workspace={workspace}
              name={name}
              nameValid={nameValid}
              taken={taken}
              onName={setName}
              draft={mcp}
              onDraft={setMCP}
              urlRef={urlRef}
              credential={staticCredential}
              credentials={mcpCredentials}
              apps={appList?.apps}
              appsError={appsError}
              onRetryApps={() => void reloadApps()}
              redirects={providers.redirects}
            />
          )}
          {modelWizard && unsharedKey && (
            <>
              <p role="status" className="rounded-md bg-muted p-2">
                {ts(
                  'Dagu created the shared key {name}. Pick where to share it, or close and share it later from Shared keys.',
                  { name: unsharedKey.name }
                )}
              </p>
              <SharePicker
                target={shareTarget}
                onTarget={setShareTarget}
                disabled={creating}
              />
            </>
          )}
          {modelWizard && modelPresets && !unsharedKey && (
            <ModelConnectionStep
              workspace={workspace}
              name={name}
              nameValid={nameValid}
              taken={taken}
              onName={setName}
              presets={modelPresets}
              draft={model}
              onDraft={setModel}
              keyRef={keyRef}
              onKeyEntered={setKeyEntered}
              share={
                isAdmin && onShared ? (
                  <SharePicker
                    target={shareTarget}
                    onTarget={setShareTarget}
                    disabled={creating}
                  />
                ) : undefined
              }
            />
          )}
          {identityWizard && providers && (
            <IdentityConnectionStep
              workspace={workspace}
              name={name}
              nameValid={nameValid}
              taken={taken}
              onName={setName}
              fields={identityFields}
              draft={identity}
              onDraft={setIdentity}
            />
          )}
        </div>

        <DialogFooter>
          {back[step] && !unsharedKey ? (
            <Button
              type="button"
              variant="ghost"
              disabled={creating}
              onClick={() => go(back[step]!)}
            >
              {ts('Back')}
            </Button>
          ) : (
            <Button type="button" variant="ghost" onClick={close}>
              {ts('Cancel')}
            </Button>
          )}
          {createStep ? (
            <Button
              variant="primary"
              disabled={!next[step].ready || creating}
              onClick={() => void create()}
            >
              {creating && <Loader2 className="h-4 w-4 animate-spin" />}
              {unsharedKey
                ? ts('Share')
                : sharing
                  ? ts('Create and share')
                  : signsIn
                    ? ts('Create and sign in')
                    : ts('Create')}
            </Button>
          ) : step !== 'gallery' ? (
            <Button
              variant="primary"
              disabled={!next[step].ready}
              onClick={() => go(next[step].to!)}
            >
              {ts('Next')}
            </Button>
          ) : null}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

/** One tile for each provider the server lists, in its order. */
function Gallery({
  providers,
  canWriteDAGs,
  onPick,
}: {
  providers: Provider[];
  /**
   * Whether the user may change DAGs, which an identity connection takes: its
   * target gets the tokens of the DAGs that use it.
   */
  canWriteDAGs: boolean;
  onPick: (provider: ConnectionProviderName, start: Step) => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const descriptions: Partial<Record<ConnectionProviderName, string>> = {
    [ConnectionProviderName.google]: ts(
      'Gmail, Calendar, Drive, Docs, and more.'
    ),
    [ConnectionProviderName.oauth2]: ts(
      'Any OAuth 2.0 server, by its endpoints, scopes, and hosts.'
    ),
    [ConnectionProviderName.mcp]: ts(
      'Any remote MCP server, by its URL, with a sign-in, a token, or headers.'
    ),
    [ConnectionProviderName.model]: ts(
      'Anthropic, OpenAI, a local model, and more, by API key.'
    ),
    [ConnectionProviderName.aws]: ts('An IAM role, without access keys.'),
    [ConnectionProviderName.gcp]: ts(
      'A workload identity pool, without a service account key.'
    ),
    [ConnectionProviderName.azure]: ts(
      'An app registration or a managed identity, without a client secret.'
    ),
    [ConnectionProviderName.vault]: ts(
      'A role of the JWT auth method, without a stored token.'
    ),
    [ConnectionProviderName.oidc]: ts('Any service that accepts OIDC tokens.'),
  };
  return (
    <div className="grid gap-2 sm:grid-cols-2">
      {providers.map(({ name: provider, available }) => {
        // An older server sends no flag and lists only what it connects.
        const wizard =
          available !== false ? WIZARD_STARTS[provider] : undefined;
        const refused = isIdentityProvider(provider) && !canWriteDAGs;
        const start = refused ? undefined : wizard;
        return (
          <button
            key={provider}
            type="button"
            disabled={!start}
            onClick={() => start && onPick(provider, start)}
            className="rounded-md border border-border bg-card px-3 py-2 text-left transition-colors enabled:hover:border-border-strong enabled:hover:bg-muted disabled:cursor-not-allowed disabled:opacity-60"
          >
            <span className="block font-medium">
              {provider === ConnectionProviderName.oauth2
                ? ts('Custom OAuth2')
                : provider === ConnectionProviderName.mcp
                  ? ts('Any MCP server')
                  : PROVIDER_LABELS[provider]}
            </span>
            <span className="block text-xs text-muted-foreground">
              {!wizard
                ? ts('Not available yet.')
                : refused
                  ? ts('Needs permission to change DAGs.')
                  : descriptions[provider]}
            </span>
          </button>
        );
      })}
    </div>
  );
}

function ServicesStep({
  provider,
  workspace,
  name,
  nameValid,
  taken,
  onName,
  chosen,
  onChosen,
}: {
  provider: Provider;
  workspace: string;
  name: string;
  nameValid: boolean;
  taken: boolean;
  onName: (name: string) => void;
  chosen: Record<string, ConnectionAccess>;
  onChosen: (chosen: Record<string, ConnectionAccess>) => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const scopes = requestedScopes(provider, chosen);

  function toggle(service: string, on: boolean) {
    const nextChosen = { ...chosen };
    if (on) nextChosen[service] = ConnectionAccess.read;
    else delete nextChosen[service];
    onChosen(nextChosen);
  }

  return (
    <div className="space-y-3">
      <NameField
        workspace={workspace}
        name={name}
        nameValid={nameValid}
        taken={taken}
        onName={onName}
        placeholder="work-google"
      />

      <fieldset className="space-y-1.5">
        <legend className="mb-1 text-sm font-medium">{ts('Services')}</legend>
        {provider.services.map((preset) => {
          const label = SERVICE_LABELS[preset.name] ?? preset.name;
          const access = chosen[preset.name];
          return (
            <div
              key={preset.name}
              className="flex min-h-8 items-center gap-2 rounded-md border border-border px-2"
            >
              <Checkbox
                id={`service-${preset.name}`}
                checked={!!access}
                onCheckedChange={(checked) =>
                  toggle(preset.name, checked === true)
                }
              />
              <Label
                htmlFor={`service-${preset.name}`}
                className="min-w-0 flex-1"
              >
                {label}
              </Label>
              {preset.preview && (
                <Badge size="sm" variant="info">
                  {ts('Preview')}
                </Badge>
              )}
              {access && preset.writeScopes.length > 0 && (
                <Select
                  value={access}
                  onValueChange={(value) =>
                    onChosen({
                      ...chosen,
                      [preset.name]: value as ConnectionAccess,
                    })
                  }
                >
                  <SelectTrigger
                    className="h-7 w-[150px]"
                    aria-label={ts('Access for {service}', { service: label })}
                  >
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value={ConnectionAccess.read}>
                      {ts('Read')}
                    </SelectItem>
                    <SelectItem value={ConnectionAccess.write}>
                      {ts('Read and write')}
                    </SelectItem>
                  </SelectContent>
                </Select>
              )}
            </div>
          );
        })}
      </fieldset>
      {provider.services.some(
        (preset) => preset.preview && chosen[preset.name]
      ) && (
        <p className="text-xs text-muted-foreground">
          {ts(
            'Preview services work only for accounts in Google’s Workspace Developer Preview program.'
          )}
        </p>
      )}
      {Object.keys(chosen).length > 0 && (
        <div className="space-y-1">
          <div className="text-xs font-medium text-muted-foreground">
            {ts('Scopes to ask for')}
          </div>
          <ScopeList scopes={scopes} />
        </div>
      )}
    </div>
  );
}

function AgentsStep({
  agent,
  onAgent,
}: {
  agent: boolean | null;
  onAgent: (agent: boolean) => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const choices = [
    {
      value: true,
      label: ts('AI agents'),
      description: ts(
        'Steps call Google’s MCP servers with mcp.call, and AI steps use their tools.'
      ),
    },
    {
      value: false,
      label: ts('Other automation and mail'),
      description: ts(
        'Steps call Google’s REST APIs with http.request, such as the Gmail API to read and send mail.'
      ),
    },
  ];
  return (
    <fieldset className="space-y-2">
      <legend className="mb-1 font-medium">
        {ts('Who will use this connection?')}
      </legend>
      {choices.map((choice) => (
        <label
          key={String(choice.value)}
          className={cn(
            'flex cursor-pointer items-start gap-2 rounded-md border border-border p-2',
            agent === choice.value && 'border-border-strong bg-muted'
          )}
        >
          <input
            type="radio"
            name="connection-agent"
            className="mt-1"
            checked={agent === choice.value}
            onChange={() => onAgent(choice.value)}
          />
          <span>
            <span className="block font-medium">{choice.label}</span>
            <span className="block text-xs text-muted-foreground">
              {choice.description}
            </span>
          </span>
        </label>
      ))}
      <p className="text-xs text-muted-foreground">
        {ts(
          'Google requires separate OAuth clients for AI agents and for other automation, so each connection uses one kind. For both, add two connections.'
        )}
      </p>
    </fieldset>
  );
}

function AppStep({
  providers,
  presets,
  agent,
  appId,
  onApp,
}: {
  providers: ProviderList;
  presets: Preset[];
  agent: boolean;
  appId: string | null;
  onApp: (id: string | null) => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const isAdmin = useIsAdmin();
  const { data, error, isLoading, mutate } = useQuery('/oauth-apps', QUERY);
  const apps = (data?.apps ?? []).filter((app) => fits(app, agent, providers));
  const selected = apps.find((app) => app.id === appId);
  const [registering, setRegistering] = useState(false);
  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);
  // Create follows the listed app: an app this step does not list is never
  // the one a connection is created on.
  const stale = !!data && !!appId && !selected;
  useEffect(() => {
    if (stale) onApp(null);
  }, [stale, onApp]);

  if (isLoading) {
    return <p className="text-muted-foreground">{ts('Loading...')}</p>;
  }
  if (error && !data) {
    return <InlineLoadError error={error} onRetry={() => void mutate()} />;
  }

  return (
    <div className="space-y-3">
      <fieldset className="space-y-1.5">
        <legend className="mb-1 font-medium">{ts('OAuth app')}</legend>
        {apps.length === 0 && (
          <p className="text-muted-foreground">
            {agent
              ? ts('No Google app for AI agents fits this server yet.')
              : ts('No Google app for other automation fits this server yet.')}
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
              onChange={() => onApp(app.id)}
            />
            <span className="min-w-0 flex-1">
              <span className="block font-medium">{app.name}</span>
              <span className="block break-all text-xs text-muted-foreground">
                {app.clientId}
              </span>
            </span>
            <Badge size="sm">{app.clientType}</Badge>
          </label>
        ))}
      </fieldset>

      {selected && (
        <CopyableValue
          label={ts('Client ID, which a Workspace admin may have to trust')}
          value={selected.clientId ?? ''}
        />
      )}

      {isAdmin ? (
        registering || apps.length === 0 ? (
          <RegisterApp
            providers={providers}
            presets={presets}
            agent={agent}
            onRegistered={(app) => {
              setRegistering(false);
              // Selected once listed, and only while this step is shown.
              void mutate().then(() => {
                if (mounted.current) onApp(app.id);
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
        apps.length === 0 && <AskAdmin providers={providers} agent={agent} />
      )}

      <TokenReadWarning />
    </div>
  );
}

/** What a manager asks an admin to register (Spec 107, Permissions). */
function AskAdmin({
  providers,
  agent,
}: {
  providers: ProviderList;
  agent: boolean;
}): React.ReactElement {
  const { ts } = useI18n();
  const wanted = clientToRegister(providers);
  return (
    <div className="space-y-2 rounded-md border border-border p-2">
      <p className="font-medium">
        {ts('Ask an admin to register a Google OAuth app with:')}
      </p>
      <ul className="list-disc space-y-1 pl-5">
        <li>
          {wanted.clientType === OAuthClientType.web
            ? ts('Client type: Web application')
            : ts('Client type: Desktop app')}
        </li>
        <li>
          {agent
            ? ts('“Use this client for an AI-powered agent” ticked')
            : ts('“Use this client for an AI-powered agent” not ticked')}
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

/**
 * The admin's checklist for a new Google client: enable the APIs, set up the
 * consent screen, create the client, and upload its JSON file.
 */
function RegisterApp({
  providers,
  presets,
  agent,
  onRegistered,
  onCancel,
}: {
  providers: ProviderList;
  presets: Preset[];
  agent: boolean;
  onRegistered: (app: OAuthApp) => void;
  /** Closes the checklist without registering, when an app already fits. */
  onCancel?: () => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const client = useClient();
  const google = providers.providers.find(
    (provider) => provider.name === ConnectionProviderName.google
  );
  const links = google?.setupLinks;
  const wanted = clientToRegister(providers);
  const enableUrl = enableApisUrl(presets);
  const [appName, setAppName] = useState(
    agent ? 'Google (AI agents)' : 'Google'
  );
  const [file, setFile] = useState<File | null>(null);
  const [uploading, setUploading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);

  async function upload() {
    if (!file || uploading) return;
    setUploading(true);
    setError(null);
    const failed = ts('Could not register the app.');
    try {
      const text = await file.text();
      const type = clientFileType(text);
      // The server stores a client that no redirect mode of this server can
      // use, so the browser refuses it before registering.
      if (type && !signInRedirect(type, providers.redirects)) {
        throw new Error(
          type === OAuthClientType.web
            ? ts(
                'This server has no public URL, so it cannot sign in through a web client. Create a Desktop app client and upload its JSON instead.'
              )
            : ts('This server cannot sign in through a desktop client.')
        );
      }
      const { data, error: apiError } = await client.POST('/oauth-apps', {
        params: { query: { remoteNode: LOCAL_NODE } },
        body: {
          name: appName.trim(),
          provider: CreateOAuthAppRequestProvider.google,
          clientFile: text,
          agent,
        },
      });
      if (!mounted.current) return;
      if (apiError || !data) throw new Error(apiError?.message || failed);
      if (!fits(data, agent, providers)) {
        throw new Error(
          ts('The app was registered, but this server cannot sign in with it.')
        );
      }
      onRegistered(data);
    } catch (err) {
      if (!mounted.current) return;
      setError(err instanceof Error && err.message ? err.message : failed);
    } finally {
      if (mounted.current) setUploading(false);
    }
  }

  return (
    <ol className="list-decimal space-y-3 rounded-md border border-border p-2 pl-6">
      <li className="space-y-1">
        <p className="font-medium">{ts('Enable the APIs')}</p>
        {enableUrl ? (
          <ExternalButton href={enableUrl}>
            {ts('Enable APIs in Google Cloud')}
          </ExternalButton>
        ) : (
          <p className="text-muted-foreground">
            {ts('The chosen services need no API.')}
          </p>
        )}
      </li>
      <li className="space-y-1">
        <p className="font-medium">{ts('Set up the consent screen')}</p>
        {links?.consentScreen && (
          <ExternalButton href={links.consentScreen}>
            {ts('Open the consent screen')}
          </ExternalButton>
        )}
        <p className="rounded-md bg-warning/10 p-2 text-xs">
          {ts(
            'An app in Testing status accepts only its test users, and their sign-ins end after seven days. Publish the app to Production, or make it Internal in a Workspace organization, to avoid both.'
          )}
        </p>
        <p className="text-xs text-muted-foreground">
          {ts(
            'An app that Google has not verified shows “Google hasn’t verified this app” at sign-in. That is expected for your own app.'
          )}
        </p>
      </li>
      <li className="space-y-1">
        <p className="font-medium">{ts('Create the OAuth client')}</p>
        {links?.clients && (
          <ExternalButton href={links.clients}>
            {ts('Open Google Cloud clients')}
          </ExternalButton>
        )}
        <p>
          {wanted.clientType === OAuthClientType.web
            ? ts('Choose the application type Web application.')
            : ts(
                'Choose the application type Desktop app. This server has no public URL, so the sign-in ends on a page whose address you paste back.'
              )}
        </p>
        {wanted.redirectUri && (
          <CopyableValue
            label={ts('Redirect URI to register in the client')}
            value={wanted.redirectUri}
          />
        )}
        {agent && (
          <p>{ts('Tick “Use this client for an AI-powered agent”.')}</p>
        )}
      </li>
      <li className="space-y-1.5">
        <p className="font-medium">{ts('Upload the client JSON')}</p>
        {error && (
          <p
            role="alert"
            className="whitespace-normal break-words rounded-md bg-destructive/10 p-2 text-destructive"
          >
            {error}
          </p>
        )}
        <div className="space-y-1">
          <Label htmlFor="oauth-app-name">{ts('App name')}</Label>
          <Input
            id="oauth-app-name"
            value={appName}
            onChange={(event) => setAppName(event.target.value)}
            className="h-8"
          />
        </div>
        <div className="space-y-1">
          <Label htmlFor="oauth-client-file">{ts('Client JSON file')}</Label>
          <Input
            id="oauth-client-file"
            type="file"
            accept="application/json,.json"
            onChange={(event) => setFile(event.target.files?.[0] ?? null)}
            className="h-9"
          />
        </div>
        <Button
          size="sm"
          disabled={!file || appName.trim() === '' || uploading}
          onClick={() => void upload()}
        >
          {uploading && <Loader2 className="h-4 w-4 animate-spin" />}
          {ts('Register app')}
        </Button>
        {onCancel && (
          <Button
            size="sm"
            variant="ghost"
            disabled={uploading}
            onClick={onCancel}
          >
            {ts('Cancel')}
          </Button>
        )}
      </li>
    </ol>
  );
}

function ExternalButton({
  href,
  children,
}: {
  href: string;
  children: React.ReactNode;
}): React.ReactElement {
  return (
    <Button asChild size="sm" variant="outline">
      <a href={href} target="_blank" rel="noopener noreferrer">
        <ExternalLink className="h-3.5 w-3.5" />
        {children}
      </a>
    </Button>
  );
}
