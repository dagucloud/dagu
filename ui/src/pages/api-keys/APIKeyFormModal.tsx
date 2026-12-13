// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { useState, useEffect, useContext } from 'react';
import { useConfig } from '@/contexts/ConfigContext';
import { getSessionHeaders } from '@/lib/authHeaders';
import { AppBarContext } from '@/contexts/AppBarContext';
import { useAuth, useIsAdmin } from '@/contexts/AuthContext';
import { useProjects } from '@/contexts/ProjectContext';
import {
  APIKeyAllowedSurfaces,
  APIKeyAttributionClass,
  components,
} from '@/api/v1/schema';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
  DialogFooter,
} from '@/components/ui/dialog';
import {
  AccessFields,
  accessDraftOf,
  accessError,
  accessPayload,
  CreatedKeyDialog,
  DEFAULT_SURFACES,
  SurfaceFields,
  type AccessDraft,
} from './keyForm';
import { I18nText } from '@/i18n/I18nText';
import { I18nProps } from '@/i18n/I18nProps';
import { useI18n } from '@/i18n/I18nProvider';

type APIKey = components['schemas']['APIKey'];

interface APIKeyFormModalProps {
  open: boolean;
  apiKey?: APIKey;
  onClose: () => void;
  onSuccess: () => void;
}

/**
 * Creates or edits a user's key. The keys of a service account are managed
 * on the account's page, and a key never changes whom it belongs to.
 */
export function APIKeyFormModal({
  open,
  apiKey,
  onClose,
  onSuccess,
}: APIKeyFormModalProps) {
  const config = useConfig();
  const { t } = useI18n();
  const appBarContext = useContext(AppBarContext);
  const projects = useProjects();
  const isAdmin = useIsAdmin();
  const { user } = useAuth();
  const remoteNode = appBarContext.selectedRemoteNode || 'local';
  const isEditing = !!apiKey;
  const [name, setName] = useState('');
  const [description, setDescription] = useState('');
  const [access, setAccess] = useState<AccessDraft>(() =>
    accessDraftOf(undefined, isAdmin)
  );
  const [allowedSurfaces, setAllowedSurfaces] =
    useState<APIKeyAllowedSurfaces[]>(DEFAULT_SURFACES);
  const [ownerUserId, setOwnerUserId] = useState('');
  // A manager owns the keys they create, as the server requires.
  const owner = isAdmin ? ownerUserId.trim() : (user?.id ?? '');
  const ownerName =
    apiKey?.ownerUsername || (isAdmin ? undefined : user?.username);
  const [isLoading, setIsLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [createdKey, setCreatedKey] = useState<string | null>(null);

  useEffect(() => {
    if (open) {
      setName(apiKey?.name ?? '');
      setDescription(apiKey?.description || '');
      setAccess(accessDraftOf(apiKey, isAdmin));
      setAllowedSurfaces(
        apiKey?.allowedSurfaces?.length
          ? apiKey.allowedSurfaces
          : DEFAULT_SURFACES
      );
      // An admin owns a new key unless they name another user. A remote
      // node has its own users, so there the admin names one.
      setOwnerUserId(
        apiKey
          ? apiKey.ownerUserId || ''
          : remoteNode === 'local'
            ? (user?.id ?? '')
            : ''
      );
      setError(null);
      setCreatedKey(null);
    }
  }, [open, apiKey, isAdmin, user?.id, remoteNode]);

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    setIsLoading(true);
    setError(null);

    const invalid = accessError(
      access,
      projects.enabled,
      t('common.needRole'),
      apiKey
    );
    if (invalid) {
      setError(invalid);
      setIsLoading(false);
      return;
    }
    if (allowedSurfaces.length === 0) {
      setError('Select at least one accepted surface');
      setIsLoading(false);
      return;
    }
    if (owner === '') {
      setError('Owner user ID is required for user-owned keys');
      setIsLoading(false);
      return;
    }

    try {
      const url = isEditing
        ? `${config.apiURL}/api-keys/${apiKey.id}?remoteNode=${remoteNode}`
        : `${config.apiURL}/api-keys?remoteNode=${remoteNode}`;

      const response = await fetch(url, {
        method: isEditing ? 'PATCH' : 'POST',
        headers: {
          'Content-Type': 'application/json',
          ...getSessionHeaders(),
        },
        body: JSON.stringify({
          name,
          description: description || undefined,
          ...accessPayload(access, projects.enabled, apiKey),
          allowedSurfaces,
          // Only a new key names its class; the server refuses a change.
          attributionClass: isEditing
            ? undefined
            : APIKeyAttributionClass.user_owned,
          ownerUserId: owner,
        }),
      });

      if (!response.ok) {
        const data = await response.json().catch(() => ({}));
        throw new Error(
          data.message || `Failed to ${isEditing ? 'update' : 'create'} API key`
        );
      }

      if (!isEditing) {
        const data = await response.json();
        setCreatedKey(data.key);
      } else {
        onSuccess();
        onClose();
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : 'An error occurred');
    } finally {
      setIsLoading(false);
    }
  };

  const handleDone = () => {
    setCreatedKey(null);
    onSuccess();
    onClose();
  };

  if (createdKey && open) {
    return (
      <CreatedKeyDialog
        secret={createdKey}
        surfaces={allowedSurfaces}
        onDone={handleDone}
      />
    );
  }

  return (
    <Dialog open={open} onOpenChange={onClose}>
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>
            {isEditing ? (
              <I18nText text={'Edit API Key'} />
            ) : (
              <I18nText text={'Create API Key'} />
            )}
          </DialogTitle>
        </DialogHeader>
        <form onSubmit={handleSubmit}>
          <div className="space-y-4 py-4">
            {error && (
              <div className="p-3 text-sm text-destructive bg-destructive/10 rounded-md">
                {error}
              </div>
            )}

            <div className="space-y-2">
              <Label htmlFor="name">
                <I18nText text={'Name'} />
              </Label>
              <I18nProps>
                <Input
                  id="name"
                  value={name}
                  onChange={(e) => setName(e.target.value)}
                  placeholder="My API Key"
                  required
                />
              </I18nProps>
            </div>

            <div className="space-y-2">
              <Label htmlFor="description">
                <I18nText text={'Description (optional)'} />
              </Label>
              <I18nProps>
                <Input
                  id="description"
                  value={description}
                  onChange={(e) => setDescription(e.target.value)}
                  placeholder="Used for CI/CD pipeline"
                />
              </I18nProps>
            </div>

            <AccessFields value={access} onChange={setAccess} />

            <SurfaceFields
              value={allowedSurfaces}
              onChange={setAllowedSurfaces}
            />

            <div className="space-y-2">
              <Label htmlFor="ownerUserId">
                <I18nText text={'Owner User ID'} />
              </Label>
              <I18nProps>
                <Input
                  id="ownerUserId"
                  value={isAdmin ? ownerUserId : owner}
                  onChange={(e) => setOwnerUserId(e.target.value)}
                  readOnly={!isAdmin}
                  placeholder="User ID"
                  required
                />
              </I18nProps>
              {ownerName && (
                <p className="text-xs text-muted-foreground">
                  <I18nText text={'Current owner:'} /> {ownerName}
                </p>
              )}
            </div>
          </div>

          <DialogFooter>
            <Button type="button" variant="outline" onClick={onClose}>
              <I18nText text={'Cancel'} />
            </Button>
            <Button
              type="submit"
              variant="primary"
              disabled={isLoading || !name}
            >
              {isLoading ? (
                <I18nText text={'Saving...'} />
              ) : isEditing ? (
                <I18nText text={'Save changes'} />
              ) : (
                <I18nText text={'Create key'} />
              )}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
