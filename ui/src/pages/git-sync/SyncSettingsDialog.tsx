// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  CircleCheck,
  ChevronRight,
  Link2,
  Loader2,
  PlugZap,
  Save,
  Undo2,
  X,
} from 'lucide-react';
import React from 'react';
import {
  SyncAuthConfigType,
  SyncConfigResponseSource,
  type components,
} from '@/api/v1/schema';
import { InlineLoadError } from '@/components/PageStates';
import { Button } from '@/components/ui/button';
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
import { Switch } from '@/components/ui/switch';
import { Textarea } from '@/components/ui/textarea';
import { ToggleButton, ToggleGroup } from '@/components/ui/toggle-group';
import { useClient, useQuery } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nTemplate } from '@/i18n/I18nTemplate';
import { getQueryErrorMessage, getQueryErrorStatus } from '@/lib/queryErrors';
import { cn } from '@/lib/utils';
import {
  GitHubAccountField,
  GitHubRepositoryField,
  isGitHubRepository,
  type GitHubAccount,
  type GitHubAccounts,
} from './GitHubFields';

type SyncConfig = components['schemas']['SyncConfigResponse'];
type SyncConfigUpdate = components['schemas']['SyncConfigUpdateRequest'];

// The auto-sync interval that git sync uses when none is set.
const DEFAULT_INTERVAL_SECONDS = 300;
// One year. A longer interval overflows the server's timer.
const MAX_INTERVAL_SECONDS = 31_536_000;
// The status of a server that holds no connections.
const HTTP_SERVICE_UNAVAILABLE = 503;

/** A credential the server never returns: a new value, or its removal. */
type Secret = { value: string; remove: boolean };

const KEEP: Secret = { value: '', remove: false };

type Form = {
  enabled: boolean;
  repository: string;
  branch: string;
  path: string;
  pushEnabled: boolean;
  /** Null until set up: GitHub when Dagu Cloud can serve it, else token. */
  authType: SyncAuthConfigType | null;
  /** The GitHub account picked, or "" for the one the settings name. */
  accountId: string;
  token: Secret;
  sshKey: Secret;
  sshPassphrase: Secret;
  autoSync: boolean;
  onStartup: boolean;
  interval: string;
  authorName: string;
  authorEmail: string;
  inventoryPath: string;
};

type Problems = Partial<
  Record<
    'account' | 'token' | 'sshKey' | 'repository' | 'branch' | 'interval',
    string
  >
>;

// The field of each problem, in the order of the form.
const PROBLEM_FIELDS: Record<keyof Problems, string> = {
  account: 'sync-github-account',
  repository: 'sync-repository',
  branch: 'sync-branch',
  token: 'sync-token',
  sshKey: 'sync-ssh-key',
  interval: 'sync-interval',
};

function formOf(config: SyncConfig): Form {
  return {
    // The dialog opens on a sync that is off only to set it up, so saving
    // turns the sync on.
    enabled: true,
    repository: config.repository ?? '',
    branch: config.branch || 'main',
    path: config.path ?? '',
    // A first setup publishes edits, as most syncs do.
    pushEnabled: config.repository ? (config.pushEnabled ?? false) : true,
    authType: config.repository ? storedAuthType(config) : null,
    accountId: '',
    token: KEEP,
    sshKey: KEEP,
    sshPassphrase: KEEP,
    // Auto-sync with no interval pulls on no schedule.
    autoSync: !!config.autoSync?.enabled && storedInterval(config) > 0,
    onStartup: config.autoSync?.onStartup ?? false,
    interval: String(storedInterval(config) || DEFAULT_INTERVAL_SECONDS),
    authorName: config.commit?.authorName ?? '',
    authorEmail: config.commit?.authorEmail ?? '',
    inventoryPath: config.inventoryPath ?? '',
  };
}

function storedAuthType(config: SyncConfig): SyncAuthConfigType {
  switch (config.auth?.type) {
    case SyncAuthConfigType.ssh:
      return SyncAuthConfigType.ssh;
    case SyncAuthConfigType.connection:
      return SyncAuthConfigType.connection;
    default:
      return SyncAuthConfigType.token;
  }
}

/** The authentication of a sync that names its repository by URL. */
function urlAuthType(config: SyncConfig): SyncAuthConfigType {
  return config.auth?.type === SyncAuthConfigType.ssh
    ? SyncAuthConfigType.ssh
    : SyncAuthConfigType.token;
}

/** Reports whether config sets any of the options the form folds away. */
function setsMoreOptions(config: SyncConfig): boolean {
  return !!(
    config.path ||
    config.commit?.authorName ||
    config.commit?.authorEmail ||
    config.autoSync?.enabled ||
    config.autoSync?.onStartup ||
    config.inventoryPath
  );
}

/**
 * The account a form shows before one is picked: the one whose connection
 * the settings name, or the only one.
 */
function defaultAccount(
  accounts: GitHubAccount[],
  config: SyncConfig
): GitHubAccount | undefined {
  const name = config.auth?.connection;
  return (
    accounts.find((account) => name && account.connection === name) ??
    (accounts.length === 1 ? accounts[0] : undefined)
  );
}

/** Reports whether a credential has a value once the form is saved. */
function willHold(secret: Secret, stored: boolean): boolean {
  return !secret.remove && (stored || secret.value !== '');
}

/** The value to send for a credential: absent keeps the stored one. */
function secretUpdate(secret: Secret): string | undefined {
  if (secret.remove) return '';
  return secret.value === '' ? undefined : secret.value;
}

function storedInterval(config: SyncConfig): number {
  return config.autoSync?.interval ?? 0;
}

function parseInterval(text: string): number | null {
  const seconds = Number(text.trim());
  return /^[1-9]\d*$/.test(text.trim()) && seconds <= MAX_INTERVAL_SECONDS
    ? seconds
    : null;
}

/**
 * The request that saves form as authType. A sync that authenticates with
 * a GitHub account names connection, the namespace's connection to it; any
 * other drops the connection the settings named.
 */
function requestOf(
  form: Form,
  config: SyncConfig,
  authType: SyncAuthConfigType,
  connection?: string
): SyncConfigUpdate {
  const token = secretUpdate(form.token);
  const sshKey = secretUpdate(form.sshKey);
  const sshPassphrase = secretUpdate(form.sshPassphrase);
  let connectionUpdate: { connection?: string } = {};
  if (authType === SyncAuthConfigType.connection) {
    connectionUpdate = { connection };
  } else if (config.auth?.connection) {
    connectionUpdate = { connection: '' };
  }
  return {
    enabled: form.enabled,
    repository: form.repository.trim(),
    branch: form.branch.trim(),
    path: form.path.trim(),
    pushEnabled: form.pushEnabled,
    auth: {
      type: authType,
      ...connectionUpdate,
      ...(token !== undefined ? { token } : {}),
      ...(sshKey !== undefined ? { sshKey } : {}),
      ...(sshPassphrase !== undefined ? { sshPassphrase } : {}),
    },
    autoSync: {
      enabled: form.autoSync,
      onStartup: form.onStartup,
      // Without a schedule, the stored interval stays as it is.
      interval: form.autoSync
        ? (parseInterval(form.interval) ?? DEFAULT_INTERVAL_SECONDS)
        : storedInterval(config),
    },
    commit: {
      authorName: form.authorName.trim(),
      authorEmail: form.authorEmail.trim(),
    },
    inventoryPath: form.inventoryPath.trim(),
  };
}

type SyncSettingsDialogProps = {
  open: boolean;
  /** The namespace's settings as the server returned them. */
  config: SyncConfig | undefined;
  /** Why the settings could not be read. */
  configError: unknown;
  onRetry: () => void;
  remoteNode: string;
  /** The display name of the namespace the settings belong to, or empty
   * while namespaces are off. */
  namespaceName: string;
  onClose: () => void;
  onSaved: (config: SyncConfig) => void;
};

/**
 * Edits the Git sync settings of a namespace.
 * Credentials are write-only: the dialog shows only whether each is set,
 * keeps it unless the admin types a new one, and removes it on request. A
 * refused save keeps the dialog open with the server's reason.
 */
export function SyncSettingsDialog({
  open,
  config,
  configError,
  onRetry,
  remoteNode,
  namespaceName,
  onClose,
  onSaved,
}: SyncSettingsDialogProps): React.ReactElement {
  const { ts } = useI18n();
  const [saving, setSaving] = React.useState(false);
  // Settings without a repository are set up for the first time.
  const setup = !!config && !config.repository;

  let body: React.ReactNode;
  if (config) {
    body = (
      // Each opening starts again from the stored settings.
      <SettingsForm
        key={String(open)}
        config={config}
        remoteNode={remoteNode}
        saving={saving}
        setSaving={setSaving}
        onCancel={onClose}
        onSaved={onSaved}
      />
    );
  } else if (configError) {
    body = <InlineLoadError error={configError} onRetry={onRetry} />;
  } else {
    body = (
      <p role="status" className="text-sm text-muted-foreground">
        {ts('Loading the settings...')}
      </p>
    );
  }

  return (
    <Dialog open={open} onOpenChange={(next) => !next && !saving && onClose()}>
      <DialogContent
        className="max-h-[90vh] overflow-y-auto sm:max-w-xl"
        hideCloseButton={saving}
      >
        <DialogHeader>
          <DialogTitle>
            {setup ? ts('Set up Git sync') : ts('Git sync settings')}
          </DialogTitle>
          <DialogDescription>
            {namespaceName
              ? ts(
                  'Syncs the DAGs and Wiki pages of {namespace} with a Git repository. A save takes effect at once, and credentials are stored encrypted.',
                  { namespace: namespaceName }
                )
              : ts(
                  'Syncs DAGs and Wiki pages with a Git repository. A save takes effect at once, and credentials are stored encrypted.'
                )}
          </DialogDescription>
        </DialogHeader>
        {body}
      </DialogContent>
    </Dialog>
  );
}

function SettingsForm({
  config,
  remoteNode,
  saving,
  setSaving,
  onCancel,
  onSaved,
}: {
  config: SyncConfig;
  remoteNode: string;
  saving: boolean;
  setSaving: (saving: boolean) => void;
  onCancel: () => void;
  onSaved: (config: SyncConfig) => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const client = useClient();
  const [form, setForm] = React.useState<Form>(() => formOf(config));
  const [submitted, setSubmitted] = React.useState(false);
  const [error, setError] = React.useState<string | null>(null);
  const [testing, setTesting] = React.useState(false);
  const [reached, setReached] = React.useState(false);

  // git_sync in config.yaml or its environment variables set the default
  // namespace's settings, which the form then shows without letting them
  // change.
  const fromConfig = config.source === SyncConfigResponseSource.config;
  const setup = !config.repository;
  // Options most syncs leave as they are stay folded until one is set.
  const [moreOpen, setMoreOpen] = React.useState(
    () => fromConfig || setsMoreOptions(config)
  );

  // The GitHub accounts of Dagu Cloud, read again when the window regains
  // focus after one was linked in Dagu Console. A server that cannot hold
  // them, without namespaces or connections, offers no GitHub.
  const {
    data: github,
    error: githubError,
    mutate: reloadGitHub,
  } = useQuery(
    '/sync/github-accounts',
    fromConfig ? null : { params: { query: { remoteNode } } },
    { revalidateOnFocus: true }
  );
  const offersGitHub =
    getQueryErrorStatus(githubError) !== HTTP_SERVICE_UNAVAILABLE ||
    config.auth?.type === SyncAuthConfigType.connection;
  const authType =
    form.authType ??
    (github?.cloudConnected
      ? SyncAuthConfigType.connection
      : SyncAuthConfigType.token);
  // The first edit keeps the authentication shown, so that accounts read
  // later do not switch it.
  const update = (change: (prev: Form) => Form) =>
    setForm((prev) => change({ ...prev, authType: prev.authType ?? authType }));
  const set = <K extends keyof Form>(key: K, value: Form[K]) =>
    update((prev) => ({ ...prev, [key]: value }));
  const accounts = github?.accounts ?? [];
  // An account the user picked is not replaced once it is gone.
  const account = form.accountId
    ? accounts.find((item) => item.accountId === form.accountId)
    : defaultAccount(accounts, config);
  const usesGitHub = authType === SyncAuthConfigType.connection;
  // The Git URL's authentication, kept while GitHub is chosen.
  const [urlAuth, setUrlAuth] = React.useState(() => urlAuthType(config));
  const chooseGitHub = (github: boolean) => {
    if (github === usesGitHub) return;
    if (github) setUrlAuth(authType);
    set('authType', github ? SyncAuthConfigType.connection : urlAuth);
  };
  const pushRaised =
    form.pushEnabled && !(config.enabled && config.pushEnabled);
  // Without the accounts, as when Dagu Cloud does not answer, settings that
  // keep their connection and push no more than the saved sync did still
  // save.
  const keepsConnection =
    !github &&
    !form.accountId &&
    config.auth?.type === SyncAuthConfigType.connection &&
    !!config.auth.connection &&
    !pushRaised;

  const tokenSet = !!config.auth?.tokenSet;
  const sshKeySet = !!config.auth?.sshKeySet;
  const problems: Problems = {};
  if (form.enabled) {
    if (usesGitHub) {
      if (!account && !keepsConnection) {
        problems.account = ts('Choose a GitHub account.');
      } else if (!isGitHubRepository(form.repository)) {
        problems.repository = ts('Choose a repository.');
      }
    } else if (!form.repository.trim()) {
      problems.repository = ts('Enter the repository URL.');
    }
    if (!form.branch.trim()) problems.branch = ts('Enter a branch.');
    if (
      authType === SyncAuthConfigType.token &&
      !willHold(form.token, tokenSet)
    ) {
      problems.token = ts('Enter a token to sync.');
    }
    if (
      authType === SyncAuthConfigType.ssh &&
      !willHold(form.sshKey, sshKeySet)
    ) {
      problems.sshKey = ts('Paste the private key to sync.');
    }
  }
  if (form.autoSync && parseInterval(form.interval) === null) {
    problems.interval = ts(
      'Enter a whole number of seconds from 1 to {max}, which is one year.',
      { max: MAX_INTERVAL_SECONDS }
    );
  }
  const shown = submitted ? problems : {};

  const save = async (event: React.FormEvent) => {
    event.preventDefault();
    if (saving) return;
    setSubmitted(true);
    const first = (Object.keys(PROBLEM_FIELDS) as (keyof Problems)[]).find(
      (key) => problems[key]
    );
    if (first) {
      const focus = () =>
        document.getElementById(PROBLEM_FIELDS[first])?.focus();
      // The interval is among the folded options, shown once unfolded.
      if (first === 'interval' && !moreOpen) {
        setMoreOpen(true);
        setTimeout(focus);
      } else {
        focus();
      }
      return;
    }
    setSaving(true);
    setError(null);
    try {
      // The account becomes a connection of the namespace first, one that
      // writes when the sync publishes. A sync turned off asks Dagu Cloud
      // nothing: it names the account's connection, or, without one, keeps
      // the stored connection. So does a sync that keeps its connection
      // and pushes no more than the saved sync did.
      let connection: string | undefined;
      const named = keepsConnection
        ? config.auth?.connection
        : account?.connection;
      const serves =
        !form.enabled ||
        (!!named && named === config.auth?.connection && !pushRaised);
      if (usesGitHub && serves) {
        connection = named;
      } else if (usesGitHub && account) {
        const { data: connected, error: connectError } = await client.POST(
          '/sync/github-accounts/{accountId}/connection',
          {
            params: {
              path: { accountId: account.accountId },
              query: { remoteNode },
            },
            body: { write: form.pushEnabled },
          }
        );
        if (connectError || !connected) {
          setError(
            getQueryErrorMessage(connectError, ts('The request failed.'))
          );
          return;
        }
        connection = connected.connection;
      }
      const { data, error: apiError } = await client.PUT('/sync/config', {
        params: { query: { remoteNode } },
        body: requestOf(form, config, authType, connection),
      });
      if (apiError || !data) {
        setError(getQueryErrorMessage(apiError, ts('The request failed.')));
        return;
      }
      onSaved(data);
    } catch (err) {
      setError(getQueryErrorMessage(err, ts('The request failed.')));
    } finally {
      setSaving(false);
    }
  };

  // Tests the saved settings, not the changes in the form.
  const testConnection = async () => {
    setTesting(true);
    setReached(false);
    setError(null);
    try {
      const { data, error: apiError } = await client.POST(
        '/sync/test-connection',
        { params: { query: { remoteNode } } }
      );
      if (apiError || !data) {
        setError(getQueryErrorMessage(apiError, ts('The request failed.')));
      } else if (data.success) {
        setReached(true);
      } else {
        setError(data.error || ts('The request failed.'));
      }
    } catch (err) {
      setError(getQueryErrorMessage(err, ts('The request failed.')));
    } finally {
      setTesting(false);
    }
  };

  const branchField = (
    <TextField
      id="sync-branch"
      label={ts('Branch')}
      value={form.branch}
      onChange={(value) => set('branch', value)}
      problem={shown.branch}
      mono
    />
  );

  return (
    <form onSubmit={save} noValidate>
      {fromConfig && (
        <p
          role="note"
          className="mb-5 rounded-md bg-muted p-3 text-sm text-muted-foreground"
        >
          <I18nTemplate
            text="{setting} in the server’s {file} or the {variables} environment variables set these settings. Change them there, or remove them to set them here."
            values={{
              setting: <code className="text-xs">git_sync</code>,
              file: <code className="text-xs">config.yaml</code>,
              variables: <code className="text-xs">DAGU_GITSYNC_*</code>,
            }}
          />
        </p>
      )}
      <fieldset className="space-y-5" disabled={saving || fromConfig}>
        <div className="space-y-3">
          {offersGitHub && (
            <ToggleGroup aria-label={ts('Repository source')}>
              <ToggleButton
                value="github"
                groupValue={usesGitHub ? 'github' : 'url'}
                onClick={() => chooseGitHub(true)}
              >
                GitHub
              </ToggleButton>
              <ToggleButton
                value="url"
                groupValue={usesGitHub ? 'github' : 'url'}
                onClick={() => chooseGitHub(false)}
              >
                {ts('Git URL')}
              </ToggleButton>
            </ToggleGroup>
          )}
          {usesGitHub ? (
            <>
              <GitHubAccountField
                github={github}
                error={githubError}
                onRetry={() => void reloadGitHub()}
                account={account}
                onChange={(value) =>
                  // Another account reaches other repositories.
                  update((prev) =>
                    value === account?.accountId
                      ? prev
                      : { ...prev, accountId: value, repository: '' }
                  )
                }
                problem={shown.account}
              />
              {account && github && (
                <GitHubRepositoryField
                  key={account.accountId}
                  remoteNode={remoteNode}
                  account={account}
                  consoleUrl={github.consoleUrl}
                  repository={form.repository}
                  onPick={(repo) =>
                    update((prev) => ({
                      ...prev,
                      repository: repo.url,
                      branch: repo.defaultBranch,
                    }))
                  }
                  problem={shown.repository}
                />
              )}
              <div className="grid gap-3 sm:grid-cols-2">{branchField}</div>
            </>
          ) : (
            <>
              <div className="grid items-start gap-3 sm:grid-cols-[1fr_11rem]">
                <TextField
                  id="sync-repository"
                  label={ts('Repository URL')}
                  value={form.repository}
                  onChange={(value) => set('repository', value)}
                  placeholder="https://github.com/acme/dags.git"
                  problem={shown.repository}
                  mono
                />
                {branchField}
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="sync-auth" className="text-sm">
                  {ts('Authentication')}
                </Label>
                <Select
                  value={authType}
                  onValueChange={(value) =>
                    set('authType', value as SyncAuthConfigType)
                  }
                  disabled={saving}
                >
                  <SelectTrigger
                    id="sync-auth"
                    size="sm"
                    className="h-7 w-full"
                  >
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value={SyncAuthConfigType.token}>
                      {ts('Access token over HTTPS')}
                    </SelectItem>
                    <SelectItem value={SyncAuthConfigType.ssh}>
                      {ts('SSH key')}
                    </SelectItem>
                  </SelectContent>
                </Select>
              </div>
              {authType === SyncAuthConfigType.ssh ? (
                <>
                  <SecretField
                    id="sync-ssh-key"
                    label={ts('SSH private key')}
                    stored={sshKeySet}
                    secret={form.sshKey}
                    onChange={(value) => set('sshKey', value)}
                    problem={shown.sshKey}
                    multiline
                  />
                  <SecretField
                    id="sync-ssh-passphrase"
                    label={ts('Passphrase of the SSH key')}
                    stored={!!config.auth?.sshPassphraseSet}
                    secret={form.sshPassphrase}
                    onChange={(value) => set('sshPassphrase', value)}
                  />
                </>
              ) : (
                <SecretField
                  id="sync-token"
                  label={ts('Token')}
                  stored={tokenSet}
                  secret={form.token}
                  onChange={(value) => set('token', value)}
                  problem={shown.token}
                />
              )}
            </>
          )}
        </div>

        <ToggleRow
          id="sync-push"
          label={ts('Publish edits made in Dagu to the repository')}
          hint={ts(
            'Off makes the DAGs read-only here: they change only in the repository.'
          )}
          checked={form.pushEnabled}
          onChange={(value) => set('pushEnabled', value)}
        />

        <div className="space-y-3">
          <Button
            type="button"
            variant="ghost"
            size="xs"
            className="-ml-2"
            aria-expanded={moreOpen}
            aria-controls="sync-more-options"
            onClick={() => setMoreOpen(!moreOpen)}
          >
            <ChevronRight
              className={cn(
                'h-3 w-3 transition-transform',
                moreOpen && 'rotate-90'
              )}
            />
            {ts('More options')}
          </Button>
          {moreOpen && (
            <div id="sync-more-options" className="space-y-5">
              <TextField
                id="sync-path"
                label={ts('Folder in the repository')}
                value={form.path}
                onChange={(value) => set('path', value)}
                hint={ts('Empty syncs the whole repository.')}
                mono
              />
              <div className="grid gap-3 sm:grid-cols-2">
                <TextField
                  id="sync-author-name"
                  label={ts('Commit author name')}
                  value={form.authorName}
                  onChange={(value) => set('authorName', value)}
                  placeholder="Dagu"
                />
                <TextField
                  id="sync-author-email"
                  label={ts('Commit author email')}
                  value={form.authorEmail}
                  onChange={(value) => set('authorEmail', value)}
                  placeholder="dagu@localhost"
                  type="email"
                />
              </div>
              <fieldset className="space-y-3">
                <legend className="mb-3 text-sm font-medium">
                  {ts('Auto-sync')}
                </legend>
                <ToggleRow
                  id="sync-auto"
                  label={ts('Pull from the repository on a schedule')}
                  checked={form.autoSync}
                  onChange={(value) => set('autoSync', value)}
                />
                {form.autoSync && (
                  <div className="grid gap-3 pl-11 sm:grid-cols-2">
                    <TextField
                      id="sync-interval"
                      label={ts('Interval in seconds')}
                      value={form.interval}
                      onChange={(value) => set('interval', value)}
                      problem={shown.interval}
                      inputMode="numeric"
                    />
                  </div>
                )}
                <ToggleRow
                  id="sync-on-startup"
                  label={ts('Pull when the server starts')}
                  checked={form.onStartup}
                  onChange={(value) => set('onStartup', value)}
                />
              </fieldset>
              <TextField
                id="sync-inventory"
                label={ts('Node inventory file')}
                value={form.inventoryPath}
                onChange={(value) => set('inventoryPath', value)}
                hint={ts(
                  'Path from the repository root of a JSON file of node inventories that each pull applies. Empty leaves the inventories alone.'
                )}
                mono
              />
            </div>
          )}
        </div>

        {!setup && (
          <ToggleRow
            id="sync-enabled"
            label={ts('Sync with a Git repository')}
            hint={ts('Off keeps the settings and stops pulls and publishes.')}
            checked={form.enabled}
            onChange={(value) => set('enabled', value)}
          />
        )}

        {error && (
          <div
            role="alert"
            className="whitespace-pre-wrap break-words rounded-md bg-destructive/10 p-3 text-sm text-destructive"
          >
            {error}
          </div>
        )}
        {reached && (
          <p
            role="status"
            className="flex items-center gap-2 text-sm text-muted-foreground"
          >
            <CircleCheck className="h-4 w-4 text-success" aria-hidden />
            {ts('The saved settings reach the repository.')}
          </p>
        )}
      </fieldset>
      <DialogFooter className="mt-5">
        {!setup && (
          <Button
            type="button"
            variant="outline"
            className="sm:mr-auto"
            disabled={saving || testing}
            onClick={testConnection}
          >
            {testing ? (
              <Loader2 className="h-4 w-4 animate-spin" />
            ) : (
              <PlugZap className="h-4 w-4" />
            )}
            {ts('Test connection')}
          </Button>
        )}
        {!fromConfig && (
          <>
            <Button
              type="button"
              variant="ghost"
              disabled={saving}
              onClick={onCancel}
            >
              <X className="h-4 w-4" />
              {ts('Cancel')}
            </Button>
            <Button type="submit" variant="primary" disabled={saving}>
              {saving ? (
                <Loader2 className="h-4 w-4 animate-spin" />
              ) : setup ? (
                <Link2 className="h-4 w-4" />
              ) : (
                <Save className="h-4 w-4" />
              )}
              {saving
                ? setup
                  ? ts('Connecting…')
                  : ts('Saving...')
                : setup
                  ? ts('Connect')
                  : ts('Save')}
            </Button>
          </>
        )}
      </DialogFooter>
    </form>
  );
}

function ToggleRow({
  id,
  label,
  hint,
  checked,
  onChange,
}: {
  id: string;
  label: string;
  hint?: string;
  checked: boolean;
  onChange: (checked: boolean) => void;
}): React.ReactElement {
  const hintId = `${id}-hint`;
  return (
    <div className="flex items-start gap-2">
      <Switch
        id={id}
        checked={checked}
        onCheckedChange={onChange}
        aria-describedby={hint ? hintId : undefined}
      />
      <div className="space-y-0.5">
        <Label htmlFor={id} className="cursor-pointer text-sm">
          {label}
        </Label>
        {hint && (
          <p id={hintId} className="text-xs text-muted-foreground">
            {hint}
          </p>
        )}
      </div>
    </div>
  );
}

function FieldNote({
  id,
  problem,
  hint,
}: {
  id: string;
  problem?: string;
  hint?: string | null;
}): React.ReactElement | null {
  const note = problem ?? hint;
  if (!note) return null;
  return (
    <p
      id={id}
      className={
        problem ? 'text-xs text-destructive' : 'text-xs text-muted-foreground'
      }
    >
      {note}
    </p>
  );
}

function TextField({
  id,
  label,
  value,
  onChange,
  placeholder,
  hint,
  problem,
  mono,
  type = 'text',
  inputMode,
}: {
  id: string;
  label: string;
  value: string;
  onChange: (value: string) => void;
  placeholder?: string;
  hint?: string;
  problem?: string;
  mono?: boolean;
  type?: string;
  inputMode?: React.HTMLAttributes<HTMLInputElement>['inputMode'];
}): React.ReactElement {
  const noteId = `${id}-note`;
  return (
    <div className="space-y-1.5">
      <Label htmlFor={id} className="text-sm">
        {label}
      </Label>
      <Input
        id={id}
        type={type}
        value={value}
        onChange={(event) => onChange(event.target.value)}
        placeholder={placeholder}
        inputMode={inputMode}
        autoComplete="off"
        spellCheck={false}
        className={mono ? 'h-8 font-mono' : 'h-8'}
        aria-invalid={problem ? true : undefined}
        aria-describedby={problem || hint ? noteId : undefined}
      />
      <FieldNote id={noteId} problem={problem} hint={hint} />
    </div>
  );
}

/**
 * A write-only credential. A stored one stays unless the admin types a new
 * one or removes it.
 */
function SecretField({
  id,
  label,
  stored,
  secret,
  onChange,
  problem,
  multiline,
}: {
  id: string;
  label: string;
  /** Whether the server holds a value. */
  stored: boolean;
  secret: Secret;
  onChange: (secret: Secret) => void;
  problem?: string;
  multiline?: boolean;
}): React.ReactElement {
  const { ts } = useI18n();
  const noteId = `${id}-note`;
  let hint: string | null = null;
  if (secret.remove) {
    hint = ts('Removed when you save, unless you enter a new one.');
  } else if (stored) {
    hint = ts('Set. Leave it empty to keep it, or enter a new one.');
  }
  const input = {
    id,
    value: secret.value,
    autoComplete: 'off',
    spellCheck: false,
    'aria-invalid': problem ? true : undefined,
    'aria-describedby': problem || hint ? noteId : undefined,
    onChange: (
      event: React.ChangeEvent<HTMLInputElement | HTMLTextAreaElement>
    ) => onChange({ value: event.target.value, remove: false }),
  };
  return (
    <div className="space-y-1.5">
      <div className="flex min-h-7 items-center justify-between gap-2">
        <Label htmlFor={id} className="text-sm">
          {label}
        </Label>
        {stored &&
          (secret.remove ? (
            <Button
              type="button"
              variant="ghost"
              size="xs"
              onClick={() => onChange(KEEP)}
            >
              <Undo2 className="h-3 w-3" />
              {ts('Keep it')}
            </Button>
          ) : (
            <Button
              type="button"
              variant="ghost"
              size="xs"
              className="text-destructive"
              aria-label={ts('Remove the stored {credential}', {
                credential: label,
              })}
              onClick={() => onChange({ value: '', remove: true })}
            >
              <X className="h-3 w-3" />
              {ts('Remove')}
            </Button>
          ))}
      </div>
      {multiline ? (
        <Textarea
          {...input}
          rows={4}
          className="font-mono text-xs"
          placeholder={
            stored ? '••••••••' : '-----BEGIN OPENSSH PRIVATE KEY-----'
          }
        />
      ) : (
        <Input
          {...input}
          type="password"
          autoComplete="new-password"
          className="h-8"
          placeholder={stored ? '••••••••' : undefined}
        />
      )}
      <FieldNote id={noteId} problem={problem} hint={hint} />
    </div>
  );
}
