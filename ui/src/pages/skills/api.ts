// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { components } from '@/api/v1/schema';
import type { useClient } from '@/hooks/api';
import { downloadBlob } from '@/lib/download';

type Client = ReturnType<typeof useClient>;

export type SkillIssue = components['schemas']['SkillIssue'];
export type SkillWriteResult = components['schemas']['SkillWriteResult'];

/** The largest file that the API writes or reads, in bytes. */
export const SKILL_FILE_MAX_BYTES = 4 * 1024 * 1024;

/** The most skills that one ZIP download holds. */
export const SKILL_DOWNLOAD_MAX = 100;

/** The file that defines a skill. It has its own write route. */
export const SKILL_FILE = 'SKILL.md';

/** The skill that a request addresses. */
export interface SkillTarget {
  name: string;
  remoteNode: string;
}

/**
 * Why a write failed. A conflict means the skill is no longer the version
 * that the precondition named; the caller reloads it before it writes again.
 */
export type WriteFailure =
  | { kind: 'conflict'; message: string }
  | { kind: 'invalid'; message: string; issues: SkillIssue[] }
  | { kind: 'other'; message: string };

export type WriteOutcome<T> =
  | { ok: true; result: T }
  | ({ ok: false } & WriteFailure);

/** The precondition of a write: the hash read, or the create of a new skill. */
export type Precondition = { hash: string } | 'create';

interface ErrorBody {
  message?: string;
  issues?: SkillIssue[];
}

function failure(
  status: number,
  body: unknown,
  fallback: string
): WriteFailure {
  const error = (body ?? {}) as ErrorBody;
  const message = error.message || fallback;
  // A missing precondition (428) also means the page holds no version that
  // it may write over: it reloads like after a conflict.
  if (status === 409 || status === 412 || status === 428) {
    return { kind: 'conflict', message };
  }
  if (status === 400 && error.issues?.length) {
    return { kind: 'invalid', message, issues: error.issues };
  }
  return { kind: 'other', message };
}

async function settle<T>(
  request: Promise<{ data?: T; error?: unknown; response: Response }>,
  fallback: string
): Promise<WriteOutcome<T>> {
  try {
    const { data, error, response } = await request;
    if (response.ok) return { ok: true, result: data as T };
    return { ok: false, ...failure(response.status, error, fallback) };
  } catch (thrown) {
    return {
      ok: false,
      kind: 'other',
      message: thrown instanceof Error ? thrown.message : fallback,
    };
  }
}

function preconditionHeader(precondition: Precondition): {
  'If-Match'?: string;
  'If-None-Match'?: string;
} {
  return precondition === 'create'
    ? { 'If-None-Match': '*' }
    : { 'If-Match': precondition.hash };
}

/** Creates or replaces SKILL.md. */
export function writeSkill(
  client: Client,
  target: SkillTarget,
  content: string,
  precondition: Precondition,
  fallback: string
): Promise<WriteOutcome<SkillWriteResult>> {
  return settle<SkillWriteResult>(
    client.PUT('/skills/{name}', {
      params: {
        path: { name: target.name },
        query: { remoteNode: target.remoteNode },
        header: preconditionHeader(precondition),
      },
      body: { content },
    }),
    fallback
  );
}

/** Creates or replaces one file of references/, assets/ or scripts/. */
export function writeSkillFile(
  client: Client,
  target: SkillTarget,
  path: string,
  content: Blob,
  hash: string,
  fallback: string
): Promise<WriteOutcome<SkillWriteResult>> {
  return settle<SkillWriteResult>(
    client.PUT('/skills/{name}/files', {
      params: {
        path: { name: target.name },
        query: { remoteNode: target.remoteNode, path },
        header: { 'If-Match': hash },
      },
      body: content as unknown as string,
      bodySerializer: (body: unknown) => body as BodyInit,
      headers: { 'Content-Type': 'application/octet-stream' },
    }),
    fallback
  );
}

/** Deletes one file of a skill. */
export function deleteSkillFile(
  client: Client,
  target: SkillTarget,
  path: string,
  hash: string,
  fallback: string
): Promise<WriteOutcome<SkillWriteResult>> {
  return settle<SkillWriteResult>(
    client.DELETE('/skills/{name}/files', {
      params: {
        path: { name: target.name },
        query: { remoteNode: target.remoteNode, path },
        header: { 'If-Match': hash },
      },
    }),
    fallback
  );
}

/** Deletes a skill with every file. */
export function deleteSkill(
  client: Client,
  target: SkillTarget,
  hash: string,
  fallback: string
): Promise<WriteOutcome<unknown>> {
  return settle<unknown>(
    client.DELETE('/skills/{name}', {
      params: {
        path: { name: target.name },
        query: { remoteNode: target.remoteNode },
        header: { 'If-Match': hash },
      },
    }),
    fallback
  );
}

/**
 * Reads one text file of a skill with the hash of the skill version that it
 * belongs to, which a write of the file sends back.
 */
export async function readSkillFile(
  client: Client,
  target: SkillTarget,
  path: string,
  signal: AbortSignal
): Promise<{ text: string; hash: string }> {
  const { data, error, response } = await client.GET('/skills/{name}/files', {
    params: {
      path: { name: target.name },
      query: { remoteNode: target.remoteNode, path },
    },
    parseAs: 'text',
    signal,
  });
  if (!response.ok || data === undefined) {
    throw new Error(
      (error as ErrorBody | undefined)?.message || response.statusText
    );
  }
  return {
    text: data as unknown as string,
    hash: response.headers.get('ETag') ?? '',
  };
}

/**
 * Downloads the skills as one ZIP file: the route of one skill for a single
 * name, else the route of several.
 */
export async function downloadSkills(
  client: Client,
  remoteNode: string,
  names: readonly string[]
): Promise<void> {
  const [first] = names;
  if (first === undefined) return;
  const { data, error, response } =
    names.length === 1
      ? await client.GET('/skills/{name}/download', {
          params: { path: { name: first }, query: { remoteNode } },
          parseAs: 'blob',
        })
      : await client.POST('/skills-download', {
          params: { query: { remoteNode } },
          body: { names: [...names] },
          parseAs: 'blob',
        });
  if (!response.ok || data === undefined) {
    throw new Error(
      (error as ErrorBody | undefined)?.message || response.statusText
    );
  }
  // The server names one skill <name>.zip, also when the header carries it
  // only in filename*, and several skills skills-<date>.zip.
  const filename =
    names.length === 1
      ? `${first}.zip`
      : (response.headers
          .get('Content-Disposition')
          ?.match(/filename="([^"]+)"/)?.[1] ?? 'skills.zip');
  await downloadBlob(data as unknown as Blob, filename);
}
