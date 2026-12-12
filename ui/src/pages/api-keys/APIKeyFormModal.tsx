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
  UserRole,
} from '@/api/v1/schema';
import {
  defaultWorkspaceAccess,
  normalizeWorkspaceAccess,
  WorkspaceAccessEditor,
} from '@/components/WorkspaceAccessEditor';
import {
  hasProjectAccess,
  ProjectAccessEditor,
  projectAccessOf,
  projectAccessPayload,
  type ProjectAccess,
} from '@/components/project/ProjectAccessEditor';
import { Button } from '@/components/ui/button';
import { Checkbox } from '@/components/ui/checkbox';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select';
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
  DialogFooter,
} from '@/components/ui/dialog';
import { Copy, Check } from 'lucide-react';
import { useCopyFeedback } from '@/hooks/useCopyFeedback';
import { buildMCPServerURL, buildMCPSetupPrompt } from './mcpSetupPrompt';
import { I18nText } from '@/i18n/I18nText';
import { I18nProps } from '@/i18n/I18nProps';
import { useI18n } from '@/i18n/I18nProvider';

type APIKey = components['schemas']['APIKey'];
type WorkspaceAccess = components['schemas']['WorkspaceAccess'];
type APIKeySurface = APIKeyAllowedSurfaces;

interface APIKeyFormModalProps {
  open: boolean;
  apiKey?: APIKey;
  onClose: () => void;
  onSuccess: () => void;
}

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
  // A manager who is not an admin gives keys roles only in the projects
  // they manage, and no server-wide role, as the server allows.
  const grantable = isAdmin
    ? projects.projects
    : projects.projects.filter((project) => project.role === UserRole.manager);
  const newKeyRole = isAdmin ? UserRole.viewer : null;
  const { user } = useAuth();
  const remoteNode = appBarContext.selectedRemoteNode || 'local';
  const isEditing = !!apiKey;
  const [name, setName] = useState('');
  const [description, setDescription] = useState('');
  const [role, setRole] = useState<UserRole>(UserRole.viewer);
  const [workspaceAccess, setWorkspaceAccess] = useState<WorkspaceAccess>(
    defaultWorkspaceAccess()
  );
  const [projectAccess, setProjectAccess] = useState<ProjectAccess>({
    role: newKeyRole,
    grants: [],
  });
  const [allowedSurfaces, setAllowedSurfaces] = useState<APIKeySurface[]>([
    APIKeyAllowedSurfaces.rest_api,
    APIKeyAllowedSurfaces.mcp,
  ]);
  const [attributionClass, setAttributionClass] =
    useState<APIKeyAttributionClass>(APIKeyAttributionClass.service_account);
  const [ownerUserId, setOwnerUserId] = useState('');
  // A manager owns the user-owned keys they create, as the server requires.
  const owner = isAdmin ? ownerUserId.trim() : (user?.id ?? '');
  const ownerName =
    apiKey?.ownerUsername || (isAdmin ? undefined : user?.username);
  const [serviceAccountName, setServiceAccountName] = useState('');
  const [isLoading, setIsLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [createdKey, setCreatedKey] = useState<string | null>(null);
  const keyCopy = useCopyFeedback();
  const promptCopy = useCopyFeedback();

  useEffect(() => {
    if (open) {
      if (apiKey) {
        setName(apiKey.name);
        setDescription(apiKey.description || '');
        setRole(apiKey.role);
        setWorkspaceAccess(normalizeWorkspaceAccess(apiKey.workspaceAccess));
        setProjectAccess(
          projectAccessOf(
            apiKey.role,
            apiKey.workspaceAccess,
            apiKey.projectGrants
          )
        );
        setAllowedSurfaces(
          apiKey.allowedSurfaces?.length
            ? apiKey.allowedSurfaces
            : [APIKeyAllowedSurfaces.rest_api, APIKeyAllowedSurfaces.mcp]
        );
        setAttributionClass(
          apiKey.attributionClass || APIKeyAttributionClass.service_account
        );
        setOwnerUserId(apiKey.ownerUserId || '');
        setServiceAccountName(apiKey.serviceAccountName || apiKey.name);
      } else {
        setName('');
        setDescription('');
        setRole(UserRole.viewer);
        setWorkspaceAccess(defaultWorkspaceAccess());
        setProjectAccess({ role: newKeyRole, grants: [] });
        setAllowedSurfaces([
          APIKeyAllowedSurfaces.rest_api,
          APIKeyAllowedSurfaces.mcp,
        ]);
        setAttributionClass(APIKeyAttributionClass.service_account);
        setOwnerUserId('');
        setServiceAccountName('');
      }
      setError(null);
      setCreatedKey(null);
    }
  }, [open, apiKey, newKeyRole]);

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    setIsLoading(true);
    setError(null);

    if (projects.enabled) {
      // An edit that leaves access as saved sends none, so needs no check.
      const changed =
        Object.keys(projectAccessPayload(projectAccess, apiKey)).length > 0;
      if (changed && !hasProjectAccess(projectAccess)) {
        setError(t('common.needRole'));
        setIsLoading(false);
        return;
      }
    } else if (!workspaceAccess.all && workspaceAccess.grants.length === 0) {
      setError('Select at least one workspace');
      setIsLoading(false);
      return;
    }
    if (allowedSurfaces.length === 0) {
      setError('Select at least one accepted surface');
      setIsLoading(false);
      return;
    }
    if (
      attributionClass === APIKeyAttributionClass.user_owned &&
      owner === ''
    ) {
      setError('Owner user ID is required for user-owned keys');
      setIsLoading(false);
      return;
    }

    try {
      const url = isEditing
        ? `${config.apiURL}/api-keys/${apiKey.id}?remoteNode=${remoteNode}`
        : `${config.apiURL}/api-keys?remoteNode=${remoteNode}`;
      const access = projects.enabled
        ? projectAccessPayload(projectAccess, apiKey)
        : {
            role: workspaceAccess.all ? role : UserRole.viewer,
            workspaceAccess,
            projectGrants: undefined,
          };

      const response = await fetch(url, {
        method: isEditing ? 'PATCH' : 'POST',
        headers: {
          'Content-Type': 'application/json',
          ...getSessionHeaders(),
        },
        body: JSON.stringify({
          name,
          description: description || undefined,
          ...access,
          allowedSurfaces,
          attributionClass,
          ownerUserId:
            attributionClass === APIKeyAttributionClass.user_owned
              ? owner
              : undefined,
          serviceAccountName:
            attributionClass === APIKeyAttributionClass.service_account
              ? serviceAccountName.trim() || undefined
              : undefined,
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

  const toggleSurface = (surface: APIKeySurface, checked: boolean) => {
    setAllowedSurfaces((current) => {
      if (checked) {
        return current.includes(surface) ? current : [...current, surface];
      }
      return current.filter((item) => item !== surface);
    });
  };

  const canSetUpMCP =
    remoteNode === 'local' &&
    allowedSurfaces.includes(APIKeyAllowedSurfaces.mcp);

  // Show the key after creation
  if (createdKey) {
    return (
      <Dialog open={open} onOpenChange={() => handleDone()}>
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>
              <I18nText text={'API Key Created'} />
            </DialogTitle>
          </DialogHeader>
          <div className="space-y-4">
            <div className="p-3 bg-warning/10 border border-warning/20 rounded-md">
              <p className="text-sm text-foreground">
                <I18nText
                  text={"Copy this key now. You won't be able to see it again!"}
                />
              </p>
            </div>
            <div className="flex items-center gap-2">
              <code className="flex-1 p-2 text-sm bg-muted rounded-md break-all font-mono">
                {createdKey}
              </code>
              <Button
                variant="outline"
                size="icon"
                onClick={() => void keyCopy.copy(createdKey)}
              >
                {keyCopy.copied ? (
                  <Check className="h-4 w-4" />
                ) : (
                  <Copy className="h-4 w-4" />
                )}
              </Button>
            </div>
            {canSetUpMCP && (
              <Button
                variant="outline"
                className="w-full"
                aria-live="polite"
                onClick={() =>
                  void promptCopy.copy(
                    buildMCPSetupPrompt(
                      buildMCPServerURL(config.basePath),
                      createdKey
                    )
                  )
                }
              >
                {promptCopy.copied ? (
                  <Check className="h-4 w-4" />
                ) : (
                  <Copy className="h-4 w-4" />
                )}
                {promptCopy.copied ? (
                  <I18nText text={'Copied'} />
                ) : (
                  <I18nText text={'Copy MCP setup prompt'} />
                )}
              </Button>
            )}
          </div>
          <DialogFooter>
            <Button onClick={handleDone}>
              <I18nText text={'Done'} />
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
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

            {projects.enabled ? (
              <ProjectAccessEditor
                value={projectAccess}
                onChange={setProjectAccess}
                projects={grantable}
                roleDisabled={!isAdmin}
              />
            ) : (
              <>
                <div className="space-y-2">
                  <Label htmlFor="role">
                    <I18nText text={'Role'} />
                  </Label>
                  <Select
                    value={workspaceAccess.all ? role : UserRole.viewer}
                    onValueChange={(v) => setRole(v as UserRole)}
                    disabled={!workspaceAccess.all}
                  >
                    <SelectTrigger>
                      <I18nProps>
                        <SelectValue placeholder="Select role" />
                      </I18nProps>
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value="admin">
                        <I18nText text={'Admin - Full access'} />
                      </SelectItem>
                      <SelectItem value="manager">
                        <I18nText
                          text={'Manager - DAG CRUD, execution, and audit logs'}
                        />
                      </SelectItem>
                      <SelectItem value="developer">
                        <I18nText text={'Developer - DAG CRUD and execution'} />
                      </SelectItem>
                      <SelectItem value="operator">
                        <I18nText text={'Operator - DAG execution only'} />
                      </SelectItem>
                      <SelectItem value="viewer">
                        <I18nText text={'Viewer - Read-only access'} />
                      </SelectItem>
                    </SelectContent>
                  </Select>
                </div>

                <WorkspaceAccessEditor
                  value={workspaceAccess}
                  onChange={(next) => {
                    setWorkspaceAccess(next);
                    if (!next.all) {
                      setRole(UserRole.viewer);
                    }
                  }}
                  workspaces={appBarContext.workspaces ?? []}
                />
              </>
            )}

            <div className="space-y-2">
              <Label>
                <I18nText text={'Accepted Surfaces'} />
              </Label>
              <div className="grid gap-2 sm:grid-cols-2">
                <label className="flex items-center gap-2 rounded-md border border-border p-2 text-sm">
                  <Checkbox
                    checked={allowedSurfaces.includes(
                      APIKeyAllowedSurfaces.rest_api
                    )}
                    onCheckedChange={(checked) =>
                      toggleSurface(
                        APIKeyAllowedSurfaces.rest_api,
                        checked === true
                      )
                    }
                  />
                  <span>
                    <I18nText text={'REST API'} />
                  </span>
                </label>
                <label className="flex items-center gap-2 rounded-md border border-border p-2 text-sm">
                  <Checkbox
                    checked={allowedSurfaces.includes(
                      APIKeyAllowedSurfaces.mcp
                    )}
                    onCheckedChange={(checked) =>
                      toggleSurface(APIKeyAllowedSurfaces.mcp, checked === true)
                    }
                  />
                  <span>
                    <I18nText text={'MCP'} />
                  </span>
                </label>
                <label className="flex items-center gap-2 rounded-md border border-border p-2 text-sm">
                  <Checkbox
                    checked={allowedSurfaces.includes(
                      APIKeyAllowedSurfaces.a2a
                    )}
                    onCheckedChange={(checked) =>
                      toggleSurface(APIKeyAllowedSurfaces.a2a, checked === true)
                    }
                  />
                  <span>
                    <I18nText text={'A2A'} />
                  </span>
                </label>
              </div>
            </div>

            <div className="space-y-2">
              <Label htmlFor="attribution">
                <I18nText text={'Attribution'} />
              </Label>
              <Select
                value={attributionClass}
                onValueChange={(value) =>
                  setAttributionClass(value as APIKeyAttributionClass)
                }
              >
                <SelectTrigger id="attribution">
                  <I18nProps>
                    <SelectValue placeholder="Select attribution" />
                  </I18nProps>
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value={APIKeyAttributionClass.service_account}>
                    <I18nText text={'Service account'} />
                  </SelectItem>
                  <SelectItem value={APIKeyAttributionClass.user_owned}>
                    <I18nText text={'User owned'} />
                  </SelectItem>
                </SelectContent>
              </Select>
            </div>

            {attributionClass === APIKeyAttributionClass.service_account ? (
              <div className="space-y-2">
                <Label htmlFor="serviceAccountName">
                  <I18nText text={'Service Account Name'} />
                </Label>
                <Input
                  id="serviceAccountName"
                  value={serviceAccountName}
                  onChange={(e) => setServiceAccountName(e.target.value)}
                  placeholder={name || 'ci-runner'}
                />
              </div>
            ) : (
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
                    required={
                      attributionClass === APIKeyAttributionClass.user_owned
                    }
                  />
                </I18nProps>
                {ownerName && (
                  <p className="text-xs text-muted-foreground">
                    <I18nText text={'Current owner:'} /> {ownerName}
                  </p>
                )}
              </div>
            )}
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
