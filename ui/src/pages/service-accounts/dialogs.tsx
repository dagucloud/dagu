// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { useContext, useId, useState } from 'react';
import {
  APIKeyAllowedSurfaces,
  components,
  CreateServiceAccountKeyRequestAllowedSurfaces,
  UpdateServiceAccountKeyRequestAllowedSurfaces,
} from '@/api/v1/schema';
import { Button } from '@/components/ui/button';
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { AppBarContext } from '@/contexts/AppBarContext';
import { useIsAdmin } from '@/contexts/AuthContext';
import { useNamespaces } from '@/contexts/NamespaceContext';
import { useClient } from '@/hooks/api';
import { I18nProps } from '@/i18n/I18nProps';
import { I18nText } from '@/i18n/I18nText';
import { I18nTemplate } from '@/i18n/I18nTemplate';
import { useI18n } from '@/i18n/I18nProvider';
import dayjs from '@/lib/dayjs';
import {
  AccessFields,
  accessDraftOf,
  accessError,
  accessPayload,
  CreatedKeyDialog,
  DEFAULT_SURFACES,
  SurfaceFields,
  surfaceLabel,
  type AccessDraft,
} from '../api-keys/keyForm';
import { orFailure, refusalMessage, type ServiceAccount } from './shared';

type APIKey = components['schemas']['APIKey'];

/** The parts of a form dialog the dialogs share. */
function FormDialog({
  title,
  error,
  saving,
  submitText,
  canSubmit,
  onSubmit,
  onClose,
  children,
}: {
  title: string;
  error: string | null;
  saving: boolean;
  submitText: string;
  canSubmit: boolean;
  onSubmit: () => void;
  onClose: () => void;
  children: React.ReactNode;
}) {
  const { ts } = useI18n();
  // A pending request keeps the dialog open: its answer may hold the only
  // copy of a new key's secret.
  const close = () => {
    if (!saving) onClose();
  };
  return (
    <Dialog open onOpenChange={close}>
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>
            <I18nText text={title} />
          </DialogTitle>
        </DialogHeader>
        <form
          onSubmit={(e) => {
            e.preventDefault();
            // The dialog may open from inside another form, such as the API
            // key form; its submit must not submit that form too.
            e.stopPropagation();
            onSubmit();
          }}
        >
          <div className="space-y-4 py-4">
            {error && (
              <div
                role="alert"
                className="p-3 text-sm text-destructive bg-destructive/10 rounded-md"
              >
                {ts(error)}
              </div>
            )}
            {children}
          </div>
          <DialogFooter>
            <Button
              type="button"
              variant="outline"
              onClick={close}
              disabled={saving}
            >
              <I18nText text={'Cancel'} />
            </Button>
            <Button
              type="submit"
              variant="primary"
              disabled={saving || !canSubmit}
            >
              <I18nText text={saving ? 'Saving...' : submitText} />
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

/** The name and description fields the dialogs share. */
function NameFields({
  name,
  description,
  onName,
  onDescription,
}: {
  name: string;
  description: string;
  onName: (value: string) => void;
  onDescription: (value: string) => void;
}) {
  // The account dialog can open over the API key form, which has fields of
  // the same names, so each instance has its own ids.
  const id = useId();
  return (
    <>
      <div className="space-y-2">
        <Label htmlFor={`${id}-name`}>
          <I18nText text={'Name'} />
        </Label>
        <Input
          id={`${id}-name`}
          value={name}
          onChange={(e) => onName(e.target.value)}
          required
        />
      </div>
      <div className="space-y-2">
        <Label htmlFor={`${id}-description`}>
          <I18nText text={'Description (optional)'} />
        </Label>
        <I18nProps>
          <Input
            id={`${id}-description`}
            value={description}
            onChange={(e) => onDescription(e.target.value)}
            placeholder="Used for CI/CD pipeline"
          />
        </I18nProps>
      </div>
    </>
  );
}

/**
 * Creates a service account, or edits the name, description, and access of
 * one. Calls onSaved with the account the server answers, and onGone with the
 * refusal when the server no longer finds the account.
 */
export function AccountDialog({
  account,
  onClose,
  onSaved,
  onGone,
}: {
  account?: ServiceAccount;
  onClose: () => void;
  onSaved: (account: ServiceAccount) => void;
  onGone?: (message: string) => void;
}) {
  const client = useClient();
  const { t } = useI18n();
  const isAdmin = useIsAdmin();
  const { enabled: namespacesOn } = useNamespaces();
  const remoteNode = useContext(AppBarContext).selectedRemoteNode || 'local';
  const [name, setName] = useState(account?.name ?? '');
  const [description, setDescription] = useState(account?.description ?? '');
  const [access, setAccess] = useState<AccessDraft>(() =>
    accessDraftOf(account, isAdmin)
  );
  const [error, setError] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);

  const submit = async () => {
    const invalid = accessError(
      access,
      namespacesOn,
      t('common.needRole'),
      account
    );
    if (invalid) {
      setError(invalid);
      return;
    }
    setSaving(true);
    setError(null);
    const fields = {
      name,
      description,
      ...accessPayload(access, namespacesOn, account),
    };
    const result = await orFailure(
      account
        ? client.PATCH('/service-accounts/{serviceAccountId}', {
            params: {
              path: { serviceAccountId: account.id },
              query: { remoteNode },
            },
            body: fields,
          })
        : client.POST('/service-accounts', {
            params: { query: { remoteNode } },
            body: {
              ...fields,
              role: fields.role ?? access.role,
              description: description || undefined,
            },
          })
    );
    setSaving(false);
    if (!result.data) {
      const message = refusalMessage(result, 'account');
      setError(message);
      if (result.response.status === 404) onGone?.(message);
      return;
    }
    onSaved(result.data.serviceAccount);
  };

  return (
    <FormDialog
      title={account ? 'Edit service account' : 'Create service account'}
      error={error}
      saving={saving}
      submitText={account ? 'Save changes' : 'Create account'}
      canSubmit={name.trim() !== ''}
      onSubmit={() => void submit()}
      onClose={onClose}
    >
      <NameFields
        name={name}
        description={description}
        onName={setName}
        onDescription={setDescription}
      />
      <AccessFields value={access} onChange={setAccess} />
    </FormDialog>
  );
}

/**
 * Creates a key of a service account and shows its secret once, or edits the
 * name, description, and surfaces of one. Calls onSaved after a change, and
 * onGone with the refusal when the server no longer finds the key or its
 * account.
 */
export function KeyDialog({
  accountId,
  apiKey,
  onClose,
  onSaved,
  onGone,
}: {
  accountId: string;
  apiKey?: APIKey;
  onClose: () => void;
  onSaved: () => void;
  onGone?: (message: string) => void;
}) {
  const client = useClient();
  const remoteNode = useContext(AppBarContext).selectedRemoteNode || 'local';
  const [name, setName] = useState(apiKey?.name ?? '');
  const [description, setDescription] = useState(apiKey?.description ?? '');
  const [surfaces, setSurfaces] = useState<APIKeyAllowedSurfaces[]>(
    apiKey?.allowedSurfaces?.length ? apiKey.allowedSurfaces : DEFAULT_SURFACES
  );
  const [secret, setSecret] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);

  const submit = async () => {
    if (surfaces.length === 0) {
      setError('Select at least one accepted surface');
      return;
    }
    setSaving(true);
    setError(null);
    // Each request names its own surface enum; the values are the same.
    const allowedSurfaces = surfaces as string[];
    const params = {
      path: { serviceAccountId: accountId },
      query: { remoteNode },
    };
    if (apiKey) {
      const result = await orFailure(
        client.PATCH('/service-accounts/{serviceAccountId}/keys/{keyId}', {
          params: { ...params, path: { ...params.path, keyId: apiKey.id } },
          body: {
            name,
            description,
            allowedSurfaces:
              allowedSurfaces as UpdateServiceAccountKeyRequestAllowedSurfaces[],
          },
        })
      );
      setSaving(false);
      if (!result.data) {
        const message = refusalMessage(result, 'key');
        setError(message);
        if (result.response.status === 404) onGone?.(message);
        return;
      }
      onSaved();
      return;
    }
    const result = await orFailure(
      client.POST('/service-accounts/{serviceAccountId}/keys', {
        params,
        body: {
          name,
          description: description || undefined,
          allowedSurfaces:
            allowedSurfaces as CreateServiceAccountKeyRequestAllowedSurfaces[],
        },
      })
    );
    setSaving(false);
    if (!result.data) {
      const message = refusalMessage(result, 'key');
      setError(message);
      if (result.response.status === 404) onGone?.(message);
      return;
    }
    setSecret(result.data.key);
  };

  if (secret) {
    return (
      <CreatedKeyDialog secret={secret} surfaces={surfaces} onDone={onSaved} />
    );
  }
  return (
    <FormDialog
      title={apiKey ? 'Edit API Key' : 'Create API Key'}
      error={error}
      saving={saving}
      submitText={apiKey ? 'Save changes' : 'Create key'}
      canSubmit={name.trim() !== ''}
      onSubmit={() => void submit()}
      onClose={onClose}
    >
      <NameFields
        name={name}
        description={description}
        onName={setName}
        onDescription={setDescription}
      />
      <SurfaceFields value={surfaces} onChange={setSurfaces} />
    </FormDialog>
  );
}

/** How long a rotated key keeps working unless the operator picks a time. */
const ROTATION_GRACE_DAYS = 7;

/** The value format of a datetime-local input, in the browser's zone. */
const TIME_INPUT_FORMAT = 'YYYY-MM-DDTHH:mm';

/** The longest key name the API accepts. */
const KEY_NAME_MAX = 100;

/** The default name of a rotated key: the old name, dated today. */
function rotatedName(name: string): string {
  const date = `-${dayjs().format('YYYYMMDD')}`;
  // A key rotated before carries a date already; it is replaced, not added.
  const base = name.replace(/-\d{8}$/, '');
  return base.slice(0, KEY_NAME_MAX - date.length) + date;
}

/**
 * Rotates a key of a service account: creates a key with its surfaces, then
 * sets the old key to expire, never later than it already does. Shows the new
 * secret once, and says so when the old key's expiry could not be set. Calls
 * onDone once the secret is closed, and onGone with the refusal when the
 * server no longer finds the account.
 */
export function RotateKeyDialog({
  accountId,
  apiKey,
  onClose,
  onDone,
  onGone,
}: {
  accountId: string;
  apiKey: APIKey;
  onClose: () => void;
  onDone: () => void;
  onGone?: (message: string) => void;
}) {
  const client = useClient();
  const remoteNode = useContext(AppBarContext).selectedRemoteNode || 'local';
  const id = useId();
  const [name, setName] = useState(() => rotatedName(apiKey.name));
  const [description, setDescription] = useState(apiKey.description ?? '');
  // The default instant is kept, so an untouched field sends it exactly:
  // a local time read back from the field is ambiguous in a repeated hour.
  const [suggested] = useState(() => {
    const grace = dayjs().add(ROTATION_GRACE_DAYS, 'day');
    const current = apiKey.expiresAt ? dayjs(apiKey.expiresAt) : undefined;
    const instant = current?.isBefore(grace) ? current : grace;
    return { value: instant.format(TIME_INPUT_FORMAT), at: instant.valueOf() };
  });
  const [expiresAt, setExpiresAt] = useState(suggested.value);
  const [created, setCreated] = useState<{
    secret: string;
    // set: the old key now expires; refused: the server refused, so it
    // keeps its expiry; unknown: no answer came, so either may be true.
    expiry: 'set' | 'refused' | 'unknown';
  } | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);

  const submit = async () => {
    // A datetime-local value has no offset, so it reads as local time.
    const until =
      expiresAt === suggested.value ? suggested.at : Date.parse(expiresAt);
    if (!Number.isFinite(until) || until <= Date.now()) {
      setError('Pick a time in the future for the old key to expire.');
      return;
    }
    if (apiKey.expiresAt && until > Date.parse(apiKey.expiresAt)) {
      setError('The old key cannot expire later than it already does.');
      return;
    }
    setSaving(true);
    setError(null);
    const params = {
      path: { serviceAccountId: accountId },
      query: { remoteNode },
    };
    // The page may be stale: another session may have shortened the old
    // key's expiry or expired it. Setting a later time would bring it back,
    // so the stored key decides before anything changes.
    const read = await orFailure(
      client.GET('/service-accounts/{serviceAccountId}', { params })
    );
    const stored = read.data?.apiKeys.find((key) => key.id === apiKey.id);
    const refusal = !read.data
      ? refusalMessage(read, 'key')
      : !stored
        ? refusalMessage({ response: { ok: false, status: 404 } }, 'key')
        : stored.expired
          ? 'The old key has expired. Create a new key instead.'
          : stored.expiresAt && until > Date.parse(stored.expiresAt)
            ? 'The old key cannot expire later than it already does.'
            : null;
    if (refusal) {
      setSaving(false);
      setError(refusal);
      if (read.response.status === 404 || (read.data && !stored)) {
        onGone?.(refusal);
      }
      return;
    }
    // Each request names its own surface enum; the values are the same.
    const allowedSurfaces = apiKey.allowedSurfaces as string[];
    const result = await orFailure(
      client.POST('/service-accounts/{serviceAccountId}/keys', {
        params,
        body: {
          name,
          description: description || undefined,
          allowedSurfaces:
            allowedSurfaces as CreateServiceAccountKeyRequestAllowedSurfaces[],
        },
      })
    );
    if (!result.data) {
      setSaving(false);
      const message = refusalMessage(result, 'key');
      setError(message);
      if (result.response.status === 404) onGone?.(message);
      return;
    }
    // The new key stays whatever this answers; the secret then says whether
    // the old key was set to expire.
    const expiry = await orFailure(
      client.PATCH('/service-accounts/{serviceAccountId}/keys/{keyId}', {
        params: { ...params, path: { ...params.path, keyId: apiKey.id } },
        body: { expiresAt: new Date(until).toISOString() },
      })
    );
    setSaving(false);
    setCreated({
      secret: result.data.key,
      // Only a refusal (4xx) is known to leave the old expiry; with no
      // answer or a server or proxy failure, the update may have applied.
      expiry: expiry.response.ok
        ? 'set'
        : expiry.response.status >= 400 && expiry.response.status < 500
          ? 'refused'
          : 'unknown',
    });
  };

  if (created) {
    return (
      <CreatedKeyDialog
        secret={created.secret}
        surfaces={apiKey.allowedSurfaces}
        warning={
          created.expiry === 'set'
            ? undefined
            : created.expiry === 'refused'
              ? 'The old key was not set to expire. It keeps its previous expiry. Delete it once the new key is in use.'
              : "No answer came when setting the old key's expiry, so it may or may not expire. Check the old key, and delete it once the new key is in use."
        }
        onDone={onDone}
      />
    );
  }
  return (
    <FormDialog
      title="Rotate API Key"
      error={error}
      saving={saving}
      submitText="Rotate"
      canSubmit={name.trim() !== '' && expiresAt !== ''}
      onSubmit={() => void submit()}
      onClose={onClose}
    >
      <p className="text-sm text-muted-foreground">
        <I18nTemplate
          text={
            'Creates a key with the surfaces of "{name}": {surfaces}. Both keys work until the old one expires.'
          }
          values={{
            name: apiKey.name,
            surfaces: apiKey.allowedSurfaces.map(surfaceLabel).join(', '),
          }}
        />
      </p>
      <NameFields
        name={name}
        description={description}
        onName={setName}
        onDescription={setDescription}
      />
      <div className="space-y-2">
        <Label htmlFor={`${id}-expires`}>
          <I18nText text={'Old key expires'} />
        </Label>
        <Input
          id={`${id}-expires`}
          type="datetime-local"
          value={expiresAt}
          onChange={(e) => setExpiresAt(e.target.value)}
          required
        />
      </div>
    </FormDialog>
  );
}
