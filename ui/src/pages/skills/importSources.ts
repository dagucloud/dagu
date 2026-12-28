// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { SKILL_DOWNLOAD_MAX, SKILL_FILE, SKILL_FILE_MAX_BYTES } from './api';

export type LoadSource = (signal: AbortSignal) => Promise<SkillSource>;

export interface SkillSource {
  label: string;
  standalone?: boolean;
  repositoryRoot?: boolean;
  files: SourceFile[];
}

interface SourceFile {
  path: string;
  size: number;
  read(signal: AbortSignal): Promise<Blob>;
}

export interface SkillFolder {
  path: string;
  files: SourceFile[];
  skipped: string[];
  issue?: string;
}

const MAX_FILES = 256;
const MAX_SKILL_BYTES = 16 << 20;
const MAX_SOURCE_BYTES = 256 << 20;
const MAX_ENTRIES = MAX_FILES * SKILL_DOWNLOAD_MAX * 2;
const MAX_DEPTH = 64;
const SUPPORTING_PATH = /^(references|scripts|assets)\//;
const FIXTURE_DIRECTORY = /(^|\/)(testdata|__fixtures__|fixtures)\//;

function checkPath(path: string) {
  if (
    !path ||
    path.includes('\\') ||
    path.includes('\0') ||
    path.includes(':') ||
    path.split('/').some((part) => !part || part === '.' || part === '..')
  ) {
    throw new Error('Invalid file path.');
  }
}

function localFile(file: File, path: string): SourceFile {
  return { path, size: file.size, read: async () => file };
}

/** Files from a directory picker keep their paths relative to the selection. */
export function pickedSource(files: File[]): SkillSource {
  return {
    standalone: files.length === 1 && !files[0]?.webkitRelativePath,
    label: files[0]?.webkitRelativePath?.split('/')[0] || files[0]?.name || '',
    files: files.map((file) =>
      localFile(file, file.webkitRelativePath || file.name)
    ),
  };
}

/** Capture the drag entries synchronously. The browser clears them after drop. */
export function droppedSource(transfer: DataTransfer): LoadSource {
  const entries = Array.from(transfer.items)
    .filter((item) => item.kind === 'file')
    .map((item) => item.webkitGetAsEntry?.());
  if (!entries.length || entries.every((entry) => !entry)) {
    const source = pickedSource(Array.from(transfer.files));
    return async () => source;
  }
  return async (signal) => {
    const files: SourceFile[] = [];
    let count = 0;
    async function collect(
      entry: FileSystemEntry,
      prefix: string,
      depth: number
    ) {
      signal.throwIfAborted();
      if (++count > MAX_ENTRIES || depth > MAX_DEPTH)
        throw new Error('Choose a smaller folder.');
      const path = prefix + entry.name;
      if (entry.isFile) {
        const file = await new Promise<File>((resolve, reject) =>
          (entry as FileSystemFileEntry).file(resolve, reject)
        );
        files.push(localFile(file, path));
        return;
      }
      if (!entry.isDirectory || entry.name === '.git') return;
      const reader = (entry as FileSystemDirectoryEntry).createReader();
      // A directory can arrive in several batches, followed by an empty one.
      for (;;) {
        const batch = await new Promise<FileSystemEntry[]>((resolve, reject) =>
          reader.readEntries(resolve, reject)
        );
        if (!batch.length) break;
        for (const child of batch) await collect(child, path + '/', depth + 1);
      }
    }
    for (const entry of entries) {
      if (!entry) throw new Error('Could not read the selection.');
      await collect(entry, '', 0);
    }
    return {
      label: entries[0]!.name,
      files,
      standalone: entries.length === 1 && entries[0]!.isFile,
    };
  };
}

async function unzip(file: Blob, signal: AbortSignal): Promise<SourceFile[]> {
  if (file.size > MAX_SOURCE_BYTES + MAX_SKILL_BYTES)
    throw new Error('The ZIP is too large.');
  const { BlobReader, ZipReader, Uint8ArrayWriter } = await import(
    '@zip.js/zip.js'
  );
  const reader = new ZipReader(new BlobReader(file), { useWebWorkers: false });
  const files: SourceFile[] = [];
  let count = 0;
  try {
    for await (const entry of reader.getEntriesGenerator({ signal })) {
      if (++count > MAX_ENTRIES) throw new Error('The ZIP is too large.');
      if (entry.symlink || entry.encrypted)
        throw new Error('Links and encrypted files are not supported.');
      if (entry.directory) continue;
      files.push({
        path: entry.filename,
        size: entry.uncompressedSize,
        async read(signal) {
          const bytes = await entry.getData(new Uint8ArrayWriter(), {
            checkSignature: true,
            signal,
          });
          return new Blob([bytes]);
        },
      });
    }
  } finally {
    await reader.close();
  }
  return files;
}

/** Resolve a public GitHub repository or tree once. All reads use that commit. */
export async function githubSource(
  input: string,
  signal: AbortSignal
): Promise<SkillSource> {
  const invalid = () =>
    new Error('Enter a public GitHub repository or folder URL.');
  let url: URL;
  try {
    url = new URL(input.trim());
  } catch {
    throw invalid();
  }
  const [owner, repo, view, ref, ...path] = url.pathname
    .replace(/\/$/, '')
    .slice(1)
    .split('/');
  if (
    url.origin !== 'https://github.com' ||
    url.username ||
    url.password ||
    !owner ||
    !repo ||
    !/^[\w-]+$/.test(owner) ||
    !/^[\w.-]+$/.test(repo) ||
    (view !== undefined && (!ref || (view !== 'tree' && view !== 'blob')))
  )
    throw invalid();
  const repository = owner + '/' + repo.replace(/\.git$/, '');
  checkPath(repository);
  if (view === 'blob' && path.pop() !== SKILL_FILE) throw invalid();
  let folder: string;
  let revision: string;
  try {
    folder = path.map(decodeURIComponent).join('/');
    revision = encodeURIComponent(decodeURIComponent(ref || 'HEAD'));
  } catch {
    throw invalid();
  }
  if (folder) checkPath(folder);
  const api = 'https://api.github.com/repos/' + repository;
  const get = async (address: string, signal: AbortSignal) => {
    const response = await fetch(address, {
      credentials: 'omit',
      referrerPolicy: 'no-referrer',
      redirect: 'error',
      signal,
    }).catch(() => {
      signal.throwIfAborted();
      throw new Error(
        'Could not read this public GitHub repository or folder.'
      );
    });
    if (!response.ok) {
      throw new Error(
        response.status === 403 || response.status === 429
          ? 'GitHub refused the request. Try a ZIP instead.'
          : 'Could not read this public GitHub repository or folder.'
      );
    }
    return response;
  };
  // A branch can contain slashes. Resolve it without probing each path
  // segment separately against GitHub's anonymous request limit.
  let sha: string | undefined;
  if (ref && folder && !/^[0-9a-f]{40}$/i.test(ref)) {
    const branches: { ref: string; object: { sha: string } }[] = await (
      await get(api + '/git/matching-refs/heads/' + revision, signal)
    ).json();
    const fullPath = 'refs/heads/' + decodeURIComponent(ref) + '/' + folder;
    const branch = branches.find(
      ({ ref }) => fullPath === ref || fullPath.startsWith(ref + '/')
    );
    if (branch) {
      sha = branch.object.sha;
      folder = fullPath.slice(branch.ref.length + 1);
    }
  }
  if (!sha) {
    const commit = await get(
      api + '/commits/' + revision + '?per_page=1',
      signal
    );
    sha = (await commit.json()).sha;
  }
  if (!sha || !/^[0-9a-f]{40}$/.test(sha)) throw invalid();
  const tree = await (
    await get(api + '/git/trees/' + sha + '?recursive=1', signal)
  ).json();
  if (tree.truncated)
    throw new Error('GitHub returned a partial file list. Use a ZIP instead.');
  const files: SourceFile[] = [];
  for (const entry of tree.tree) {
    if (
      entry.type !== 'blob' ||
      (folder && !entry.path.startsWith(folder + '/'))
    )
      continue;
    const path: string = entry.path;
    files.push({
      path,
      size: entry.size,
      async read(signal) {
        if (entry.mode === '120000')
          throw new Error('Links and encrypted files are not supported.');
        const encoded = path.split('/').map(encodeURIComponent).join('/');
        const response = await get(
          'https://raw.githubusercontent.com/' +
            repository +
            '/' +
            sha +
            '/' +
            encoded,
          signal
        );
        const blob = await response.blob();
        if (blob.size !== entry.size)
          throw new Error('The file size changed. Choose the source again.');
        return blob;
      },
    });
  }
  return {
    label: repository + (folder ? '/' + folder : '') + ' @ ' + sha.slice(0, 12),
    repositoryRoot: !folder && view !== 'blob',
    files,
  };
}

/** Discover skill roots before reading contents. Unrelated files stay local. */
export async function findSkillFolders(
  source: SkillSource,
  signal: AbortSignal
): Promise<SkillFolder[]> {
  let files = source.files;
  const first = files[0];
  if (source.standalone && first) {
    if (/\.zip$/i.test(first.path))
      files = await unzip(await first.read(signal), signal);
    else if (/\.md$/i.test(first.path))
      files = [{ ...first, path: SKILL_FILE }];
  }
  if (files.length > MAX_ENTRIES) throw new Error('Choose a smaller folder.');
  const roots = new Map<string, SkillFolder>();
  const seen = new Set<string>();
  for (const { path } of files) {
    checkPath(path);
    if (path.split('/').some((part) => part === '.git' || part === '__MACOSX'))
      continue;
    if (seen.has(path))
      throw new Error('The selection contains duplicate file paths.');
    seen.add(path);
    if (path === SKILL_FILE || path.endsWith('/' + SKILL_FILE)) {
      const prefix = path.slice(0, -SKILL_FILE.length);
      // Skip sample definitions during discovery, never a skill's own assets.
      if (source.repositoryRoot && FIXTURE_DIRECTORY.test(prefix)) continue;
      roots.set(prefix, {
        path: prefix.slice(0, -1) || source.label,
        files: [],
        skipped: [],
      });
    }
  }
  if (!roots.size) throw new Error('No SKILL.md found.');
  let total = 0;
  for (const file of files) {
    if (!seen.has(file.path)) continue;
    let parent = '';
    let prefix = '';
    for (const part of file.path.split('/')) {
      if (roots.has(prefix)) {
        parent = prefix;
        // A supporting document named SKILL.md still belongs to its skill.
        if (SUPPORTING_PATH.test(file.path.slice(prefix.length))) break;
      }
      prefix += part + '/';
    }
    const root = roots.get(parent);
    if (!root) continue;
    const path = file.path.slice(parent.length);
    if (
      path !== SKILL_FILE &&
      (!SUPPORTING_PATH.test(path) ||
        path
          .split('/')
          .some((part) => part.startsWith('.') && part !== '.gitkeep'))
    ) {
      root.skipped.push(path);
      continue;
    }
    if (
      !Number.isSafeInteger(file.size) ||
      file.size < 0 ||
      file.size > SKILL_FILE_MAX_BYTES
    ) {
      root.issue = 'A file exceeds 4 MiB.';
      continue;
    }
    total += file.size;
    root.files.push({ ...file, path });
  }
  if (total > MAX_SOURCE_BYTES)
    throw new Error('The selection exceeds 256 MiB.');
  const folders = Array.from(roots.values()).filter(
    (folder) => folder.files.length || folder.issue
  );
  if (folders.length > SKILL_DOWNLOAD_MAX)
    throw new Error('Select at most 100 skills.');
  for (const folder of folders) {
    if (
      folder.files.length > MAX_FILES ||
      folder.files.reduce((sum, file) => sum + file.size, 0) > MAX_SKILL_BYTES
    ) {
      folder.issue = 'A skill exceeds 256 files or 16 MiB.';
    }
    folder.files.sort((a, b) => a.path.localeCompare(b.path));
  }
  return folders.sort((a, b) => a.path.localeCompare(b.path));
}
