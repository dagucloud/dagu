// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  dereferenceSchema,
  getSchemaAtPath,
  toPropertyInfo,
  type JSONSchema,
} from '@/lib/schema-utils';
import { describe, expect, it } from 'vitest';
import { realSchema } from '@/features/visual-editor/inspector/__tests__/realSchema';
import {
  buildAugmentedDAGSchema,
  extractLocalCustomDefinitionHints,
  mergeCustomActionHints,
  mergeLegacyDefinitionHints,
} from '../customActionSchema';

const baseSchema: JSONSchema = {
  type: 'object',
  properties: {
    steps: {
      type: 'array',
      items: {
        $ref: '#/definitions/step',
      },
    },
  },
  definitions: {
    executorType: {
      anyOf: [
        {
          type: 'string',
          enum: ['command'],
        },
        {
          type: 'string',
          pattern: '^[A-Za-z][A-Za-z0-9_-]*$',
        },
      ],
    },
    actionName: {
      anyOf: [
        {
          type: 'string',
          enum: ['log.write', 'http.request'],
        },
        {
          type: 'string',
          pattern: '^[A-Za-z][A-Za-z0-9_-]*(\\.[A-Za-z][A-Za-z0-9_-]*)*$',
        },
      ],
    },
    step: {
      type: 'object',
      properties: {
        name: {
          type: 'string',
        },
        type: {
          $ref: '#/definitions/executorType',
        },
        action: {
          $ref: '#/definitions/actionName',
        },
        with: {
          type: 'object',
        },
        config: {
          type: 'object',
          deprecated: true,
          doNotSuggest: true,
        },
      },
      allOf: [],
    },
  },
};

const baseSchemaWithExecutorObject: JSONSchema = {
  type: 'object',
  properties: {
    steps: {
      type: 'array',
      items: {
        $ref: '#/definitions/step',
      },
    },
  },
  definitions: {
    executorType: {
      anyOf: [
        {
          type: 'string',
          enum: ['command'],
        },
        {
          type: 'string',
          pattern: '^[A-Za-z][A-Za-z0-9_-]*$',
        },
      ],
    },
    actionName: {
      anyOf: [
        {
          type: 'string',
          enum: ['log.write', 'http.request'],
        },
        {
          type: 'string',
          pattern: '^[A-Za-z][A-Za-z0-9_-]*(\\.[A-Za-z][A-Za-z0-9_-]*)*$',
        },
      ],
    },
    executorObject: {
      type: 'object',
      properties: {
        type: {
          $ref: '#/definitions/executorType',
        },
        action: {
          $ref: '#/definitions/actionName',
        },
        with: {
          type: 'object',
        },
        config: {
          type: 'object',
          deprecated: true,
          doNotSuggest: true,
        },
      },
      allOf: [],
    },
    step: {
      type: 'object',
      properties: {
        name: {
          type: 'string',
        },
        type: {
          $ref: '#/definitions/executorType',
        },
        action: {
          $ref: '#/definitions/actionName',
        },
        with: {
          type: 'object',
        },
        config: {
          type: 'object',
          deprecated: true,
          doNotSuggest: true,
        },
        executor: {
          $ref: '#/definitions/executorObject',
        },
      },
      allOf: [],
    },
  },
};

const dereferencedBaseSchema = dereferenceSchema(baseSchema);

const baseSchemaWithConditionalRules = dereferenceSchema({
  type: 'object',
  properties: {
    steps: {
      type: 'array',
      items: {
        $ref: '#/definitions/step',
      },
    },
  },
  definitions: {
    executorType: {
      anyOf: [
        {
          type: 'string',
          enum: ['command', 'http'],
        },
        {
          type: 'string',
          pattern: '^[A-Za-z][A-Za-z0-9_-]*$',
        },
      ],
    },
    actionName: {
      anyOf: [
        {
          type: 'string',
          enum: ['log.write', 'http.request'],
        },
        {
          type: 'string',
          pattern: '^[A-Za-z][A-Za-z0-9_-]*(\\.[A-Za-z][A-Za-z0-9_-]*)*$',
        },
      ],
    },
    httpConfig: {
      type: 'object',
      properties: {
        url: {
          type: 'string',
        },
      },
    },
    step: {
      type: 'object',
      properties: {
        name: {
          type: 'string',
        },
        type: {
          $ref: '#/definitions/executorType',
        },
        action: {
          $ref: '#/definitions/actionName',
        },
        config: {
          type: 'object',
        },
      },
      allOf: [
        {
          if: {
            properties: {
              type: {
                const: 'http',
              },
            },
          },
          then: {
            properties: {
              with: {
                $ref: '#/definitions/httpConfig',
              },
              config: {
                $ref: '#/definitions/httpConfig',
                deprecated: true,
                doNotSuggest: true,
              },
            },
          },
        },
      ],
    },
  },
});

describe('customActionSchema', () => {
  it('extracts local legacy step_types definitions from YAML', () => {
    const result = extractLocalCustomDefinitionHints(`
step_types:
  greet:
    type: command
    description: Send a greeting
    input_schema:
      type: object
      additionalProperties: false
      required: [message]
      properties:
        message:
          type: string
    template:
      exec:
        command: echo
        args:
          - {$input: message}
`);

    expect(result.ok).toBe(true);
    expect(result.legacyDefinitions).toHaveLength(1);
    expect(result.legacyDefinitions[0]).toMatchObject({
      name: 'greet',
      targetType: 'command',
      description: 'Send a greeting',
    });
  });

  it('extracts local custom actions from YAML', () => {
    const result = extractLocalCustomDefinitionHints(`
actions:
  slack.notify:
    description: Send Slack notification
    input_schema:
      type: object
      additionalProperties: false
      required: [text]
      properties:
        text:
          type: string
    template:
      action: http.request
      with:
        method: POST
        url: \${SLACK_WEBHOOK_URL}
        body: {$input: text}
`);

    expect(result.ok).toBe(true);
    expect(result.actions).toHaveLength(1);
    expect(result.actions[0]).toMatchObject({
      name: 'slack.notify',
      description: 'Send Slack notification',
    });
  });

  it('preserves legacy output schemas for hint equality', () => {
    const result = extractLocalCustomDefinitionHints(`
step_types:
  classify:
    type: command
    input_schema:
      type: object
      properties: {}
    output_schema:
      type: object
      required: [category]
      properties:
        category:
          type: string
    template:
      command: echo '{}'
`);

    expect(result.ok).toBe(true);
    expect(result.legacyDefinitions[0]?.outputSchema).toMatchObject({
      type: 'object',
      required: ['category'],
      properties: {
        category: { type: 'string' },
      },
    });
  });

  it('preserves the local definition when it overrides an inherited name', () => {
    const merged = mergeLegacyDefinitionHints(
      [
        {
          name: 'greet',
          targetType: 'command',
          inputSchema: {
            type: 'object',
            properties: {
              message: { type: 'string' },
            },
          },
        },
      ],
      [
        {
          name: 'greet',
          targetType: 'command',
          inputSchema: {
            type: 'object',
            properties: {
              count: { type: 'integer' },
            },
          },
        },
      ]
    );

    const schema = buildAugmentedDAGSchema(baseSchema, merged);
    const propertySchema = getSchemaAtPath(
      schema,
      ['steps', '0', 'with', 'count'],
      `
steps:
  - type: greet
    with:
      count: 1
`
    );

    expect(propertySchema).toMatchObject({ type: 'integer' });
  });

  it('preserves the local custom action definition when it overrides an inherited name', () => {
    const merged = mergeCustomActionHints(
      [
        {
          name: 'slack.notify',
          inputSchema: {
            type: 'object',
            properties: {
              text: { type: 'string' },
            },
          },
        },
      ],
      [
        {
          name: 'slack.notify',
          inputSchema: {
            type: 'object',
            properties: {
              channel: { type: 'string' },
            },
          },
        },
      ]
    );

    const schema = buildAugmentedDAGSchema(baseSchema, [], merged);
    const propertySchema = getSchemaAtPath(
      schema,
      ['steps', '0', 'with', 'channel'],
      `
steps:
  - action: slack.notify
    with:
      channel: release
`
    );

    expect(propertySchema).toMatchObject({ type: 'string' });
  });

  it('augments dereferenced step schemas with legacy definition with inference', () => {
    const schema = buildAugmentedDAGSchema(dereferencedBaseSchema, [
      {
        name: 'greet',
        targetType: 'command',
        inputSchema: {
          type: 'object',
          properties: {
            count: { type: 'integer' },
          },
        },
      },
    ]);

    const propertySchema = getSchemaAtPath(
      schema,
      ['steps', '0', 'with', 'count'],
      `
steps:
  - type: greet
    with:
      count: 1
`
    );

    expect(propertySchema).toMatchObject({ type: 'integer' });
  });

  it('shows builtin and legacy definition names in type docs for dereferenced schemas', () => {
    const schema = buildAugmentedDAGSchema(dereferencedBaseSchema, [
      {
        name: 'greet',
        targetType: 'command',
        description: 'Send a greeting',
        inputSchema: {
          type: 'object',
          properties: {
            message: { type: 'string' },
          },
        },
      },
    ]);

    const typeSchema = getSchemaAtPath(
      schema,
      ['steps', '0', 'type'],
      `
steps:
  - type: greet
`
    );
    const propertyInfo = toPropertyInfo(typeSchema, 'type', [
      'steps',
      '0',
      'type',
    ]);

    expect(propertyInfo?.enum).toEqual(
      expect.arrayContaining(['command', 'greet'])
    );
  });

  it('shows builtin and custom action names in action docs for dereferenced schemas', () => {
    const schema = buildAugmentedDAGSchema(
      dereferencedBaseSchema,
      [],
      [
        {
          name: 'slack.notify',
          description: 'Send Slack notification',
          inputSchema: {
            type: 'object',
            properties: {
              text: { type: 'string' },
            },
          },
        },
      ]
    );

    const actionSchema = getSchemaAtPath(
      schema,
      ['steps', '0', 'action'],
      `
steps:
  - action: slack.notify
`
    );
    const propertyInfo = toPropertyInfo(actionSchema, 'action', [
      'steps',
      '0',
      'action',
    ]);

    expect(propertyInfo?.enum).toEqual(
      expect.arrayContaining(['log.write', 'slack.notify'])
    );
  });

  it('does not augment executor objects that only reuse type/config fields', () => {
    const schema = buildAugmentedDAGSchema(baseSchemaWithExecutorObject, [
      {
        name: 'greet',
        targetType: 'command',
        inputSchema: {
          type: 'object',
          properties: {
            message: { type: 'string' },
          },
        },
      },
    ]);

    const typeSchema = getSchemaAtPath(
      schema,
      ['steps', '0', 'executor', 'type'],
      `
steps:
  - name: example
    executor:
      type: command
`
    );
    const propertyInfo = toPropertyInfo(typeSchema, 'type', [
      'steps',
      '0',
      'executor',
      'type',
    ]);

    expect(propertyInfo?.enum).toEqual(['command']);
  });

  it('resolves internal refs inside local custom input schemas', () => {
    const schema = buildAugmentedDAGSchema(baseSchema, [
      {
        name: 'greet',
        targetType: 'command',
        inputSchema: {
          type: 'object',
          properties: {
            profile: {
              $ref: '#/definitions/profile',
            },
          },
          definitions: {
            profile: {
              type: 'object',
              properties: {
                message: {
                  type: 'string',
                },
              },
            },
          },
        },
      },
    ]);

    const propertySchema = getSchemaAtPath(
      schema,
      ['steps', '0', 'with', 'profile', 'message'],
      `
steps:
  - type: greet
    with:
      profile:
        message: hello
`
    );

    expect(propertySchema).toMatchObject({ type: 'string' });
  });

  it('does not augment nested legacy input schemas that only resemble steps', () => {
    const schema = buildAugmentedDAGSchema(dereferencedBaseSchema, [
      {
        name: 'greet',
        targetType: 'command',
        inputSchema: {
          type: 'object',
          properties: {
            nested: {
              type: 'object',
              properties: {
                type: {
                  type: 'string',
                },
                config: {
                  type: 'string',
                },
              },
            },
          },
        },
      },
    ]);

    const nestedTypeSchema = getSchemaAtPath(
      schema,
      ['steps', '0', 'with', 'nested', 'type'],
      `
steps:
  - type: greet
    with:
      nested:
        type: internal
`
    );
    const nestedConfigSchema = getSchemaAtPath(
      schema,
      ['steps', '0', 'with', 'nested', 'config'],
      `
steps:
  - type: greet
    with:
      nested:
        config: value
`
    );

    expect(nestedTypeSchema).toEqual({ type: 'string' });
    expect(nestedConfigSchema).toEqual({ type: 'string' });
  });

  it('marks conditional step properties as non-suggestable to avoid duplicate completions', () => {
    const schema = buildAugmentedDAGSchema(baseSchemaWithConditionalRules, [
      {
        name: 'greet',
        targetType: 'command',
        inputSchema: {
          type: 'object',
          properties: {
            message: { type: 'string' },
          },
        },
      },
    ]);

    const stepSchema = getSchemaAtPath(schema, ['steps', '0']) as JSONSchema;
    expect(Array.isArray(stepSchema.allOf)).toBe(true);

    const httpRule = stepSchema.allOf?.find(
      (rule) =>
        (rule.if as JSONSchema | undefined)?.properties?.type?.const === 'http'
    ) as JSONSchema | undefined;
    const greetRule = stepSchema.allOf?.find(
      (rule) =>
        (rule.if as JSONSchema | undefined)?.properties?.type?.const === 'greet'
    ) as JSONSchema | undefined;

    expect(httpRule?.if?.properties?.type).toMatchObject({
      const: 'http',
      doNotSuggest: true,
    });
    expect(httpRule?.then?.properties?.with).toMatchObject({
      doNotSuggest: true,
    });
    expect(greetRule?.if?.properties?.type).toMatchObject({
      const: 'greet',
      doNotSuggest: true,
    });
    expect(greetRule?.then?.properties?.with).toMatchObject({
      doNotSuggest: true,
    });
  });

  it('handles recursive internal refs without infinite recursion', () => {
    const recursiveSchema = dereferenceSchema({
      type: 'object',
      properties: {
        node: {
          $ref: '#/definitions/node',
        },
      },
      definitions: {
        node: {
          type: 'object',
          properties: {
            value: {
              type: 'string',
            },
            next: {
              $ref: '#/definitions/node',
            },
          },
        },
      },
    });

    const valueSchema = getSchemaAtPath(recursiveSchema, [
      'node',
      'next',
      'value',
    ]);
    const propertyInfo = toPropertyInfo(
      recursiveSchema.properties?.node as JSONSchema,
      'node',
      ['node']
    );

    expect(valueSchema).toMatchObject({ type: 'string' });
    expect(propertyInfo?.properties?.next).toBeDefined();
  });

  it('marks invalid YAML extraction as unsuccessful', () => {
    const result = extractLocalCustomDefinitionHints(`
step_types:
  greet:
    input_schema:
      - invalid
    type: command
steps:
  - type: greet
    with:
      message: [unterminated
`);

    expect(result.ok).toBe(false);
    expect(result.legacyDefinitions).toEqual([]);
    expect(result.actions).toEqual([]);
  });

  // A null entry removes an inherited harness, so it names no harness.
  it('extracts the names of local harnesses from YAML', () => {
    const result = extractLocalCustomDefinitionHints(`
harnesses:
  team-agent:
    binary: team-agent
  inherited: null
  alpha:
    binary: alpha
`);

    expect(result.harnesses).toEqual(['alpha', 'team-agent']);
  });

  it('extracts the definitions of the first document of a file', () => {
    const result = extractLocalCustomDefinitionHints(`
harnesses:
  team-agent:
    binary: team-agent
steps:
  - call: child
---
name: child
steps:
  - run: echo child
`);

    expect(result.ok).toBe(true);
    expect(result.harnesses).toEqual(['team-agent']);
  });

  // The editors get a dereferenced schema: each provider field holds its
  // own copy of the provider definition.
  it('suggests local harnesses after the builtin providers', () => {
    const schema = buildAugmentedDAGSchema(
      dereferenceSchema({
        properties: {
          steps: {
            type: 'array',
            items: {
              properties: {
                with: {
                  properties: {
                    provider: { $ref: '#/definitions/harnessProvider' },
                  },
                },
              },
            },
          },
        },
        definitions: {
          harnessProvider: {
            anyOf: [
              { type: 'string', enum: ['claude', 'codex'] },
              { type: 'string' },
            ],
          },
        },
      }),
      [],
      [],
      ['codex', 'team-agent']
    );

    expect(
      getSchemaAtPath(schema, ['steps', '0', 'with', 'provider'])?.anyOf
    ).toEqual([
      { type: 'string', enum: ['claude', 'codex'] },
      {
        type: 'string',
        enum: ['team-agent'],
        description: 'Custom harness declared in harnesses.',
      },
      { type: 'string' },
    ]);
  });

  // The editor receives a dereferenced schema, where each calendar field is
  // an inline copy of the definition with its own description.
  it('offers calendar names on every calendar field of a resolved schema', () => {
    const calendarName = {
      type: 'string',
      pattern: '^[A-Za-z0-9_-]+$',
      examples: ['weekdays', 'none'],
    };
    const resolved = dereferenceSchema({
      ...baseSchema,
      properties: {
        ...baseSchema.properties,
        calendar: {
          $ref: '#/definitions/calendarName',
          description: 'DAG calendar',
        },
        schedule: {
          type: 'array',
          items: {
            type: 'object',
            properties: {
              calendar: {
                $ref: '#/definitions/calendarName',
                description: 'Entry calendar',
              },
            },
          },
        },
      },
      definitions: { ...baseSchema.definitions, calendarName },
    });

    const schema = buildAugmentedDAGSchema(
      resolved,
      [],
      [],
      [],
      ['jp-banking']
    );

    const examples = ['jp-banking', 'none'];
    expect(getSchemaAtPath(schema, ['calendar'])?.examples).toEqual(examples);
    expect(
      getSchemaAtPath(schema, ['schedule', '0', 'calendar'])?.examples
    ).toEqual(examples);
  });
});

/** The number of objects of a schema, each shared one once. */
function countObjects(schema: JSONSchema): number {
  const seen = new Set<object>();
  const pending: unknown[] = [schema];
  while (pending.length > 0) {
    const node = pending.pop();
    if (typeof node !== 'object' || node === null || seen.has(node)) continue;
    seen.add(node);
    pending.push(...Object.values(node));
  }
  return seen.size;
}

// The dereferenced base shares one object for each use of a definition. A
// build keeps that sharing for speed: its result must be the one of a build
// on a copy that shares nothing, and the base must stay as it was.
describe.skipIf(realSchema === null)(
  'buildAugmentedDAGSchema on the repository schema',
  () => {
    const base = realSchema!;
    const unshared = () => JSON.parse(JSON.stringify(base)) as JSONSchema;
    const notify = {
      name: 'notify',
      description: 'Send a note.',
      inputSchema: {
        type: 'object',
        properties: { channel: { type: 'string' } },
      },
    };
    const greet = {
      name: 'greet',
      targetType: 'command',
      inputSchema: {
        type: 'object',
        properties: { count: { type: 'integer' } },
      },
    };
    type Inputs =
      Parameters<typeof buildAugmentedDAGSchema> extends [
        unknown,
        ...infer Rest,
      ]
        ? Rest
        : never;
    const cases: Array<[string, Inputs]> = [
      ['no hints', [[], [], [], []]],
      ['harnesses and calendars', [[], [], ['my-harness'], ['nightly']]],
      ['custom actions and legacy types', [[greet], [notify], [], []]],
    ];

    it.each(cases)(
      'builds the schema of a copy that shares nothing, with %s',
      (_, inputs) => {
        expect(JSON.stringify(buildAugmentedDAGSchema(base, ...inputs))).toBe(
          JSON.stringify(buildAugmentedDAGSchema(unshared(), ...inputs))
        );
      }
    );

    // A walk that forgets the shared objects copies them at every use, which
    // makes the schema many times bigger.
    it('adds few objects to those of the base, with custom actions', () => {
      const built = buildAugmentedDAGSchema(base, [greet], [notify]);
      expect(countObjects(built)).toBeLessThan(countObjects(base) * 1.5);
    });

    it('leaves the base schema as it was', () => {
      // A copy with its shared objects and no built schemas: each call builds.
      const fresh = structuredClone(base);
      const before = JSON.stringify(fresh);
      for (const [, inputs] of cases) buildAugmentedDAGSchema(fresh, ...inputs);
      expect(JSON.stringify(fresh)).toBe(before);
    });

    it('marks the properties of the step rules as not suggested, with no hints', () => {
      const step = buildAugmentedDAGSchema(base, [], [], [], []).definitions
        ?.step as JSONSchema;
      const rules = (step.allOf ?? []).filter(
        (rule) => (rule.if as JSONSchema | undefined)?.properties
      );
      expect(rules.length).toBeGreaterThan(0);
      for (const rule of rules) {
        for (const property of Object.values(
          (rule.if as JSONSchema).properties ?? {}
        )) {
          expect(property).toMatchObject({ doNotSuggest: true });
        }
      }
    });

    // The editor and the issue checks keep their caches by schema object.
    it('gives the same schema for the same inputs, and a new one for new inputs', () => {
      const first = buildAugmentedDAGSchema(base, [], [], [], ['nightly']);
      expect(buildAugmentedDAGSchema(base, [], [], [], ['nightly'])).toBe(
        first
      );
      expect(buildAugmentedDAGSchema(base, [], [], [], ['weekly'])).not.toBe(
        first
      );
    });
  }
);
