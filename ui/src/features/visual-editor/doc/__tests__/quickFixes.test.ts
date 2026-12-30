// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import {
  ValidationIssueSeverity,
  ValidationIssueSource,
} from '@/api/v1/schema';
import type { ValidationIssue } from '../../contracts';
import {
  mustBeMessage,
  mustBeValue,
  NO_ID_MESSAGE,
  OUTPUTS_ID_MESSAGE,
} from '../issueMessages';
import { locateIssue } from '../issues';
import { parseDagDoc, resolveStepNames } from '../parse';
import { applyTextEdits } from '../patch';
import {
  mergeQuickFixes,
  planQuickFixes,
  planQuickFixesInRange,
  quickFixesForMarker,
  slugStepId,
  uniqueStepId,
} from '../quickFixes';

function issueOf(
  stepPath: string,
  message = OUTPUTS_ID_MESSAGE,
  severity: ValidationIssue['severity'] = ValidationIssueSeverity.error
): ValidationIssue {
  return {
    severity,
    source: ValidationIssueSource.build,
    message,
    stepPath,
  };
}

/** Applies the fixes of the issues to the text, as the Fix all button does. */
function fixAll(text: string, issues: ValidationIssue[]): string {
  const plan = planQuickFixes(parseDagDoc(text), issues);
  return applyTextEdits(text, mergeQuickFixes(plan.values()));
}

describe('slugStepId', () => {
  it.each([
    ['show title', 'show_title'],
    ['Show Title', 'Show_Title'],
    ['  show   title  ', 'show_title'],
    ['fetch-data.v2', 'fetch_data_v2'],
    ['Étape numéro 1', 'Etape_numero_1'],
    ['crème brûlée!', 'creme_brulee'],
    ['a/b\\c: d?', 'a_b_c_d'],
    ['1st step', 'step_1st_step'],
    ['output', 'step_output'],
    ['!!!', ''],
    ['日本語', ''],
    ['', ''],
  ])('turns %j into %j', (name, id) => {
    expect(slugStepId(name)).toBe(id);
  });

  it('keeps an id inside the limit of 40 characters', () => {
    expect(slugStepId('x'.repeat(100)).length).toBeLessThanOrEqual(35);
  });
});

describe('uniqueStepId', () => {
  it('takes the slug, then _1, _2, and so on', () => {
    expect(uniqueStepId('show_title', 1, new Set())).toBe('show_title');
    expect(uniqueStepId('show_title', 1, new Set(['show_title']))).toBe(
      'show_title_1'
    );
    expect(
      uniqueStepId(
        'show_title',
        1,
        new Set(['show_title', 'show_title_1', 'show_title_2'])
      )
    ).toBe('show_title_3');
  });

  it('names a step without a readable name by its position', () => {
    expect(uniqueStepId('', 3, new Set())).toBe('step_3');
    expect(uniqueStepId('', 3, new Set(['step_3']))).toBe('step_3_1');
  });
});

describe('planQuickFixes', () => {
  it('inserts the id line after the name line, nothing else changes', () => {
    const text =
      'steps:\n  - name: show title\n    run: echo hi\n  - name: b\n    run: echo\n';
    const model = parseDagDoc(text);
    const plan = planQuickFixes(model, [issueOf('steps[0]')]);
    const [fix] = [...plan.values()];
    expect(fix?.message).toBe('Add id: {id}');
    expect(fix?.params).toEqual({ id: 'show_title' });
    // One hunk: an insertion, with the indentation of the keys.
    expect(fix?.edits).toEqual([
      {
        from: text.indexOf('\n    run: echo hi'),
        to: text.indexOf('\n    run: echo hi'),
        insert: '\n    id: show_title',
      },
    ]);
    expect(applyTextEdits(text, fix!.edits)).toBe(
      'steps:\n  - name: show title\n    id: show_title\n    run: echo hi\n  - name: b\n    run: echo\n'
    );
  });

  it('puts the id after the name line when name is not the first key', () => {
    const text =
      'steps:\n  - run: echo hi\n    name: say hi # greet\n    depends: []\n';
    expect(fixAll(text, [issueOf('steps[0]')])).toBe(
      'steps:\n  - run: echo hi\n    name: say hi # greet\n    id: say_hi\n    depends: []\n'
    );
  });

  it('keeps the indentation of a list that is not indented', () => {
    const text = 'steps:\n- name: a b\n  run: echo\n';
    expect(fixAll(text, [issueOf('steps[0]')])).toBe(
      'steps:\n- name: a b\n  id: a_b\n  run: echo\n'
    );
  });

  it('inserts at the end of a file without a final line break', () => {
    const text = 'steps:\n  - run: echo\n    name: last';
    expect(fixAll(text, [issueOf('steps[0]')])).toBe(
      'steps:\n  - run: echo\n    name: last\n    id: last'
    );
  });

  it('keeps the line breaks of a CRLF file', () => {
    const text = 'steps:\r\n  - name: a b\r\n    run: echo\r\n';
    expect(fixAll(text, [issueOf('steps[0]')])).toBe(
      'steps:\r\n  - name: a b\r\n    id: a_b\r\n    run: echo\r\n'
    );
  });

  it('does not touch a name key that sits deeper in the step', () => {
    const text =
      'steps:\n  - name: call\n    action: http.request\n    with:\n      name: inner\n';
    expect(fixAll(text, [issueOf('steps[0]')])).toBe(
      'steps:\n  - name: call\n    id: call\n    action: http.request\n    with:\n      name: inner\n'
    );
  });

  it('gives no fix to a step that has an id already', () => {
    const text = 'steps:\n  - name: a\n    id: a\n    run: echo\n';
    expect(planQuickFixes(parseDagDoc(text), [issueOf('steps[0]')]).size).toBe(
      0
    );
  });

  it('gives no fix for a step with no name line, for a shorthand and for other issues', () => {
    const noName = 'steps:\n  - run: echo\n    outputs:\n      x: y\n';
    expect(
      planQuickFixes(parseDagDoc(noName), [issueOf('steps[0]')]).size
    ).toBe(0);
    const shorthand = 'steps:\n  - echo hi\n';
    expect(
      planQuickFixes(parseDagDoc(shorthand), [issueOf('steps[0]')]).size
    ).toBe(0);
    const text = 'steps:\n  - name: a\n    run: echo\n';
    expect(
      planQuickFixes(parseDagDoc(text), [
        issueOf('steps[0]', 'Action is empty.'),
      ]).size
    ).toBe(0);
  });

  it('answers the warning, the error and the message of the server alike', () => {
    const text =
      'steps:\n  - name: a\n    run: echo\n  - name: b\n    run: echo\n  - name: c\n    run: echo\n';
    const plan = planQuickFixes(parseDagDoc(text), [
      issueOf('steps[0]', NO_ID_MESSAGE, ValidationIssueSeverity.warning),
      issueOf('steps[1]', OUTPUTS_ID_MESSAGE),
      issueOf('steps[2]', 'action human.task requires an explicit id'),
    ]);
    expect(plan.size).toBe(3);
  });

  it('finds the step by its name when the path is missing', () => {
    const text = 'steps:\n  - name: a\n    run: echo\n';
    const plan = planQuickFixes(parseDagDoc(text), [
      {
        severity: ValidationIssueSeverity.error,
        source: ValidationIssueSource.build,
        message: OUTPUTS_ID_MESSAGE,
        stepName: 'a',
      },
    ]);
    expect(plan.size).toBe(1);
  });

  it('serves the warning and the error of one step with one fix', () => {
    const text =
      'steps:\n  - name: a\n    id: x\n    run: echo\n  - name: b\n    run: echo\n    outputs:\n      k: v\n';
    const plan = planQuickFixes(parseDagDoc(text), [
      issueOf('steps[1]', NO_ID_MESSAGE, ValidationIssueSeverity.warning),
      issueOf('steps[1]'),
    ]);
    expect(plan.size).toBe(2);
    expect(new Set(plan.values()).size).toBe(1);
    expect(mergeQuickFixes(plan.values())).toHaveLength(1);
  });

  it('avoids an id that exists as an id or as the name of another step', () => {
    const text =
      'steps:\n  - name: show title\n    run: echo\n  - name: x\n    id: show_title\n    run: echo\n  - name: show_title_1\n    run: echo\n';
    const [fix] = [
      ...planQuickFixes(parseDagDoc(text), [issueOf('steps[0]')]).values(),
    ];
    expect(fix?.params).toEqual({ id: 'show_title_2' });
  });

  it('lets a step take its own name as its id', () => {
    const text = 'steps:\n  - name: build\n    run: echo\n';
    const [fix] = [
      ...planQuickFixes(parseDagDoc(text), [issueOf('steps[0]')]).values(),
    ];
    expect(fix?.params).toEqual({ id: 'build' });
  });

  it('does not take its own name as its id when another step has it as id', () => {
    const text =
      'steps:\n  - name: build\n    run: echo\n  - name: compile\n    id: build\n    run: echo\n';
    const [fix] = [
      ...planQuickFixes(parseDagDoc(text), [issueOf('steps[0]')]).values(),
    ];
    expect(fix?.params).toEqual({ id: 'build_1' });
  });

  it('gives two steps with one name different ids in one batch', () => {
    // Two steps with one name: the second one is a duplicate, but the fixes
    // must not give them the same id.
    const text =
      'steps:\n  - name: show title\n    run: echo 1\n  - name: show title\n    run: echo 2\n  - name: show title\n    run: echo 3\n';
    const issues = [0, 1, 2].map((n) => issueOf(`steps[${n}]`));
    const next = fixAll(text, issues);
    expect(next).toBe(
      'steps:\n  - name: show title\n    id: show_title\n    run: echo 1\n  - name: show title\n    id: show_title_1\n    run: echo 2\n  - name: show title\n    id: show_title_2\n    run: echo 3\n'
    );
    // The result reads back with three different ids.
    const ids = parseDagDoc(next).steps.map((step) => step.id);
    expect(new Set(ids).size).toBe(3);
  });

  it('merges the hunks in ascending order', () => {
    const text =
      'steps:\n  - name: a\n    run: echo\n  - name: b\n    run: echo\n';
    const plan = planQuickFixes(parseDagDoc(text), [
      issueOf('steps[1]'),
      issueOf('steps[0]'),
    ]);
    const edits = mergeQuickFixes(plan.values());
    expect(edits.map((edit) => edit.from)).toEqual(
      [...edits.map((edit) => edit.from)].sort((a, b) => a - b)
    );
    expect(edits).toHaveLength(2);
  });
});

describe('quickFixesForMarker', () => {
  const text =
    'steps:\n  - name: show title\n    run: echo hi\n  - name: b\n    id: b\n    run: echo\n  - name: c d\n    run: echo\n';
  const model = parseDagDoc(text);
  const names = resolveStepNames(model);

  /** The marker that the editor draws for an issue. */
  function markerOf(issue: ValidationIssue) {
    const range = locateIssue(model, issue, names)!;
    return {
      message: issue.message,
      startLineNumber: range.startLine,
      startColumn: range.startColumn,
    };
  }

  it('gives the fix of the issue that the marker shows', () => {
    const first = issueOf('steps[0]', NO_ID_MESSAGE);
    const third = issueOf('steps[2]', NO_ID_MESSAGE);
    const issues = [first, third];
    expect(quickFixesForMarker(model, issues, markerOf(first))?.params).toEqual(
      { id: 'show_title' }
    );
    expect(quickFixesForMarker(model, issues, markerOf(third))?.params).toEqual(
      { id: 'c_d' }
    );
  });

  it('gives the fix that the plan of the wand gives', () => {
    const issues = [
      issueOf('steps[0]', NO_ID_MESSAGE),
      issueOf('steps[2]', NO_ID_MESSAGE),
    ];
    const plan = planQuickFixes(model, issues);
    for (const issue of issues) {
      expect(quickFixesForMarker(model, issues, markerOf(issue))).toEqual(
        plan.get(issue)
      );
    }
  });

  it('gives nothing for a marker without a fix', () => {
    const fixable = issueOf('steps[0]', NO_ID_MESSAGE);
    const other = issueOf('steps[1]', 'The action is unknown.');
    expect(
      quickFixesForMarker(model, [fixable, other], markerOf(other))
    ).toBeUndefined();
    expect(
      quickFixesForMarker(model, [fixable, other], {
        message: 'something else',
        startLineNumber: 2,
        startColumn: 5,
      })
    ).toBeUndefined();
  });

  it('gives nothing for a marker at another position', () => {
    const issue = issueOf('steps[0]', NO_ID_MESSAGE);
    const marker = { ...markerOf(issue), startLineNumber: 7 };
    expect(quickFixesForMarker(model, [issue], marker)).toBeUndefined();
  });

  it('reads the message without its position prefix', () => {
    const message = 'step requires an explicit id';
    const issue = issueOf('steps[0]', `[2:5] ${message}`);
    const marker = { ...markerOf(issue), message };
    expect(quickFixesForMarker(model, [issue], marker)).toBeDefined();
  });
});

describe('planQuickFixesInRange', () => {
  const text = [
    'name: demo',
    'steps:',
    '  - name: first one',
    '    run: echo 1',
    '',
    '  - name: second one',
    '    run: echo 2',
    '',
    '  - name: third',
    '    id: third',
    '    run: echo 3',
    '',
  ].join('\n');
  const issues = [issueOf('steps[0]'), issueOf('steps[1]')];

  it('keeps the fixes of the step, the same as the whole plan gives', () => {
    const model = parseDagDoc(text);
    const whole = planQuickFixes(model, issues);
    const inside = planQuickFixesInRange(model, issues, model.steps[1]!.range);
    expect(inside.size).toBe(1);
    expect([...inside.values()][0]).toEqual(whole.get(issues[1]!));
    const out = applyTextEdits(text, mergeQuickFixes(inside.values()));
    expect(out).toContain('  - name: second one\n    id: second_one\n');
    // The first step has no id either, but it is out of the range.
    expect(out).not.toContain('id: first_one');
    expect(out.replace('\n    id: second_one', '')).toBe(text);
  });

  it('gives nothing for a step that has no fix', () => {
    const model = parseDagDoc(text);
    expect(
      planQuickFixesInRange(model, issues, model.steps[2]!.range).size
    ).toBe(0);
  });

  it('keeps the edit at the end of the range', () => {
    // The name line is the last line of the step.
    const last = 'steps:\n  - run: echo 1\n    name: only one';
    const model = parseDagDoc(last);
    const only = [issueOf('steps[0]')];
    expect(planQuickFixesInRange(model, only, model.steps[0]!.range).size).toBe(
      1
    );
  });
});

describe('mustBeMessage and mustBeValue', () => {
  it.each([
    [true, 'with.read must be true.'],
    [false, 'with.read must be false.'],
    [3, 'with.read must be 3.'],
    [-1.5, 'with.read must be -1.5.'],
    ['auto', 'with.read must be "auto".'],
    ['a "b"', 'with.read must be "a \\"b\\"".'],
  ])('writes %j and reads it back', (value, message) => {
    expect(mustBeMessage('with.read', value)).toBe(message);
    expect(mustBeValue(message)).toEqual({ value });
  });

  it.each([
    'with.read must be equal to constant.',
    'read must be true when the step sets write',
    '[2:5] read must be true.',
    'The step must be true.',
    'with.read must be [1].',
    'with.read must be true',
    'with.read must be yes.',
  ])('reads no value in %j', (message) => {
    expect(mustBeValue(message)).toBeUndefined();
  });
});

describe('planQuickFixes: a field with one allowed value', () => {
  const text = [
    'steps:',
    '  - name: code',
    '    action: demo.check',
    '    with:',
    '      profile: default',
    '      mode: fast # kept',
    '      options:',
    '        flags:',
    '          read: false  # keep it off',
    '          write: "yes"',
    '          edit: True',
    '          search: true',
    '',
  ].join('\n');
  const model = parseDagDoc(text);

  /** The issue that the client checks give for a field of the `with`. */
  function valueIssue(
    field: string,
    value: unknown,
    severity: ValidationIssue['severity'] = ValidationIssueSeverity.error
  ): ValidationIssue {
    return {
      severity,
      source: ValidationIssueSource.build,
      message: mustBeMessage(`with.${field}`, value),
      stepPath: 'steps[0]',
      fieldPath: `steps[0].with.${field}`,
    };
  }

  const read = valueIssue('options.flags.read', true);
  const write = valueIssue('options.flags.write', true);

  it('replaces the value and nothing else of the line', () => {
    const [fix] = [...planQuickFixes(model, [read]).values()];
    expect(fix?.message).toBe('Replace with {value}');
    expect(fix?.params).toEqual({ value: 'true' });
    expect(applyTextEdits(text, fix!.edits)).toBe(
      text.replace('read: false  # keep it off', 'read: true  # keep it off')
    );
  });

  it('replaces a quoted value with the plain one', () => {
    const [fix] = [...planQuickFixes(model, [write]).values()];
    expect(applyTextEdits(text, fix!.edits)).toBe(
      text.replace('write: "yes"', 'write: true')
    );
  });

  it('writes a string that needs quotes with quotes', () => {
    const mode = valueIssue('mode', 'fast: 1');
    const [fix] = [...planQuickFixes(model, [mode]).values()];
    expect(fix?.params).toEqual({ value: '"fast: 1"' });
    expect(applyTextEdits(text, fix!.edits)).toBe(
      text.replace('mode: fast # kept', 'mode: "fast: 1" # kept')
    );
    const plain = valueIssue('mode', 'slow');
    const [other] = [...planQuickFixes(model, [plain]).values()];
    expect(other?.params).toEqual({ value: 'slow' });
    // A comma or a bracket would end the value inside a flow mapping.
    const flow = valueIssue('mode', 'a,b');
    const [quoted] = [...planQuickFixes(model, [flow]).values()];
    expect(quoted?.params).toEqual({ value: '"a,b"' });
  });

  it('gives all the fixes of the file to the wand, in one edit', () => {
    const plan = planQuickFixes(model, [read, write]);
    expect(plan.size).toBe(2);
    expect(applyTextEdits(text, mergeQuickFixes(plan.values()))).toBe(
      text
        .replace('read: false', 'read: true')
        .replace('write: "yes"', 'write: true')
    );
  });

  it('serves two issues of one field with one fix', () => {
    const again = { ...read, severity: ValidationIssueSeverity.warning };
    const plan = planQuickFixes(model, [read, again]);
    expect(plan.size).toBe(2);
    expect(new Set(plan.values()).size).toBe(1);
    expect(mergeQuickFixes(plan.values())).toHaveLength(1);
  });

  it('gives no fix when the field has the value already', () => {
    // True is a boolean in YAML 1.2: the value is right.
    const edit = valueIssue('options.flags.edit', true);
    expect(planQuickFixes(model, [edit]).size).toBe(0);
  });

  it('gives no fix for a notice, for a field that is not there or is not a scalar', () => {
    const notice = valueIssue(
      'options.flags.read',
      true,
      ValidationIssueSeverity.notice
    );
    const missing = valueIssue('options.flags.shell', true);
    const wrongType = valueIssue('options.flags', true);
    const noPath = { ...read, fieldPath: undefined };
    expect(
      planQuickFixes(model, [notice, missing, wrongType, noPath]).size
    ).toBe(0);
  });

  it('gives no fix for a block scalar, whose header holds the comment', () => {
    const block = [
      'steps:',
      '  - name: code',
      '    with:',
      '      mode: |- # kept',
      '        fast',
      '',
    ].join('\n');
    const issue = valueIssue('mode', 'slow');
    expect(planQuickFixes(parseDagDoc(block), [issue]).size).toBe(0);
  });

  it('gives no fix for a field that must be null', () => {
    // A `type: "null"` rule writes the same message, and its value may be
    // one branch of a choice.
    const nullValue = valueIssue('options.flags.read', null);
    expect(planQuickFixes(model, [nullValue]).size).toBe(0);
  });

  it('gives no fix for the message of the server', () => {
    const server = {
      ...read,
      message: 'read must be true when the step sets write',
    };
    expect(planQuickFixes(model, [server]).size).toBe(0);
  });

  it('plans it next to the fix of a step without an id', () => {
    const noId = issueOf('steps[0]');
    const plan = planQuickFixes(model, [read, noId]);
    expect(plan.size).toBe(2);
    expect(plan.get(read)?.message).toBe('Replace with {value}');
    expect(plan.get(noId)?.message).toBe('Add id: {id}');
    const next = applyTextEdits(text, mergeQuickFixes(plan.values()));
    expect(next).toContain('  - name: code\n    id: code\n');
    expect(next).toContain('read: true  # keep it off');
  });

  it('gives the fix to the marker of the issue, as the lightbulb asks for it', () => {
    const names = resolveStepNames(model);
    const range = locateIssue(model, read, names)!;
    const fix = quickFixesForMarker(
      model,
      [read, write],
      {
        message: read.message,
        startLineNumber: range.startLine,
        startColumn: range.startColumn,
      },
      names
    );
    expect(fix).toEqual(planQuickFixes(model, [read, write]).get(read));
    expect(range.startLine).toBe(9);
  });

  it('keeps the fix of a step inside its range', () => {
    const inside = planQuickFixesInRange(model, [read], model.steps[0]!.range);
    expect(inside.size).toBe(1);
  });
});

describe('planQuickFixes: a word of a command', () => {
  const loadFix = {
    find: './scripts/load.sh',
    replace: '"$DAG_DIR/scripts/load.sh"',
  };

  function wordIssue(fix = loadFix): ValidationIssue {
    return {
      severity: ValidationIssueSeverity.warning,
      source: ValidationIssueSource.host,
      message: 'step "load": scripts/load.sh is not in the folder of the run.',
      stepPath: 'steps[0]',
      fix,
    };
  }

  it.each([
    [
      'in one line, which then starts with a quote',
      'steps:\n  - id: load\n    run: ./scripts/load.sh --all\n',
      'steps:\n  - id: load\n    run: |\n      "$DAG_DIR/scripts/load.sh" --all\n',
    ],
    [
      'in one line, after the program',
      'steps:\n  - run: sh ./scripts/load.sh --all # nightly\n',
      'steps:\n  - run: sh "$DAG_DIR/scripts/load.sh" --all # nightly\n',
    ],
    [
      'in a block',
      'steps:\n  - run: |\n      set -e\n      ./scripts/load.sh --all\n',
      'steps:\n  - run: |\n      set -e\n      "$DAG_DIR/scripts/load.sh" --all\n',
    ],
    [
      'in a list',
      'steps:\n  - run:\n      - echo start\n      - ./scripts/load.sh --all\n',
      'steps:\n  - run:\n      - echo start\n      - |\n        "$DAG_DIR/scripts/load.sh" --all\n',
    ],
    [
      'in YAML quotes',
      'steps:\n  - run: "sh ./scripts/load.sh"\n',
      'steps:\n  - run: "sh \\"$DAG_DIR/scripts/load.sh\\""\n',
    ],
    [
      'in a step in its short form',
      'steps:\n  - ./scripts/load.sh\n',
      'steps:\n  - |\n    "$DAG_DIR/scripts/load.sh"\n',
    ],
  ])('replaces the word %s', (_, text, fixed) => {
    expect(fixAll(text, [wordIssue()])).toBe(fixed);
  });

  it('replaces a word in shell quotes with the word in quotes', () => {
    const fix = { find: '"./scripts/load.sh"', replace: loadFix.replace };
    expect(
      fixAll('steps:\n  - run: sh "./scripts/load.sh" --all\n', [
        wordIssue(fix),
      ])
    ).toBe('steps:\n  - run: sh "$DAG_DIR/scripts/load.sh" --all\n');
  });

  it.each([
    [
      'the word twice',
      'steps:\n  - run: cat ./scripts/load.sh ./scripts/load.sh\n',
    ],
    [
      'the word only inside another',
      'steps:\n  - run: cat ./scripts/load.sh.bak\n',
    ],
    [
      'a flow list, which takes no block',
      'steps:\n  - run: [./scripts/load.sh]\n',
    ],
    [
      'a comment after a line that would become a block',
      'steps:\n  - run: ./scripts/load.sh # nightly\n',
    ],
  ])('offers no fix for %s', (_, text) => {
    expect(planQuickFixes(parseDagDoc(text), [wordIssue()]).size).toBe(0);
  });
});
