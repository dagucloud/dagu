// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { components, UserRole } from '@/api/v1/schema';
import { Checkbox } from '@/components/ui/checkbox';
import { Label } from '@/components/ui/label';
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select';
import { I18nText } from '@/i18n/I18nText';
import { useI18n } from '@/i18n/I18nProvider';
import type { Namespace } from '@/lib/namespace';

type NamespaceGrant = components['schemas']['NamespaceGrant'];
type WorkspaceAccess = components['schemas']['WorkspaceAccess'];

/** The roles of a user or API key while namespaces are on. */
export type NamespaceAccess = {
  /** The role in every namespace, or null for roles in single namespaces only. */
  role: UserRole | null;
  grants: NamespaceGrant[];
};

const SERVER_ROLES = [
  { value: UserRole.admin, label: 'Admin' },
  { value: UserRole.manager, label: 'Manager' },
  { value: UserRole.developer, label: 'Developer' },
  { value: UserRole.operator, label: 'Operator' },
  { value: UserRole.viewer, label: 'Viewer' },
] as const;

// admin is server-wide only.
const GRANT_ROLES = SERVER_ROLES.filter(
  (role) => role.value !== UserRole.admin
);

const NO_ROLE = 'none';

function sortGrants(grants: NamespaceGrant[]): NamespaceGrant[] {
  return [...grants].sort((a, b) => a.namespace.localeCompare(b.namespace));
}

/**
 * The namespace access of a user or key as the API returns it. A key limited
 * to no workspace has no server-wide role.
 */
export function namespaceAccessOf(
  role: UserRole,
  workspaceAccess?: WorkspaceAccess,
  namespaceGrants?: NamespaceGrant[]
): NamespaceAccess {
  const serverWide = !workspaceAccess || workspaceAccess.all;
  return {
    role: serverWide ? role : null,
    grants: sortGrants(namespaceGrants ?? []),
  };
}

type AccessFields = {
  role?: UserRole;
  workspaceAccess?: WorkspaceAccess;
  namespaceGrants?: NamespaceGrant[];
};

function sameGrants(a: NamespaceGrant[], b: NamespaceGrant[]): boolean {
  return JSON.stringify(sortGrants(a)) === JSON.stringify(sortGrants(b));
}

/**
 * The fields of a create or update request that carry access, given the
 * access saved before for an update. Fields the edit leaves as saved are
 * left out, so a change made in the meantime stays, and so do the workspace
 * grants, which the editor does not show.
 */
export function namespaceAccessPayload(
  access: NamespaceAccess,
  saved?: {
    role: UserRole;
    workspaceAccess?: WorkspaceAccess;
    namespaceGrants?: NamespaceGrant[];
  }
): AccessFields {
  const before =
    saved &&
    namespaceAccessOf(saved.role, saved.workspaceAccess, saved.namespaceGrants);
  const payload: AccessFields = {};
  if (!before || access.role !== before.role) {
    payload.role = access.role ?? UserRole.viewer;
    payload.workspaceAccess = { all: access.role !== null, grants: [] };
  }
  if (!before || !sameGrants(access.grants, before.grants)) {
    payload.namespaceGrants = access.grants;
  }
  return payload;
}

/** Whether access gives a role somewhere, as the server requires. */
export function hasNamespaceAccess(access: NamespaceAccess): boolean {
  return access.role !== null || access.grants.length > 0;
}

/**
 * Edits a server-wide role and a role per namespace. Grants on namespaces the
 * list lacks are kept and shown by name.
 */
export function NamespaceAccessEditor({
  value,
  onChange,
  namespaces,
  managedRole,
  roleDisabled = false,
  grantsDisabled = false,
}: {
  value: NamespaceAccess;
  onChange: (next: NamespaceAccess) => void;
  namespaces: Namespace[];
  /** A role the identity provider sets: offered alone, or none server-wide. */
  managedRole?: UserRole;
  roleDisabled?: boolean;
  grantsDisabled?: boolean;
}) {
  const { t } = useI18n();
  const granted = new Map(
    value.grants.map((grant) => [grant.namespace, grant])
  );
  const listed = new Set(namespaces.map((namespace) => namespace.name));
  const rows = [
    ...namespaces.map((namespace) => ({
      name: namespace.name,
      label: namespace.displayName || namespace.name,
    })),
    ...value.grants
      .filter((grant) => !listed.has(grant.namespace))
      .map((grant) => ({ name: grant.namespace, label: grant.namespace })),
  ];

  const setGrant = (namespace: string, role: UserRole | null) => {
    const others = value.grants.filter(
      (grant) => grant.namespace !== namespace
    );
    onChange({
      ...value,
      grants: role ? sortGrants([...others, { namespace, role }]) : others,
    });
  };

  return (
    <div className="space-y-3">
      <div className="space-y-1.5">
        <Label htmlFor="server-wide-role" className="text-sm">
          {t('common.serverWideRole')}
        </Label>
        <Select
          value={value.role ?? NO_ROLE}
          onValueChange={(role) =>
            onChange({
              ...value,
              role: role === NO_ROLE ? null : (role as UserRole),
            })
          }
          disabled={roleDisabled}
        >
          <SelectTrigger id="server-wide-role" className="h-7">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value={NO_ROLE}>
              {t('common.noServerWideRole')}
            </SelectItem>
            {SERVER_ROLES.filter(
              (role) => !managedRole || role.value === managedRole
            ).map((role) => (
              <SelectItem key={role.value} value={role.value}>
                <I18nText text={role.label} />
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        <p className="text-xs text-muted-foreground">
          {t('common.serverWideRoleHint')}
        </p>
      </div>

      <div className="space-y-1.5">
        <Label className="text-sm">{t('common.namespaceRoles')}</Label>
        <div className="max-h-56 overflow-auto rounded-md border border-border">
          {rows.length === 0 ? (
            <div className="px-3 py-2 text-sm text-muted-foreground">
              {t('common.noNamespaceRoles')}
            </div>
          ) : (
            rows.map((row) => {
              const grant = granted.get(row.name);
              return (
                <div
                  key={row.name}
                  className="grid grid-cols-[1fr_132px] items-center gap-3 border-b border-border px-3 py-2 last:border-b-0"
                >
                  <label className="flex min-w-0 items-center gap-2 text-sm">
                    <Checkbox
                      checked={!!grant}
                      disabled={grantsDisabled}
                      onCheckedChange={(checked) =>
                        setGrant(
                          row.name,
                          checked === true ? UserRole.viewer : null
                        )
                      }
                    />
                    <span className="min-w-0 whitespace-normal break-words">
                      {row.label}
                    </span>
                  </label>
                  <Select
                    value={grant?.role ?? UserRole.viewer}
                    onValueChange={(role) =>
                      setGrant(row.name, role as UserRole)
                    }
                    disabled={grantsDisabled || !grant}
                  >
                    <SelectTrigger
                      className="h-7 text-xs"
                      aria-label={`${row.label} ${t('common.namespaceRoles')}`}
                    >
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      {GRANT_ROLES.map((role) => (
                        <SelectItem key={role.value} value={role.value}>
                          <I18nText text={role.label} />
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                </div>
              );
            })
          )}
        </div>
      </div>
    </div>
  );
}
