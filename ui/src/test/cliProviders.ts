// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  BuiltinToolName,
  CliAgentRun,
  EffortLevel,
  ModelProtocolName,
} from '@/api/v1/schema';
import type { CliProvider } from '@/lib/cliProviders';

const ALL_EFFORTS = [
  EffortLevel.low,
  EffortLevel.medium,
  EffortLevel.high,
  EffortLevel.xhigh,
  EffortLevel.max,
];

/**
 * The CLIs of a GET /cli-providers answer for the tests, with made-up names
 * and capabilities: tooled takes every key and every built-in tool, and
 * agent.run runs it on its own sign-in; paired, whose write and edit turn on
 * only together, has no MCP gateway; and prose is a text agent on its own
 * sign-in.
 */
export const CLI_PROVIDERS: CliProvider[] = [
  {
    name: 'prose',
    binary: 'prose',
    agentRun: CliAgentRun.text,
    agentRunSignIn: false,
    protocols: [],
    agentRunKeys: [],
    builtinTools: [],
  },
  {
    name: 'tooled',
    binary: 'tooled',
    agentRun: CliAgentRun.driven,
    agentRunSignIn: true,
    protocols: [
      { protocol: ModelProtocolName.anthropic_messages, efforts: ALL_EFFORTS },
    ],
    agentRunKeys: [
      'system',
      'dags',
      'max_tool_calls',
      'tools',
      'skills',
      'max_tool_iterations',
      'mcp_servers',
      'output_schema',
      'connection',
      'model',
      'effort',
    ],
    builtinTools: Object.values(BuiltinToolName).map((name) => ({
      name,
      together: [],
    })),
  },
  {
    name: 'paired',
    binary: 'paired',
    agentRun: CliAgentRun.driven,
    agentRunSignIn: false,
    protocols: [
      { protocol: ModelProtocolName.openai_responses, efforts: ALL_EFFORTS },
    ],
    agentRunKeys: ['tools', 'connection', 'model', 'effort'],
    builtinTools: [
      { name: BuiltinToolName.write, together: [BuiltinToolName.edit] },
      { name: BuiltinToolName.edit, together: [BuiltinToolName.write] },
      { name: BuiltinToolName.shell, together: [] },
    ],
  },
];
