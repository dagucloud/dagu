// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { Loader2, Save, Undo2, X } from 'lucide-react';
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
import { useClient } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nTemplate } from '@/i18n/I18nTemplate';
import { getQueryErrorMessage } from '@/lib/queryErrors';

type SyncConfig = components['schemas']['SyncConfigResponse'];
type SyncConfigUpdate = components['schemas']['SyncConfigUpdateRequest'];

// The auto-sync interval that git sync uses when none is set.
const DEFAULT_INTERVAL_SECONDS = 300;
// One year. A longer interval overflows the server's timer.
const MAX_INTERVAL_SECONDS = 31_536_000;

/** A credential the server never returns: a new value, or its removal. */
type Secret = { value: string; remove: boolean };

const KEEP: Secret = { value: '', remove: false };

type Form = {
  enabled: boolean;
  repository: string;
  branch: string;
  path: string;
  pushEnabled: boolean;
  authType: SyncAuthConfigType;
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
  Record<'repository' | 'branch' | 'token' | 'sshKey' | 'interval', string>
>;

// The field of each problem, in the order of the form.
const PROBLEM_FIELDS: Record<keyof Problems, string> = {
  repository: 'sync-repository',
  branch: 'sync-branch',
  token: 'sync-token',
  sshKey: 'sync-ssh-key',
  interval: 'sync-interval',
};

function formOf(config: SyncConfig): Form {
  return {
    // Settings without a repository are set up for the first time.
    enabled: config.enabled || !config.repository,
    repository: config.repository ?? '',
    branch: config.branch || 'main',
    path: config.path ?? '',
    pushEnabled: config.pushEnabled ?? false,
    // Settings never saved have no type yet.
    authType:
      config.auth?.type === SyncAuthConfigType.ssh
        ? SyncAuthConfigType.ssh
        : SyncAuthConfigType.token,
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

function requestOf(form: Form, config: SyncConfig): SyncConfigUpdate {
  const token = secretUpdate(form.token);
  const sshKey = secretUpdate(form.sshKey);
  const sshPassphrase = secretUpdate(form.sshPassphrase);
  return {
    enabled: form.enabled,
    repository: form.repository.trim(),
    branch: form.branch.trim(),
    path: form.path.trim(),
    pushEnabled: form.pushEnabled,
    auth: {
      type: form.authType,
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
  /** The project's settings as the server returned them. */
  config: SyncConfig | undefined;
  /** Why the settings could not be read. */
  configError: unknown;
  onRetry: () => void;
  remoteNode: string;
  /** The display name of the project the settings belong to, or empty
   * while projects are off. */
  projectName: string;
  onClose: () => void;
  onSaved: (config: SyncConfig) => void;
};

/**
 * Edits the Git sync settings of a project.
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
  projectName,
  onClose,
  onSaved,
}: SyncSettingsDialogProps): React.ReactElement {
  const { ts } = useI18n();
  const [saving, setSaving] = React.useState(false);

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
          <DialogTitle>{ts('Git sync settings')}</DialogTitle>
          <DialogDescription>
            {projectName
              ? ts(
                  'Syncs the DAGs and Wiki pages of {project} with a Git repository. A save takes effect at once, and credentials are stored encrypted.',
                  { project: projectName }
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

  const set = <K extends keyof Form>(key: K, value: Form[K]) =>
    setForm((prev) => ({ ...prev, [key]: value }));

  const tokenSet = !!config.auth?.tokenSet;
  const sshKeySet = !!config.auth?.sshKeySet;
  const problems: Problems = {};
  if (form.enabled) {
    if (!form.repository.trim()) {
      problems.repository = ts('Enter the repository URL.');
    }
    if (!form.branch.trim()) problems.branch = ts('Enter a branch.');
    if (
      form.authType === SyncAuthConfigType.token &&
      !willHold(form.token, tokenSet)
    ) {
      problems.token = ts('Enter a token to sync.');
    }
    if (
      form.authType === SyncAuthConfigType.ssh &&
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
      document.getElementById(PROBLEM_FIELDS[first])?.focus();
      return;
    }
    setSaving(true);
    setError(null);
    try {
      const { data, error: apiError } = await client.PUT('/sync/config', {
        params: { query: { remoteNode } },
        body: requestOf(form, config),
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

  // git_sync in config.yaml or its environment variables set the default
  // project's settings, which the form then shows without letting them
  // change.
  const fromConfig = config.source === SyncConfigResponseSource.config;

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
        <ToggleRow
          id="sync-enabled"
          label={ts('Sync with a Git repository')}
          hint={ts('Off keeps the settings and stops pulls and publishes.')}
          checked={form.enabled}
          onChange={(value) => set('enabled', value)}
        />

        <div className="space-y-3">
          <TextField
            id="sync-repository"
            label={ts('Repository')}
            value={form.repository}
            onChange={(value) => set('repository', value)}
            placeholder="https://github.com/acme/dags.git"
            problem={shown.repository}
            mono
          />
          <div className="grid gap-3 sm:grid-cols-2">
            <TextField
              id="sync-branch"
              label={ts('Branch')}
              value={form.branch}
              onChange={(value) => set('branch', value)}
              problem={shown.branch}
              mono
            />
            <TextField
              id="sync-path"
              label={ts('Folder in the repository')}
              value={form.path}
              onChange={(value) => set('path', value)}
              hint={ts('Empty syncs the whole repository.')}
              mono
            />
          </div>
        </div>

        <fieldset className="space-y-3">
          <legend className="mb-3 text-sm font-medium">
            {ts('Authentication')}
          </legend>
          <Select
            value={form.authType}
            onValueChange={(value) =>
              set('authType', value as SyncAuthConfigType)
            }
            disabled={saving}
          >
            <SelectTrigger
              size="sm"
              className="h-7 w-full"
              aria-label={ts('Authentication')}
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
          {form.authType === SyncAuthConfigType.token ? (
            <SecretField
              id="sync-token"
              label={ts('Token')}
              stored={tokenSet}
              secret={form.token}
              onChange={(value) => set('token', value)}
              problem={shown.token}
            />
          ) : (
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
          )}
        </fieldset>

        <fieldset className="space-y-3">
          <legend className="mb-3 text-sm font-medium">
            {ts('Publishing')}
          </legend>
          <ToggleRow
            id="sync-push"
            label={ts('Publish edits made in Dagu to the repository')}
            hint={ts(
              'Off makes the DAGs read-only here: they change only in the repository.'
            )}
            checked={form.pushEnabled}
            onChange={(value) => set('pushEnabled', value)}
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
        </fieldset>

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

        {error && (
          <div
            role="alert"
            className="whitespace-pre-wrap break-words rounded-md bg-destructive/10 p-3 text-sm text-destructive"
          >
            {error}
          </div>
        )}
        {!fromConfig && (
          <DialogFooter>
            <Button type="button" variant="ghost" onClick={onCancel}>
              <X className="h-4 w-4" />
              {ts('Cancel')}
            </Button>
            <Button type="submit" variant="primary">
              {saving ? (
                <Loader2 className="h-4 w-4 animate-spin" />
              ) : (
                <Save className="h-4 w-4" />
              )}
              {saving ? ts('Saving...') : ts('Save')}
            </Button>
          </DialogFooter>
        )}
      </fieldset>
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
