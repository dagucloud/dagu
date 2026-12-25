// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import type { JSONSchema } from '../../contracts';
import { checkStepSchema, checkStepSchemaErrors } from '../stepSchemaCheck';
import { schemaSample } from './fixtures';
import { realSchema } from './realSchema';

describe('checkStepSchema', () => {
  it('gives no message for a valid step', () => {
    expect(
      checkStepSchema(schemaSample, {
        name: 'fetch',
        action: 'http.request',
        with: { method: 'GET', url: 'https://a' },
      })
    ).toEqual([]);
  });

  it('names an unknown key', () => {
    const messages = checkStepSchema(schemaSample, {
      name: 'a',
      run: 'x',
      colour: 'red',
    });
    expect(messages.some((m) => m.includes('colour'))).toBe(true);
  });

  // `constructor` is a member of Object.prototype, not a step property.
  it('names an unknown key that every object has', () => {
    const messages = checkStepSchema(schemaSample, {
      name: 'a',
      run: 'x',
      constructor: 'x',
    });
    expect(messages.some((m) => m.includes('constructor'))).toBe(true);
  });

  it('reports a wrong type with its path', () => {
    const messages = checkStepSchema(schemaSample, {
      name: 'a',
      timeout_sec: 'soon',
    });
    expect(messages.some((m) => m.startsWith('/timeout_sec'))).toBe(true);
  });

  it('gives no message for a schema without a step definition', () => {
    expect(checkStepSchema({ type: 'object' }, { anything: true })).toEqual([]);
  });

  it('checks the with block of the step action', () => {
    const messages = checkStepSchema(schemaSample, {
      name: 'a',
      action: 'http.request',
      with: { method: 'GET' },
    });
    expect(messages.some((m) => m.includes('url'))).toBe(true);
  });

  // The first compile of a DAG schema part is slow in jsdom on a busy machine.
  it.skipIf(!realSchema)(
    'checks a step against the DAG schema',
    { timeout: 30000 },
    () => {
      expect(
        checkStepSchema(realSchema!, { name: 'a', run: 'echo hi' })
      ).toEqual([]);
      expect(
        checkStepSchema(realSchema!, { name: 'a', run: 'x', colour: 1 }).length
      ).toBeGreaterThan(0);
      expect(
        checkStepSchema(realSchema!, {
          name: 'a',
          action: 'http.request',
          with: { method: 'GET', url: 3 },
        }).some((m) => m.startsWith('/with/url'))
      ).toBe(true);
    }
  );

  // A run step takes the shell settings in `with`, as the DAG schema says.
  it.skipIf(!realSchema)(
    'checks the with block of a run step',
    { timeout: 30000 },
    () => {
      expect(
        checkStepSchema(realSchema!, {
          name: 'a',
          run: 'echo hi',
          with: { shell: 'bash' },
        })
      ).toEqual([]);
      const messages = checkStepSchema(realSchema!, {
        name: 'a',
        run: 'echo hi',
        with: { shell_args: 42, colour: 'red' },
      });
      expect(messages.some((m) => m.startsWith('/with/shell_args'))).toBe(true);
      expect(messages.some((m) => m.includes('colour'))).toBe(true);
    }
  );
});

describe('checkStepSchemaErrors', () => {
  it('gives every failed rule, with its path and the missing key', () => {
    const errors = checkStepSchemaErrors(schemaSample, {
      name: 'a',
      action: 'http.request',
      with: { method: 'GET' },
      timeout_sec: 'soon',
      colour: 'red',
    });
    expect(errors).toEqual(
      expect.arrayContaining([
        expect.objectContaining({
          instancePath: '/with',
          keyword: 'required',
          property: 'url',
        }),
        expect.objectContaining({
          instancePath: '/timeout_sec',
          keyword: 'type',
        }),
        expect.objectContaining({
          keyword: 'additionalProperties',
          property: 'colour',
        }),
      ])
    );
  });

  it.skipIf(!realSchema)(
    'checks the steps of a foreach body, at any depth',
    { timeout: 30000 },
    () => {
      const foreach = (step: unknown) => ({
        name: 'each',
        foreach: { items: ['a'], steps: [{ name: 'ok', run: 'x' }, step] },
      });
      const wrong = {
        name: 'b',
        action: 'http.request',
        with: { method: 'GET', url: 3 },
      };
      const paths = (value: unknown) =>
        checkStepSchemaErrors(realSchema!, value).map((e) => e.instancePath);
      expect(paths(foreach({ name: 'b', run: 'x' }))).toEqual([]);
      expect(paths(foreach(wrong))).toContain('/foreach/steps/1/with/url');
      expect(paths(foreach(foreach(wrong)))).toContain(
        '/foreach/steps/1/foreach/steps/1/with/url'
      );
      // The rules of the body itself still hold.
      expect(paths(foreach({ name: 'b', action: 'human.task' }))).toContain(
        '/foreach/steps/1'
      );
      expect(paths(foreach('text'))).toContain('/foreach/steps/1');
    }
  );

  // The dereferenced DAG schema keeps its recursive rules as references.
  it.skipIf(!realSchema)(
    'checks a value under a recursive rule',
    { timeout: 30000 },
    () => {
      const errors = checkStepSchemaErrors(realSchema!, {
        name: 'a',
        action: 'computer.run',
        with: {
          handle: [
            {
              when: {
                element: {
                  role: 'button',
                  name: 'OK',
                  in: { role: 'nope', name: 'Dialog' },
                },
              },
            },
          ],
        },
      });
      expect(errors).toContainEqual(
        expect.objectContaining({
          instancePath: '/with/handle/0/when/element/in/role',
          keyword: 'enum',
        })
      );
    }
  );

  // `constructor` is a member of Object.prototype, and a definition name.
  it('checks a rule that refers to a definition named constructor', () => {
    const schema = {
      type: 'object',
      definitions: {
        constructor: { type: 'string' },
        step: {
          type: 'object',
          properties: {
            name: { type: 'string' },
            note: { $ref: '#/definitions/constructor' },
          },
        },
      },
    } as JSONSchema;
    expect(
      checkStepSchemaErrors(schema, { name: 'a', note: 3 })
    ).toContainEqual(
      expect.objectContaining({ instancePath: '/note', keyword: 'type' })
    );
  });

  // A reference escapes `/` as `~1` in a definition name.
  it('checks a rule that refers to a definition with an escaped name', () => {
    const schema = {
      type: 'object',
      definitions: {
        'a/b': { type: 'string' },
        step: {
          type: 'object',
          properties: {
            name: { type: 'string' },
            note: { $ref: '#/definitions/a~1b' },
          },
        },
      },
    } as JSONSchema;
    expect(
      checkStepSchemaErrors(schema, { name: 'a', note: 3 })
    ).toContainEqual(
      expect.objectContaining({ instancePath: '/note', keyword: 'type' })
    );
  });

  it('gives none for a valid step and for a value that is no step', () => {
    expect(
      checkStepSchemaErrors(schemaSample, { name: 'a', run: 'x' })
    ).toEqual([]);
    expect(checkStepSchemaErrors(schemaSample, 'x')).toEqual([]);
  });

  it('gives the allowed values of a const or an enum, and tells a choice apart', () => {
    const schema: JSONSchema = {
      type: 'object',
      definitions: {
        onlyA: { const: 'a' },
        step: {
          type: 'object',
          properties: {
            flag: { const: true },
            format: { enum: ['json'] },
            mode: { oneOf: [{ const: 'a' }, { enum: ['b', 'c'] }] },
            picked: {
              oneOf: [{ $ref: '#/definitions/onlyA' }, { const: 'b' }],
            },
            worktree: {
              type: 'object',
              properties: {
                base: { type: 'string' },
                create: { type: 'boolean' },
              },
              if: { required: ['base'] },
              then: { properties: { create: { const: true } } },
            },
          },
        },
      },
    };
    const errors = checkStepSchemaErrors(schema, {
      flag: false,
      format: 'xml',
      mode: 'z',
      picked: 'z',
      worktree: { base: 'main', create: false },
    });
    const at = (path: string) =>
      errors.filter((error) => error.instancePath === path);
    expect(at('/flag')).toEqual([
      expect.objectContaining({
        keyword: 'const',
        allowedValues: [true],
        inChoice: false,
      }),
    ]);
    expect(at('/format')).toEqual([
      expect.objectContaining({
        keyword: 'enum',
        allowedValues: ['json'],
        inChoice: false,
      }),
    ]);
    // Each branch of a choice names its own values: none of them is the only one.
    expect(at('/mode').filter((error) => error.allowedValues)).toEqual([
      expect.objectContaining({ allowedValues: ['a'], inChoice: true }),
      expect.objectContaining({ allowedValues: ['b', 'c'], inChoice: true }),
    ]);
    // The path of a rule behind a `$ref` starts at the definition, so it
    // does not show the branch that refers to it.
    expect(at('/picked').filter((error) => error.allowedValues)).toEqual([
      expect.objectContaining({ allowedValues: ['a'], inChoice: true }),
      expect.objectContaining({ allowedValues: ['b'], inChoice: true }),
    ]);
    // A rule of a condition holds only while the condition does.
    expect(at('/worktree/create')).toEqual([
      expect.objectContaining({ allowedValues: [true], inChoice: true }),
    ]);
  });
});
