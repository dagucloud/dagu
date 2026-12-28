// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { isAlias, isScalar, parseDocument } from 'yaml';
import { skillNameProblem } from '@/lib/skillName';
import {
  SKILL_FILE,
  importSkill,
  replacementFiles,
  type ImportPayload,
  type SkillIssue,
} from './api';
import {
  findSkillFolders,
  type SkillFolder,
  type SkillSource,
} from './importSources';

const MAX_FRONT_MATTER = 16 * 1024;
// Allow CRLF for the 64 KiB body and 16 KiB front matter.
const MAX_DEFINITION = 2 * (64 * 1024 + MAX_FRONT_MATTER + 10);

export interface ImportCandidate extends SkillFolder {
  name: string;
  description: string;
  instructions: string;
}

// Only the front matter is parsed here. The server validates the complete skill.
async function candidate(
  folder: SkillFolder,
  signal: AbortSignal
): Promise<ImportCandidate> {
  const definition = folder.files.find((file) => file.path === SKILL_FILE)!;
  if (definition.size > MAX_DEFINITION)
    throw new Error('SKILL.md is too large.');
  const blob = await definition.read(signal);
  const instructions = new TextDecoder('utf-8', { fatal: true }).decode(
    await blob.arrayBuffer()
  );
  const match = /^---\n([\s\S]*?)\n---[ \t]*(?:\n|$)/.exec(
    instructions.replace(/\r\n/g, '\n')
  );
  if (!match || match[1]!.length > MAX_FRONT_MATTER)
    throw new Error('Check the YAML front matter in SKILL.md.');
  const doc = parseDocument(match[1]!, { logLevel: 'silent' });
  const scalar = (key: string) => {
    const node = doc.get(key, true);
    const value = isAlias(node) ? node.resolve(doc) : node;
    return isScalar(value) ? value.value : undefined;
  };
  const name = scalar('name');
  const description = scalar('description');
  if (
    doc.errors.length ||
    typeof name !== 'string' ||
    !name ||
    typeof description !== 'string' ||
    !description
  ) {
    throw new Error(
      'SKILL.md needs a name and description in its YAML front matter.'
    );
  }
  if (skillNameProblem(name))
    throw new Error('Invalid skill name in SKILL.md.');
  // Import the exact definition that the user reviewed.
  const files = folder.files.map((file) =>
    file === definition ? { ...file, read: async () => blob } : file
  );
  return { ...folder, files, name, description, instructions };
}

export async function reviewSource(
  source: SkillSource,
  signal: AbortSignal
): Promise<ImportCandidate[]> {
  const folders = await findSkillFolders(source, signal);
  const candidates: ImportCandidate[] = [];
  // Limit remote requests and decompression to four definitions at once.
  const batchSize = 4;
  for (let i = 0; i < folders.length; i += batchSize) {
    signal.throwIfAborted();
    const rows = await Promise.all(
      folders.slice(i, i + batchSize).map(async (folder) => {
        const invalid = {
          ...folder,
          name: '',
          description: '',
          instructions: '',
        };
        if (folder.issue) return invalid;
        try {
          return await candidate(folder, signal);
        } catch (error) {
          signal.throwIfAborted();
          return {
            ...invalid,
            issue:
              error instanceof Error
                ? error.message
                : 'Could not read the selection.',
          };
        }
      })
    );
    candidates.push(...rows);
  }
  const names = new Set<string>();
  const duplicates = new Set<string>();
  for (const row of candidates) {
    if (!row.name) continue;
    if (names.has(row.name)) duplicates.add(row.name);
    names.add(row.name);
  }
  for (const row of candidates) {
    if (duplicates.has(row.name)) row.issue = 'Multiple skills have this name.';
  }
  return candidates;
}

export interface ReviewedSkill {
  payload: ImportPayload;
  warnings: SkillIssue[];
  removed: string[];
  changed: Set<string>;
}

/** Check every selected folder before offering the final import action. */
export async function reviewSkill(
  client: Parameters<typeof importSkill>[0],
  remoteNode: string,
  candidate: ImportCandidate,
  hash: string | undefined,
  signal: AbortSignal
): Promise<ReviewedSkill> {
  const target = { name: candidate.name, remoteNode };
  const previous = hash
    ? await replacementFiles(client, target, hash, signal)
    : [];
  const payload: ImportPayload = {
    target,
    precondition: hash ? { hash } : 'create',
    files: [],
  };
  for (const file of candidate.files) {
    signal.throwIfAborted();
    payload.files.push({ path: file.path, content: await file.read(signal) });
  }
  const result = await importSkill(client, payload, true, signal);
  const hashes = new Map(result.files.map((file) => [file.path, file.sha256]));
  return {
    payload,
    warnings: result.warnings,
    removed: previous
      .filter((file) => !hashes.has(file.path))
      .map((file) => file.path),
    changed: new Set(
      previous
        .filter(
          (file) =>
            hashes.has(file.path) && hashes.get(file.path) !== file.sha256
        )
        .map((file) => file.path)
    ),
  };
}
