// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { components } from '@/api/v1/schema';
import { RoleBadge } from '@/components/project/RoleBadge';
import { I18nText } from '@/i18n/I18nText';

export type ServiceAccount = components['schemas']['ServiceAccount'];

/** What the API client answers for a request that may be refused. */
export type APIResult = {
  error?: { code?: string; message?: string };
  response: Pick<Response, 'ok' | 'status'>;
};

/** A request that failed before the server answered, such as on a timeout. */
type Failure = {
  data?: undefined;
  error?: undefined;
  response: { ok: false; status: 0 };
};

/** The answer of a request, or a Failure when the server gave none. */
export function orFailure<T>(request: Promise<T>): Promise<T | Failure> {
  return request.catch((): Failure => ({ response: { ok: false, status: 0 } }));
}

/** The request a refusal answers, which decides how its status reads. */
export type Request = 'account' | 'createKey' | 'key';

const LICENSE_LIMIT = /up to 2 API keys/;

/**
 * Plain words, in English for translation, for a refused request of the
 * service-account API.
 */
export function refusalMessage(
  result: APIResult,
  request: Request,
  freePlan: boolean
): string {
  switch (result.response.status) {
    case 404:
      return 'The service account or key no longer exists, or you no longer manage it.';
    case 409:
      if (request === 'account') {
        return 'A service account with this name already exists.';
      }
      // The key limit answers "conflict"; a taken name, "already_exists".
      return result.error?.code === 'conflict'
        ? 'A service account holds at most 10 keys. Delete one of its keys to create another.'
        : 'An API key with this name already exists.';
    case 403:
      // The install's key limit is a 403 whose message names it; any
      // other 403 is a permission the server words itself.
      if (
        request === 'createKey' &&
        LICENSE_LIMIT.test(result.error?.message ?? '')
      ) {
        return freePlan
          ? 'The Free plan supports up to 2 API keys.'
          : 'Community installs can manage up to 2 API keys.';
      }
      if (request === 'account') {
        return 'Only an admin can give a service account a server-wide role, a workspace grant, or a grant on a project you do not manage.';
      }
  }
  return result.error?.message || 'The request failed.';
}

/** Shows an account's role, and each of its project and workspace grants. */
export function AccessSummary({ account }: { account: ServiceAccount }) {
  const grants = [
    ...(account.projectGrants ?? []).map((grant) => ({
      type: 'Project',
      name: grant.project,
      role: grant.role,
    })),
    ...(account.workspaceAccess.all ? [] : account.workspaceAccess.grants).map(
      (grant) => ({
        type: 'Workspace',
        name: grant.workspace,
        role: grant.role,
      })
    ),
  ];
  return (
    <div className="flex flex-col items-start gap-0.5">
      <RoleBadge
        role={account.role}
        workspaceAccess={account.workspaceAccess}
      />
      {grants.map((grant) => (
        <span
          key={`${grant.type}:${grant.name}`}
          className="whitespace-normal break-words text-xs text-muted-foreground"
        >
          <I18nText text={grant.type} /> {grant.name}: {grant.role}
        </span>
      ))}
    </div>
  );
}

/** Shows whether an account's keys work, as the users list shows a user. */
export function AccountState({ disabled }: { disabled: boolean }) {
  return disabled ? (
    <span className="text-destructive">
      <I18nText text={'Disabled'} />
    </span>
  ) : (
    <span className="text-muted-foreground">
      <I18nText text={'Enabled'} />
    </span>
  );
}

/**
 * Stands in for a page the user may not use, as the API keys page does, such
 * as while built-in auth, which serves accounts, is off.
 */
export function NoPermission() {
  return (
    <div className="flex items-center justify-center h-64">
      <p className="text-muted-foreground">
        <I18nText text={'You do not have permission to access this page.'} />
      </p>
    </div>
  );
}
