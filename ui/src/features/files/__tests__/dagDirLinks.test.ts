// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { dagDirFolder, dagDirLinks } from '../dagDirLinks';

describe('dagDirLinks', () => {
  // [name, command, folder of the DAG file, files of the DAG directory]
  it.each<[string, string, string, string[]]>([
    [
      'a plain path',
      'sh $DAG_DIR/scripts/load.sh > out.csv',
      '',
      ['scripts/load.sh'],
    ],
    [
      'a path in quotes',
      'sh "$DAG_DIR/scripts/load.sh"',
      '',
      ['scripts/load.sh'],
    ],
    [
      'quotes around a part',
      'sh "$DAG_DIR"/scripts/"load.sh"',
      '',
      ['scripts/load.sh'],
    ],
    [
      'single quotes around a part',
      "sh $DAG_DIR/'my scripts'/load.sh",
      '',
      ['my scripts/load.sh'],
    ],
    ['braces', 'psql -f "${DAG_DIR}/sql/daily.sql"', '', ['sql/daily.sql']],
    [
      'the reference of Dagu',
      'cat ${context.paths.dag_dir}/data.csv',
      '',
      ['data.csv'],
    ],
    [
      'a folder with a space',
      'sh "$DAG_DIR/my scripts/load.sh"',
      '',
      ['my scripts/load.sh'],
    ],
    [
      'an apostrophe in double quotes',
      `echo "it's" "$DAG_DIR/a.txt"\npsql -f "$DAG_DIR/John's sql/load.sql"`,
      '',
      ['a.txt', "John's sql/load.sql"],
    ],
    [
      'a DAG in a subfolder',
      'sh "$DAG_DIR/scripts/load.sh"',
      'team/etl',
      ['team/etl/scripts/load.sh'],
    ],
    [
      '.. in the DAG directory',
      'sh "$DAG_DIR/../lib/lib.sh"',
      'etl',
      ['lib/lib.sh'],
    ],
    ['.. out of the DAG directory', 'sh "$DAG_DIR/../lib/lib.sh"', '', []],
    [
      '. and a double slash',
      'sh $DAG_DIR/./scripts//load.sh',
      '',
      ['scripts/load.sh'],
    ],
    [
      'a value of an option',
      'run --config=$DAG_DIR/conf.yaml',
      '',
      ['conf.yaml'],
    ],
    [
      'two paths and a pipe',
      'cat $DAG_DIR/a.txt|diff - "$DAG_DIR/b.txt";',
      '',
      ['a.txt', 'b.txt'],
    ],
    ['the same path twice', 'cat $DAG_DIR/a.txt $DAG_DIR/a.txt', '', ['a.txt']],
    [
      'a line of a script',
      'set -e\n"$DAG_DIR/scripts/load.sh" --all\n',
      '',
      ['scripts/load.sh'],
    ],
    [
      'PowerShell on Windows',
      'pwsh -File "$env:DAG_DIR\\scripts\\load.ps1"',
      '',
      ['scripts/load.ps1'],
    ],
    [
      'cmd on Windows',
      '"%DAG_DIR%\\scripts\\load.cmd"',
      'etl',
      ['etl/scripts/load.cmd'],
    ],
    ['another reference', 'sh "$DAG_DIR/scripts/$NAME.sh"', '', []],
    ['another reference in braces', 'sh "$DAG_DIR/${FILE}"', '', []],
    ['a glob', 'cat $DAG_DIR/sql/*.sql', '', []],
    ['brace expansion', 'cat $DAG_DIR/{a,b}.txt', '', []],
    ['another variable', 'sh $DAG_DIRECTORY/x', '', []],
    ['an escaped dollar', 'sh \\$DAG_DIR/x', '', []],
    ['single quotes', "echo '$DAG_DIR/x'", '', []],
    ['a default value', 'sh "${DAG_DIR:-.}/x"', '', []],
    ['an escaped space', 'sh $DAG_DIR/my\\ scripts/load.sh', '', []],
    ['the folder itself', 'cd "$DAG_DIR" && ls', '', []],
    ['a folder', 'ls "$DAG_DIR/scripts/"', '', []],
    ['the middle of a word', 'cat x$DAG_DIR/a.txt', '', []],
    ['a word in double quotes', 'sh -c "cat $DAG_DIR/a.txt"', '', []],
    ['no separator', 'cat $DAG_DIR.txt', '', []],
    [
      'a comment',
      "# don't run $DAG_DIR/old.sh\ncat $DAG_DIR/a.txt",
      '',
      ['a.txt'],
    ],
  ])('%s', (_, command, folder, links) => {
    expect(dagDirLinks(command, folder)).toEqual(links);
  });
});

describe('dagDirFolder', () => {
  const run = 'steps:\n  - run: sh "$DAG_DIR/load.sh" ${DAG_DIR} %DAG_DIR%\n';

  // [name, file in the DAG directory, text of the file, env, folder]
  it.each<[string, string | undefined, string, string[], string | null]>([
    ['a file at the top', 'etl.yaml', run, [], ''],
    ['a file in a subfolder', 'team/etl/daily.yaml', run, [], 'team/etl'],
    ['no file', undefined, run, [], null],
    ['env of the DAG', 'etl.yaml', `env:\n  - DAG_DIR: /srv\n${run}`, [], null],
    ['a secret', 'etl.yaml', `secrets:\n  - name: DAG_DIR\n${run}`, [], null],
    ['an output variable', 'etl.yaml', `${run}    output: DAG_DIR\n`, [], null],
    ['env of the base config', 'etl.yaml', run, ['DAG_DIR=/srv'], null],
    ['no text', 'etl.yaml', '', [], null],
  ])('%s', (_, filePath, spec, env, folder) => {
    expect(dagDirFolder(filePath, spec, env)).toBe(folder);
  });
});
