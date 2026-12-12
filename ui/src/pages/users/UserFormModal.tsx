// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { useState, useEffect, useContext } from 'react';
import { useConfig } from '@/contexts/ConfigContext';
import { AppBarContext } from '@/contexts/AppBarContext';
import { useProjects } from '@/contexts/ProjectContext';
import { getSessionHeaders } from '@/lib/authHeaders';
import { components, UserAuthProvider, UserRole } from '@/api/v1/schema';
import {
  hasProjectAccess,
  ProjectAccessEditor,
  projectAccessOf,
  projectAccessPayload,
  type ProjectAccess,
} from '@/components/project/ProjectAccessEditor';
import { Badge } from '@/components/ui/badge';
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { AlertCircle, Check, UserPlus, X } from 'lucide-react';
import { I18nText } from '@/i18n/I18nText';
import { I18nProps } from '@/i18n/I18nProps';
import { useI18n } from '@/i18n/I18nProvider';

type User = components['schemas']['User'];

type UserFormModalProps = {
  open: boolean;
  user?: User;
  managedRoleProviders?: UserAuthProvider[];
  managedWorkspaceAccessProviders?: UserAuthProvider[];
  onClose: () => void;
  onSuccess: () => void;
};

/**
 * Render a modal dialog that provides a form to create a new user or edit an existing one.
 *
 * @param props.open - Whether the modal is open.
 * @param props.user - Existing user to edit; when undefined the form operates in create mode.
 * @param props.onClose - Callback invoked when the modal is closed.
 * @param props.onSuccess - Callback invoked after a successful create or update operation.
 * @returns The modal JSX element containing the user form.
 */
export function UserFormModal({
  open,
  user,
  managedRoleProviders = [],
  managedWorkspaceAccessProviders = [],
  onClose,
  onSuccess,
}: UserFormModalProps) {
  const { t, ts } = useI18n();
  const config = useConfig();
  const appBarContext = useContext(AppBarContext);
  const projects = useProjects();
  const isEditing = !!user;
  const roleManaged =
    isEditing &&
    !!user.authProvider &&
    managedRoleProviders.includes(user.authProvider);
  const workspaceAccessManaged =
    isEditing &&
    !!user.authProvider &&
    managedWorkspaceAccessProviders.includes(user.authProvider);
  const authorizationManaged = roleManaged || workspaceAccessManaged;
  const managedProviderLabel =
    user?.authProvider === UserAuthProvider.proxy ? 'Proxy' : 'SSO';
  let managedBadgeLabel = ts('Project access managed by {provider}', {
    provider: managedProviderLabel,
  });
  if (roleManaged) {
    managedBadgeLabel = workspaceAccessManaged
      ? ts('Managed by {provider}', { provider: managedProviderLabel })
      : ts('Role managed by {provider}', { provider: managedProviderLabel });
  }
  // While a provider manages roles, an admin may turn only viewer on or off
  // server-wide, so a user without a server-wide role is offered viewer.
  const managedRole = user?.role ?? UserRole.viewer;

  const [username, setUsername] = useState('');
  const [password, setPassword] = useState('');
  const [projectAccess, setProjectAccess] = useState<ProjectAccess>({
    role: null,
    grants: [],
  });
  const [error, setError] = useState<string | null>(null);
  const [isLoading, setIsLoading] = useState(false);

  useEffect(() => {
    if (user) {
      setUsername(user.username);
      setProjectAccess(projectAccessOf(user.role, user.projectGrants));
      setPassword('');
    } else {
      setUsername('');
      setPassword('');
      setProjectAccess({ role: null, grants: [] });
    }
    setError(null);
  }, [user, open]);

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    setError(null);

    if (!isEditing && password.length < 8) {
      setError('Password must be at least 8 characters');
      return;
    }
    // An edit that leaves access as saved sends none, so needs no check.
    const changed =
      Object.keys(projectAccessPayload(projectAccess, user)).length > 0;
    if (
      !workspaceAccessManaged &&
      changed &&
      !hasProjectAccess(projectAccess)
    ) {
      setError(t('common.needRole'));
      return;
    }

    setIsLoading(true);

    try {
      const remoteNode = encodeURIComponent(
        appBarContext.selectedRemoteNode || 'local'
      );
      // Whether the user has a server-wide role is part of its project
      // access, which a provider that manages only roles leaves to admins.
      const payload = {
        username,
        ...(!workspaceAccessManaged &&
          projectAccessPayload(projectAccess, user)),
      };
      const endpoint = user
        ? `${config.apiURL}/users/${user.id}?remoteNode=${remoteNode}`
        : `${config.apiURL}/users?remoteNode=${remoteNode}`;
      const response = await fetch(endpoint, {
        method: user ? 'PATCH' : 'POST',
        headers: {
          'Content-Type': 'application/json',
          ...getSessionHeaders(),
        },
        body: JSON.stringify(user ? payload : { ...payload, password }),
      });

      if (!response.ok) {
        const data = await response.json().catch(() => ({}));
        throw new Error(
          data.message || `Failed to ${user ? 'update' : 'create'} user`
        );
      }

      onSuccess();
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Operation failed');
    } finally {
      setIsLoading(false);
    }
  };

  return (
    <Dialog open={open} onOpenChange={(isOpen) => !isOpen && onClose()}>
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-lg">
        <DialogHeader>
          <div className="flex items-center gap-2">
            <DialogTitle>
              {isEditing ? (
                <I18nText text={'Edit user'} />
              ) : (
                <I18nText text={'Create user'} />
              )}
            </DialogTitle>
            {authorizationManaged && (
              <Badge variant="info">{managedBadgeLabel}</Badge>
            )}
          </div>
        </DialogHeader>

        <form onSubmit={handleSubmit} className="space-y-4 mt-2">
          {error && (
            <div className="flex items-center gap-2 p-3 text-sm text-destructive bg-destructive/10 rounded-md">
              <AlertCircle className="h-4 w-4 flex-shrink-0" />
              <span>{error}</span>
            </div>
          )}

          <div className="space-y-1.5">
            <Label htmlFor="username" className="text-sm">
              <I18nText text={'Username'} />
            </Label>
            <Input
              id="username"
              type="text"
              value={username}
              onChange={(e) => setUsername(e.target.value)}
              required
              autoComplete="off"
              className="h-9"
            />
          </div>

          {!isEditing && (
            <div className="space-y-1.5">
              <Label htmlFor="password" className="text-sm">
                <I18nText text={'Password'} />
              </Label>
              <I18nProps>
                <Input
                  id="password"
                  type="password"
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                  required
                  autoComplete="new-password"
                  className="h-9"
                  placeholder="Minimum 8 characters"
                />
              </I18nProps>
            </div>
          )}

          <ProjectAccessEditor
            value={projectAccess}
            onChange={setProjectAccess}
            projects={projects.projects}
            managedRole={roleManaged ? managedRole : undefined}
            roleDisabled={
              roleManaged &&
              (workspaceAccessManaged || managedRole !== UserRole.viewer)
            }
            grantsDisabled={workspaceAccessManaged}
          />

          <div className="flex justify-end gap-2 pt-2">
            <Button type="button" variant="ghost" onClick={onClose}>
              <X className="h-4 w-4" />
              <I18nText text={'Cancel'} />
            </Button>
            <Button type="submit" variant="primary" disabled={isLoading}>
              {isEditing ? (
                <Check className="h-4 w-4" />
              ) : (
                <UserPlus className="h-4 w-4" />
              )}
              {isLoading ? (
                <I18nText text={'Saving...'} />
              ) : isEditing ? (
                <I18nText text={'Update'} />
              ) : (
                <I18nText text={'Create'} />
              )}
            </Button>
          </div>
        </form>
      </DialogContent>
    </Dialog>
  );
}
