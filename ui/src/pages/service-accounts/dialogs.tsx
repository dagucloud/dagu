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
import { useProjects } from '@/contexts/ProjectContext';
import { useClient } from '@/hooks/api';
import { I18nProps } from '@/i18n/I18nProps';
import { I18nText } from '@/i18n/I18nText';
import { useI18n } from '@/i18n/I18nProvider';
import {
  AccessFields,
  accessDraftOf,
  accessError,
  accessPayload,
  CreatedKeyDialog,
  DEFAULT_SURFACES,
  SurfaceFields,
  type AccessDraft,
} from '../api-keys/keyForm';
import { orFailure, refusalMessage, type ServiceAccount } from './shared';

type APIKey = components['schemas']['APIKey'];

/** The parts of a form dialog both dialogs share. */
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

/** The name and description fields both dialogs share. */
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
  const { enabled: projectsOn } = useProjects();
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
      projectsOn,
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
      ...accessPayload(access, projectsOn, account),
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
