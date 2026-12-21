// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { BlobReader, Uint8ArrayWriter, ZipWriter } from '@zip.js/zip.js';
import { afterEach, expect, it, vi } from 'vitest';
import { reviewSource } from '../importReview';
import {
  droppedSource,
  findSkillFolders,
  githubSource,
  pickedSource,
} from '../importSources';

const signal = new AbortController().signal;
const definition =
  '---\nname: receipt\ndescription: Read receipts\n---\nRead it.';

afterEach(() => {
  vi.unstubAllGlobals();
});

function file(path: string, content = '') {
  const input = new File([content], path.split('/').pop()!);
  Object.defineProperty(input, 'webkitRelativePath', { value: path });
  return input;
}

it('keeps supporting files with their own skill and lists exclusions', async () => {
  const source = pickedSource([
    file('skills/receipt/SKILL.md', definition),
    file('skills/receipt/assets/image.png'),
    file('skills/receipt/README.md'),
    file('skills/receipt/scripts/.env'),
    file('skills/other/SKILL.md'),
    file('skills/unrelated.txt'),
  ]);
  const folders = await findSkillFolders(source, signal);
  expect(folders.map((folder) => folder.path)).toEqual([
    'skills/other',
    'skills/receipt',
  ]);
  const receipt = folders[1]!;
  expect(receipt.files.map((file) => file.path).sort()).toEqual([
    'SKILL.md',
    'assets/image.png',
  ]);
  expect(receipt.skipped).toEqual(['README.md', 'scripts/.env']);
});

it('reads every batch of a dropped directory', async () => {
  const entry = (name: string) => ({
    name,
    isFile: true,
    file: (resolve: (value: File) => void) => resolve(file(name)),
  });
  const batches = [[entry('notes.md')], [entry('SKILL.md')], []];
  const directory = {
    name: 'receipt',
    isDirectory: true,
    createReader: () => ({
      readEntries: (resolve: (batch: unknown) => void) =>
        resolve(batches.shift()),
    }),
  };
  const source = await droppedSource({
    items: [{ kind: 'file', webkitGetAsEntry: () => directory }],
  } as unknown as DataTransfer)(signal);
  const [found] = await findSkillFolders(source, signal);
  expect(found?.path).toBe('receipt');
  expect(found?.files[0]?.path).toBe('SKILL.md');
});

it('opens ZIP files with binary assets and multiple skills', async () => {
  const writer = new ZipWriter(new Uint8ArrayWriter(), {
    useWebWorkers: false,
  });
  await writer.add('receipt/SKILL.md', new BlobReader(new Blob([definition])));
  await writer.add(
    'receipt/assets/image.png',
    new BlobReader(new Blob([new Uint8Array([0, 255])]))
  );
  await writer.add('other/SKILL.md', new BlobReader(new Blob(['other'])));
  const zip = new File([await writer.close()], 'skills.zip');
  const folders = await findSkillFolders(pickedSource([zip]), signal);
  expect(folders.map((f) => f.path)).toEqual(['other', 'receipt']);
  const asset = folders[1]!.files.find((f) => f.path === 'assets/image.png')!;
  expect(
    new Uint8Array(await (await asset.read(signal)).arrayBuffer())
  ).toEqual(new Uint8Array([0, 255]));
});

it('refuses invalid and duplicate paths', async () => {
  for (const path of [
    '../SKILL.md',
    '/SKILL.md',
    'a/../SKILL.md',
    'a\\SKILL.md',
    'SKILL.md',
  ]) {
    await expect(
      findSkillFolders(pickedSource([file('SKILL.md'), file(path)]), signal)
    ).rejects.toThrow();
  }
});

it('reads only the requested GitHub directory at the reviewed commit', async () => {
  const sha = 'a'.repeat(40);
  const fetch = vi
    .fn()
    .mockResolvedValueOnce(
      Response.json([{ ref: 'refs/heads/main', object: { sha } }])
    )
    .mockResolvedValueOnce(
      Response.json({
        tree: [
          {
            path: 'examples/receipt/SKILL.md',
            type: 'blob',
            size: definition.length,
          },
          { path: 'unused/SKILL.md', type: 'blob', size: 1 },
        ],
      })
    )
    .mockResolvedValueOnce(new Response(definition));
  vi.stubGlobal('fetch', fetch);
  const source = await githubSource(
    'https://github.com/example/skills/tree/main/examples/receipt',
    signal
  );
  const folders = await findSkillFolders(source, signal);
  expect(folders).toHaveLength(1);
  expect(await (await folders[0]!.files[0]!.read(signal)).text()).toBe(
    definition
  );
  expect(fetch).toHaveBeenLastCalledWith(
    'https://raw.githubusercontent.com/example/skills/' +
      sha +
      '/examples/receipt/SKILL.md',
    expect.objectContaining({ credentials: 'omit', signal })
  );
});

it.each([
  'tree/feature/new-skills/skills',
  'blob/feature/new-skills/skills/SKILL.md',
])('pins a branch containing slashes for %s', async (path) => {
  const sha = 'c'.repeat(40);
  const fetch = vi
    .fn()
    .mockResolvedValueOnce(
      Response.json([
        { ref: 'refs/heads/feature/other', object: { sha: 'd'.repeat(40) } },
        { ref: 'refs/heads/feature/new-skills', object: { sha } },
      ])
    )
    .mockResolvedValueOnce(
      Response.json({
        tree: [
          { path: 'docs/SKILL.md', type: 'blob', size: 1 },
          { path: 'skills/SKILL.md', type: 'blob', size: 1 },
        ],
      })
    );
  vi.stubGlobal('fetch', fetch);
  const source = await githubSource(
    'https://github.com/example/repo/' + path,
    signal
  );
  expect(source.files.map((file) => file.path)).toEqual(['skills/SKILL.md']);
  expect(fetch).toHaveBeenLastCalledWith(
    'https://api.github.com/repos/example/repo/git/trees/' +
      sha +
      '?recursive=1',
    expect.anything()
  );
});

it('keeps valid skills selectable when another skill exceeds its limits', async () => {
  const source = pickedSource([
    file('good/SKILL.md', definition),
    file('large/SKILL.md', definition),
    ...Array.from({ length: 256 }, (_, i) => file('large/assets/' + i)),
  ]);
  const [good, large] = await reviewSource(source, signal);
  expect(good?.name).toBe('receipt');
  expect(good?.issue).toBeUndefined();
  expect(large?.issue).toMatch(/256 files/);
});

it('finds nested skills and keeps reference documents with their parent', async () => {
  const rows = await reviewSource(
    pickedSource([
      file('SKILL.md', definition),
      file('references/SKILL.md', 'Reference'),
      file('examples/other/SKILL.md', definition.replace('receipt', 'other')),
    ]),
    signal
  );
  expect(rows.map((row) => row.name).sort()).toEqual(['other', 'receipt']);
  expect(
    rows.find((row) => row.name === 'receipt')!.files.map((file) => file.path)
  ).toContain('references/SKILL.md');
});

it('resolves scalar aliases without changing the reviewed definition', async () => {
  const text =
    '---\nlicense: &label receipt\nname: *label\ndescription: *label\n---\nRead it.';
  const [row] = await reviewSource(
    pickedSource([file('SKILL.md', text)]),
    signal
  );
  expect(row).toMatchObject({ name: 'receipt', description: 'receipt' });
  expect(await (await row!.files[0]!.read(signal)).text()).toBe(text);
});

it('flags duplicate names and malformed definitions without losing valid skills', async () => {
  const rows = await reviewSource(
    pickedSource([
      file('a/SKILL.md', definition),
      file('b/SKILL.md', definition),
      file('c/SKILL.md', definition.replace('receipt', '../outside')),
      file('d/SKILL.md', definition.replace('receipt', 'other')),
    ]),
    signal
  );
  expect(rows.filter((row) => !row.issue).map((row) => row.name)).toEqual([
    'other',
  ]);
  expect(rows[0]?.issue).toMatch(/Multiple skills/);
  expect(rows[2]?.issue).toMatch(/Invalid skill name/);
});

it('rejects unrelated GitHub URLs and incomplete listings', async () => {
  const fetch = vi
    .fn()
    .mockResolvedValueOnce(Response.json({ sha: 'e'.repeat(40) }))
    .mockResolvedValueOnce(Response.json({ truncated: true, tree: [] }));
  vi.stubGlobal('fetch', fetch);
  for (const input of [
    'https://example.org/owner/repo',
    'https://github.com/owner/repo/issues/5',
    'https://github.com/owner/repo/blob/main/a.txt',
  ]) {
    await expect(githubSource(input, signal)).rejects.toThrow(/public GitHub/);
  }
  expect(fetch).not.toHaveBeenCalled();
  await expect(
    githubSource('https://github.com/owner/repo', signal)
  ).rejects.toThrow(/partial file list/);
});

it('skips test fixtures at a GitHub repository root but accepts an explicit folder', async () => {
  const sha = 'a'.repeat(40);
  const tree = [
    { path: 'skills/dagu/SKILL.md', type: 'blob', size: 10 },
    { path: 'skills/dagu/assets/testdata/example.csv', type: 'blob', size: 10 },
    {
      path: 'conformance/spec/testdata/skills/sample/SKILL.md',
      type: 'blob',
      size: 10,
    },
  ];
  const fetch = vi.fn(async (url: string) => {
    if (url.includes('/matching-refs/'))
      return Response.json([{ ref: 'refs/heads/main', object: { sha } }]);
    return Response.json(url.includes('/commits/') ? { sha } : { tree });
  });
  vi.stubGlobal('fetch', fetch);
  const repo = 'https://github.com/example/namespace';
  const root = await githubSource(repo, signal);
  const folders = await findSkillFolders(root, signal);
  expect(folders.map((folder) => folder.path)).toEqual(['skills/dagu']);
  expect(folders[0]!.files.map((file) => file.path)).toContain(
    'assets/testdata/example.csv'
  );
  const explicit = await githubSource(
    repo + '/tree/main/conformance/spec/testdata/skills/sample',
    signal
  );
  expect(
    (await findSkillFolders(explicit, signal)).map((folder) => folder.path)
  ).toEqual(['conformance/spec/testdata/skills/sample']);
});
